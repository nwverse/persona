package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistant/tonecardstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The managed rulebooks' side of the root package (#7891, internal/assistant/rulebooks): the Host the component
// reaches the rest of the assistant through, and the forwarders by which the rest reads it under the names it had.
// leader_rulebooks.go, which #19908's lane owns, and the settings tool's list (settings_tool.go) call these.

// rulebooksRef is the Service's rulebooksComponent field: the rulebooks component and the tone cards (tonecards), each
// made at its first use.
type rulebooksRef struct {
	atomic.Pointer[rulebooks.Component]
	tone atomic.Pointer[tonecards.Component]
}

// tonecards is the Service's tone cards component (internal/assistant/tonecards), made at its first use.
func (s *Service) tonecards() *tonecards.Component {
	if c := s.rulebooksComponent.tone.Load(); c != nil {
		return c
	}
	s.rulebooksComponent.tone.CompareAndSwap(nil, tonecards.New(tonecardsHost{s}))
	return s.rulebooksComponent.tone.Load()
}

// rulebooks is the Service's rulebooks component (internal/assistant/rulebooks). A Service gets it at its first use, a
// Service a test builds as a literal too, with the empty views the Service's own field had before the move (#7891).
func (s *Service) rulebooks() *rulebooks.Component {
	if c := s.rulebooksComponent.Load(); c != nil {
		return c
	}
	s.rulebooksComponent.CompareAndSwap(nil, rulebooks.New(rulebooksHost{s, s}))
	return s.rulebooksComponent.Load()
}

// LoadRulebooks are the rulebooks the owner set up (rulebooks.Component.LoadRulebooks).
func (s *Service) LoadRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return s.rulebooks().LoadRulebooks(ctx)
}

// rulebookEntries are a rulebook's ledger entries (rulebooks.Component.Entries).
func (s *Service) rulebookEntries(ctx context.Context, slug string, personal bool) ([]proto.AssistantEntry, error) {
	return s.rulebooks().Entries(ctx, slug, personal)
}

// RenderRulebook renders a rulebook's entries (rulebooks.Render).
func RenderRulebook(cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time) assistantwire.RulebookRender {
	return rulebooks.Render(cfg, entries, now)
}

// rulebookActive says whether e is an active rule at now (rulebooks.Active).
func rulebookActive(e proto.AssistantEntry, now time.Time) bool { return rulebooks.Active(e, now) }

// The settings assistant.rulebooks and assistant.factbooks, as the settings tool lists them.

func (s *Service) getRulebooks(ctx context.Context) (string, error) {
	return s.rulebooks().GetRulebooks(ctx)
}

func (s *Service) setRulebooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetRulebooks(ctx, raw))
}

func (s *Service) getFactbooks(ctx context.Context) (string, error) {
	return s.rulebooks().GetFactbooks(ctx)
}

func (s *Service) setFactbooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetFactbooks(ctx, raw))
}

// bookChange is the settings tool's change for a change of the books' settings.
func bookChange(c *rulebooks.Change, err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	summary, cardText, apply := c.Parts()
	return &ownChange{summary: summary, cardText: cardText, apply: apply}, nil
}

// rulebooksHost is the rulebooks component's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type rulebooksHost struct {
	platform.Base
	s *Service
}

var _ rulebooks.Host = rulebooksHost{}

func (h rulebooksHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

func (h rulebooksHost) Running() bool { return h.s.running.Load() != nil }

func (h rulebooksHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h rulebooksHost) SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return h.s.settings(ctx).Rulebooks
}

func (h rulebooksHost) SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig {
	return h.s.settings(ctx).Factbooks
}

func (h rulebooksHost) SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Rulebooks = books; return nil })
	return err
}

func (h rulebooksHost) SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Factbooks = books; return nil })
	return err
}

func (h rulebooksHost) SettingsChanged(ctx context.Context) { h.s.settingsChanged(ctx) }

func (h rulebooksHost) OwnMachine(ctx context.Context) string { return h.s.settings(ctx).MachineID }

func (h rulebooksHost) MainConversation(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h rulebooksHost) OwnerReader(ctx context.Context, machine string, session string) bool {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return err == nil && !guest && !isOutwardReader(ctx)
}

func (h rulebooksHost) IsLeader(ctx context.Context, id string) bool { return h.s.isLeader(ctx, id) }

func (h rulebooksHost) DirectionProject(ctx context.Context, id string) string {
	if d, ok, _ := h.s.directionSnapshot(ctx, id); ok {
		return d.Project
	}
	return ""
}

func (h rulebooksHost) EntriesReadAccess(id string) (bool, bool) { return h.s.entriesReadAccess(id) }

func (h rulebooksHost) EntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	publisher, ok := h.s.hub.(entriesEventPublisher)
	if !ok {
		return nil
	}
	return publisher.EntriesEvent(assistantwire.EventAssistantEntriesChanged, ev)
}

