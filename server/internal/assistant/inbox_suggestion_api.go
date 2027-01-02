package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/autostart"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/confirm"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/suggestion"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- POST /api/v1/inbox/{id}/suggestion ----

// Actions on a suggestion.
const (
	suggestConfirm  = "confirm"
	suggestReject   = "reject"
	suggestInstruct = "instruct"
)

type suggestionReq struct {
	Version int     `json:"version"`
	Action  string  `json:"action"`
	Text    *string `json:"text"`
	// Changes is the exact document-move selection a legacy mirror confirmation made. Nil preserves the card's stored
	// selection; a non-nil empty slice explicitly deselects every stored move.
	Changes *[]DocChange `json:"changes,omitempty"`
	// Due is a to-do suggestion's due time as the user left it (a day or a moment, "" none); absent keeps the suggestion's.
	Due               *string         `json:"due"`
	Section           *string         `json:"section,omitempty"`
	StartNew          *bool           `json:"start_new,omitempty"`
	Readonly          *bool           `json:"readonly,omitempty"`
	ClientID          string          `json:"client_id"`
	SelectedSender    proto.SenderKey `json:"selected_sender,omitempty"`
	AcknowledgeTarget string          `json:"acknowledge_target,omitempty"`
}

var errAnswerOnly = requestrole.ErrAnswerOnly

func (s *Service) inboxSuggestionRoutes() {
	s.handle("POST /api/v1/inbox/{id}/suggestion", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxAccess().ItemUp(w, r) {
			return
		}
		var in suggestionReq
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if key := inboxreconcile.ValidateSuggestionAction(in.Action, in.Text); key != "" {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish(key))
			return
		}
		if !inboxcontext.CheckExtensionSuggestionConfirm(w, r, in.Action, suggestConfirm) {
			return
		}
		if in.SelectedSender != "" && !senders.OwnFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		it, err := s.actOnSuggestion(r.Context(), r.PathValue("id"), in, fullRole(r))
		if err == nil {
			apierr.WriteJSON(w, it)
			return
		}
		if inboxreconcile.WriteSuggestionRouteError(w, err, it, it.ID != "", ledger.ErrNoItem,
			record.ErrSuggestionStale, record.ErrItemDone, record.ErrInvalidSender, errInboxSenderChanged, errAnswerOnly,
			errInboxTodoSection, record.ErrMailReplyTargetChanged, record.ErrReplyPolicyBlocked, errors.As(err, new(errSuggestion))) {
			return
		}
		if !s.writeInboxSendError(w, r, "suggestion", r.PathValue("id"), err, it) {
			status, body := apierr.NodeSendError(w, inboxreconcile.NormalizeSuggestionSendErr(err, db.ErrConversationDeleted, ErrNoDevice))
			if it.ID != "" {
				body["item"] = it
			}
			apierr.WriteBody(w, status, body)
		}
	})
}

// actOnSuggestion confirms, rejects or answers the item's current suggestion, at the version the user saw. An
// instruction at version 0 is also accepted when no suggestion is current. full is false for an answer-only device
// (the watch): it may only confirm a reply or a conclusion, as text.
func (s *Service) actOnSuggestion(ctx context.Context, id string, in suggestionReq, full bool) (record.InboxItem, error) {
	return s.inbox.suggestions.Act(ctx, id, suggestion.NewRequest(in.Version, in.Action, in.Text, in.Changes, in.Due, in.Section,
		in.StartNew, in.Readonly, in.ClientID, in.SelectedSender, in.AcknowledgeTarget), full)
}

func (s *Service) ConfirmAutomatic(ctx context.Context, id string, version int) error {
	_, err := s.actOnSuggestion(ctx, id, suggestionReq{Version: version, Action: suggestConfirm}, true)
	return err
}