// tonecardsHost is the tone cards component's Host. A proposal becomes the owner's settings card
// (outbound_settings_approval.go, prefix ix_tone_proposal_) holding the planned change; allowing it commits that.
type tonecardsHost struct{ s *Service }

func (h tonecardsHost) Store() tonecards.Sets {
	switch st := h.s.store().(type) {
	case *repositorystore.Store: // the manager's store (main.go)
		return tonecardstore.New(st.DB)
	case *db.DB:
		return tonecardstore.New(st)
	}
	return nil
}

func (h tonecardsHost) Now() time.Time { return time.Now() }

func (h tonecardsHost) Owner(ctx context.Context) string {
	return strings.TrimSpace(h.s.hello(ctx).Owner)
}

func (h tonecardsHost) AssistantName(ctx context.Context) string { return h.s.hello(ctx).AssistantName }

func (h tonecardsHost) Lang(ctx context.Context) assistantwire.ToneLang {
	return assistantwire.ToneLang(h.s.lang(ctx))
}

// Changed: every send resolves from the component's cache, which Commit already refreshed.
func (h tonecardsHost) Changed(context.Context, assistantwire.ToneRevision) {}

// AskOwner puts ask on the owner's phone: an outward decision when the change can reach what is written as the owner.
func (h tonecardsHost) AskOwner(ctx context.Context, ask tonecards.Ask) (assistantwire.ToneApprovalID, error) {
	class, ix := proto.DecisionOwnerKnows, proto.Interaction{}
	if ask.Outward() {
		class = proto.DecisionOutward
	}
	raw, err := json.Marshal(ask)
	if err == nil {
		if ix, err = h.s.ownerSettingsCard(ctx, toneProposalCardPrefix, ask.Summary(h.s.lang(ctx)), raw, class); err == nil {
			h.s.tellApps(ix)
		}
	}
	return assistantwire.ToneApprovalID(ix.ID), err
}

// Proposal is where the card for id stands, told only to the extension that proposed it (or the owner's device, for
// its own).
func (h tonecardsHost) Proposal(ctx context.Context, id assistantwire.ToneApprovalID) (assistantwire.ToneProposalStatus, error) {
	var rec *db.InteractionRecord
	var ask tonecards.Ask
	if st, ok := h.s.store().(interactionRecorder); ok && strings.HasPrefix(string(id), toneProposalCardPrefix) {
		if rec, _ = st.InteractionRecord(ctx, string(id)); rec != nil && json.Unmarshal(rec.Interaction.ToolInput, &ask) != nil {
			rec = nil
		}
	}
	if rec == nil || ask.By() != assistantwire.ToneCaller(ctx) {
		return assistantwire.ToneProposalStatus{}, &rpc.Error{Code: proto.CodeNotFound, Message: "no such tone card proposal"}
	}
	out := assistantwire.ToneProposalStatus{Approval: id, State: assistantwire.ToneProposalDeclined}
	switch late := !time.Now().Before(rec.Interaction.ExpiresAt); {
	case h.s.tonecards().Applied(ctx, ask): // saved, whatever its card says (a late Allow, a failed finish)
		out.State, out.Revision = assistantwire.ToneProposalApplied, ask.Next().Revision
	case rec.Status == "pending" && !late:
		out.State = assistantwire.ToneProposalPending
	case rec.Status == "pending" || rec.Status == "expired" || rec.Status == "cancelled":
		out.State = assistantwire.ToneProposalExpired
	case rec.Status == "failed":
		out.State, out.Reason = assistantwire.ToneProposalFailed, "the tone cards changed before the owner allowed this proposal"
	case rec.Status == "resolved" && rec.Resolution != nil && rec.Resolution.UserAllowed():
		out.State, out.Revision = assistantwire.ToneProposalApplied, ask.Next().Revision
	}
	return out, nil
}

// commit is the end status of the card ix answered with answer (outbound_settings_approval.go): for a tone card
// proposal the owner allowed, once its change is committed, or failed when the cards changed since or the change no
// longer holds; any other card ends as answered.
func (h tonecardsHost) commit(ctx context.Context, ix proto.Interaction, answer proto.Resolution) (string, error) {
	var ask tonecards.Ask
	if !answer.UserAllowed() || !strings.HasPrefix(ix.ID, toneProposalCardPrefix) {
		return endStatus(answer), nil
	} else if err := json.Unmarshal(ix.ToolInput, &ask); err != nil {
		return "", err
	}
	_, err := h.s.tonecards().Commit(ctx, ask)
	if re := (*rpc.Error)(nil); errors.As(err, &re) && (re.Code == assistantwire.CodeToneConflict || re.Code == assistantwire.CodeToneInvalid) {
		return "failed", nil
	}
	return endStatus(answer), err
}