// authorizeConfirm reads the rules a confirmed reply or Agent start goes by, and judges the user's own text under them.
// The edit veto runs before consuming any card or reserving a send, and a second fresh read closes a policy transition
// during its model call. A veto that is to be recorded on the reply comes back as judgeErr.
func (s *Service) authorizeConfirm(ctx context.Context, id string, in suggestionReq, full bool, p ledger.ConfirmPreview) (assistantwire.InboxConfig, *record.InboxReplyPolicySnapshot, error, record.InboxItem, error) {
	return confirm.Authorize(ctx, s.inbox.Book, s.inbox.replyPolicy, s.inboxConfigFresh,
		id, in.Version, in.Action, in.Text, full, p)
}

func executeInboxAgentConfirm(ctx context.Context, s *Service, r ledger.Ref, g *record.InboxSuggestion, text, callerSession string,
	startNewOverride, readonlyOverride *bool, auto bool, queryFresh func(context.Context) (assistantwire.InboxConfig, error), hs *handoffStart) (continued bool, machine, session string, turnFloor *time.Time, aborted bool, abortedOut record.InboxItem, err error) {
	hubMachine := s.settings(ctx).MachineID
	continueSession, effectiveReadonly := inboxreconcile.ResolveAgentConfirmOverrides(g.SessionID != "", g.Readonly, startNewOverride, readonlyOverride)
	launchPrompt := text
	if auto {
		launchPrompt = inboxautoagent.WrapPrompt(text)
	}
	var priorStopTurnAt *time.Time
	linked, cwd := false, ""
	if continueSession {
		machine, session = g.MachineID, g.SessionID
		linked, priorStopTurnAt = s.inbox.LinkedAgent(r, machine, session)
	} else {
		machine = cmp.Or(g.MachineID, hubMachine)
		cwd, _, _ = guardInboxAgentCwd(ctx, s, callerSession, machine, g.Cwd, "~", false)
		cwd = cmp.Or(cwd, "~")
	}
	loc := s.location(ctx)
	// Settings resolution can block. Reauthorize the named object and exact suggestion immediately before launch/send.
	freshCfg, cfgErr := queryFresh(ctx)
	if cfgErr != nil {
		err = record.ErrReplyPolicyBlocked
	} else {
		aborted, abortedOut, err = s.inbox.MayStartAgent(ctx, r, g, auto, freshCfg.Agent, ledger.NewReplyRules(freshCfg.ReplyPolicy, freshCfg.Visibility), time.Now(), loc)
		if aborted {
			return continueSession, machine, session, nil, true, abortedOut, nil
		}
	}
	if err != nil {
		return continueSession, machine, session, nil, false, record.InboxItem{}, err
	}
	continued, machine, session, turnFloor, err = inboxreconcile.DispatchAgentConfirm(
		continueSession, machine, cwd, session, launchPrompt, g.Tier, g.Model, effectiveReadonly, linked, priorStopTurnAt,
		func(m, sid string) bool { return inboxSessionDeleted(ctx, s, m, sid) },
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, m, sid) },
		func(args json.RawMessage) error {
			_, err := s.runTool(withInboxAgentResume(outboundonce.WithOwnerConfirmed(ctx)), hubMachine, callerSession, "agent_send", args)
			return err
		},
		func(args json.RawMessage) error {
			runCtx := outboundonce.WithOwnerConfirmed(ctx)
			if hs != nil {
				runCtx = context.WithValue(runCtx, handoffStartKey{}, hs)
			}
			_, err := s.runTool(runCtx, hubMachine, callerSession, "agent_start", args)
			return err
		},
	)
	return continued, machine, session, turnFloor, false, record.InboxItem{}, err
}

func startConfirmedInboxAgent(ctx context.Context, s *Service, r ledger.Ref, g *record.InboxSuggestion, text string, edited, auto bool, startNewOverride, readonlyOverride *bool) (record.InboxItem, error) {
	self := s.inbox.ItemConversation(r)
	continued, machine, session, turnFloor, aborted, abortedOut, err := executeInboxAgentConfirm(ctx, s, r, g, text, self, startNewOverride, readonlyOverride, auto, s.queryInboxConfig, nil)
	if aborted {
		return abortedOut, nil
	}
	end := s.inbox.AgentStartEnded(ctx, r, self, ledger.NewAgentStart(auto, continued, machine, session, turnFloor, text, edited, err), s.inboxConfig(ctx).Agent.Enabled, time.Now())
	if stop := end.Stop(); stop != nil {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{*stop})
		return end.Item(), nil
	}
	if n := end.Notify(); n != nil {
		s.inbox.timing.Notify(ctx, *n)
	}
	if err == nil {
		s.tellSoon(ctx, r)
	}
	return end.Item(), err
}

// autoStartHost adapts the Agent-start confirmation and hub notification to inbox/assist/autostart.
type autoStartHost struct{ s *Service }

func (h autoStartHost) RunCtx() context.Context { return h.s.runCtx() }
func (h autoStartHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h autoStartHost) Config(ctx context.Context) assistantwire.InboxConfig {
	return h.s.inboxConfig(ctx)
}
func (h autoStartHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h autoStartHost) HandInbox(ctx context.Context)               { h.s.handInbox(ctx) }
func (h autoStartHost) Stopping() bool                              { return h.s.stopping.Load() }
func (h autoStartHost) StartConfirmed(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited, auto bool, startNew, readonly *bool) (record.InboxItem, error) {
	return startConfirmedInboxAgent(ctx, h.s, r, g, text, edited, auto, startNew, readonly)
}
func (h autoStartHost) Notify(ctx context.Context, n assistantwire.Notification) {
	if h.s.hub == nil {
		return
	}
	if _, err := h.s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n}); err != nil {
		h.s.logf("inbox auto-agent notification %s: %v", n.ID, err)
	}
}

var _ autostart.Host = autoStartHost{}

// checkInboxAutoAgents is the supervision pass's entry to the timing component. Other Inbox files call the component
// directly; this one-line entry exists because supervise_signals.go is outside the Inbox and may not reach its book.
func checkInboxAutoAgents(ctx context.Context, s *Service, now time.Time, wakeDebounced ...bool) {
	s.inbox.timing.Check(ctx, now, wakeDebounced...)
}

type suggestionHost struct{ s *Service }

func (h suggestionHost) Config(ctx context.Context) assistantwire.InboxConfig {
	return h.s.inboxConfig(ctx)
}
func (h suggestionHost) FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h suggestionHost) TellSoon(ctx context.Context, r ledger.Ref) { h.s.tellSoon(ctx, r) }
func (h suggestionHost) TellHandoff(ctx context.Context, id, title string, to assistantwire.SessionRef, note record.InboxNote) {
	h.s.tellHandoff(ctx, id, title, to, note)
}
func (h suggestionHost) SettleArchived(ctx context.Context, id string) {
	settleInboxSpawnedTodos(ctx, h.s, id, inboxcontext.TriggerArchived)
}
func (h suggestionHost) ConfirmHandedAgent(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited bool, startNew, readonly *bool, to assistantwire.SessionRef, title string) (record.InboxItem, error) {
	return h.s.confirmHandedAgent(ctx, r, g, text, edited, startNew, readonly, to, title)
}
func (h suggestionHost) StartAgent(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited, auto bool, startNew, readonly *bool) (record.InboxItem, error) {
	return startConfirmedInboxAgent(ctx, h.s, r, g, text, edited, auto, startNew, readonly)
}
func (h suggestionHost) ConfirmHandoff(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited bool, clientID string) (record.InboxItem, error) {
	return h.s.confirmHandoff(ctx, r, g, text, edited, clientID)
}
func (h suggestionHost) ConfirmTodo(ctx context.Context, r ledger.Ref, text, due string, fields db.PersonalTodoFieldsEdit, note *string) (record.InboxItem, error) {
	return h.s.confirmTodo(ctx, r, text, due, fields, note)
}
func (h suggestionHost) TodoFields(section *string) (db.PersonalTodoFieldsEdit, error) {
	return inboxTodoFields(section)
}
