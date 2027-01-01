package assistant

// This file is the root side of the prepared-approval component: the Host and
// local flow ports the approvaldurable package binds to, and the clarify send
// handle. The state machines, journal, delivery, mirror and prepared-card rules
// live in internal/assistant/approvaldurable (#34788).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Durable is the Service's durable prepared approvals component, created on
// first use with a single CAS. A Service a test builds as a literal keeps the
// same first-use behavior.
func (s *Service) Durable() *approvaldurable.Component {
	if c := s.durables.Load(); c != nil {
		return c
	}
	s.durables.CompareAndSwap(nil, approvaldurable.New(approvaldurableHost{
		Base:                  s,
		approvalBindings:      approvalBindings{s: s},
		approvalSettingsHooks: s,
		preparedLiveCards:     &s.fleet.cards,
		strictEndRecorder:     s,
		resolvedTeller:        s,
		s:                     s,
	}))
	return s.durables.Load()
}

// messageSendPort is the root side of the approved send execution. It carries
// the standing sender, policy and narrow decision/tone/error adapters without
// exposing the standing lock or the root Service.
type messageSendPort struct {
	platform.Base
	standing.Sender
	standing.Policy
	decisionRecorder
	approvaldurable.TransportErrors
	messageStyle
}

type decisionRecorder interface {
	OwnerMessageSendDecided(ctx context.Context, machine, session, channel, target, scenario, identity string, approved bool, interactionID string)
}

type messageStyle struct{ s *Service }

func (p messageStyle) ToneCardFor(text string, card proto.ToneCardRef) proto.ToneCardRef {
	return p.s.ownerstyle().ToneCardFor(text, card)
}

type messagePolicy struct {
	outboundBlocked interface {
		OutboundSendBlocked(ctx context.Context, machine, session string) bool
	}
	inboxFresh interface {
		InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error)
	}
}

func (p messagePolicy) OutboundSendBlocked(ctx context.Context, machine, session string) bool {
	return p.outboundBlocked.OutboundSendBlocked(ctx, machine, session)
}

func (p messagePolicy) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return p.inboxFresh.InboxConfigFresh(ctx)
}

var _ approvaldurable.MessageSendPort = messageSendPort{}

func messageSendPortFor(s *Service) messageSendPort {
	policy := messagePolicy{
		outboundBlocked: s,
		inboxFresh:      inboxVisibilityHost{s: s},
	}
	sender := standing.NewSender(&s.standing, s, s, policy, s, errOutboundSendRefused, errOutboundSendUnavailable)
	return messageSendPort{
		Base:             s,
		Sender:           sender,
		Policy:           policy,
		decisionRecorder: s,
		TransportErrors: approvaldurable.NewTransportErrors(
			errOutboundAlreadyAttempted,
			errOutboundUpgradeTransport,
			errOutboundAuditUnrecorded,
			errOutboundSendRefused,
			errOutboundSendUnavailable,
		),
		messageStyle: messageStyle{s: s},
	}
}

// approvalBindings supplies the journal steps/port pair and the adjustable
// history timeout shared by the Host and the resolve/replay ports.
type approvalBindings struct{ s *Service }

func (b approvalBindings) Journal() (approvaldurable.JournalSteps, approvaldurable.JournalPort) {
	return &b.s.approvals, journalPort(b.s)
}

func (b approvalBindings) HistoryTimeout() time.Duration { return historyTimeout }

// The host takes the Service's real settings hooks and history/end writes and
// the card book's live timestamps as embedded narrow capabilities; the hub
// bridge and the lazy executors below stay root-owned.
type approvalSettingsHooks interface {
	BatchSettingsHooks(call assistantwire.ToolCall) settings.BatchHooks
}

type preparedLiveCards interface {
	LivePreparedCreatedAt(id string) (time.Time, bool)
}

type strictEndRecorder interface {
	RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, kept *proto.Resolution) error
}

type resolvedTeller interface {
	TellResolved(done assistantwire.FleetResolved)
}

// approvaldurableHost is the durable approvals' Host. It embeds the shared
// journal bindings and only the narrow capabilities the component asks for.
type approvaldurableHost struct {
	platform.Base
	approvalBindings
	approvalSettingsHooks
	preparedLiveCards
	strictEndRecorder
	resolvedTeller
	s *Service
}

var _ approvaldurable.Host = approvaldurableHost{}

// hubPreparedBridge is implemented by BusHub to apply or discard hub-retained
// settings across manager restarts.
type hubPreparedBridge interface {
	applyPreparedHub(ctx context.Context, interactionID string, r proto.Resolution) (string, error)
	discardPreparedHub(ctx context.Context, interactionID, status string)
}

func (h approvaldurableHost) ApplyHubSetting(ctx context.Context, interactionID string, r proto.Resolution) (string, error) {
	bridge, ok := h.s.hub.(hubPreparedBridge)
	if !ok {
		return "", fmt.Errorf("%w: hub prepared approval bridge is unavailable", approvalops.ErrNotApplied)
	}
	return bridge.applyPreparedHub(ctx, interactionID, r)
}

func (h approvaldurableHost) PrepareOwnSetting(ctx context.Context, call assistantwire.ToolCall, action, key string, value json.RawMessage, lang string) (string, string, func(context.Context) (string, error), error) {
	s := h.s
	if err := s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: action, Key: key, Value: assistantwire.RawPayload(value)}); err != nil {
		return "", "", nil, fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	if !found {
		return "", "", nil, nil
	}
	fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil {
		return "", "", nil, nil
	}
	l := i18n.Lang(lang)
	if l == "" {
		l = s.lang(ctx)
	}
	proposal := fresh.card(l)
	digest := fresh.effectiveDigest(o.Key, action, proposal)
	return proposal, digest, fresh.apply, nil
}

func (h approvaldurableHost) ApprovalWaitingWindow() time.Duration { return approvalWaitingWindow }

func (h approvaldurableHost) DiscardHubSetting(ctx context.Context, interactionID, status string) {
	if bridge, ok := h.s.hub.(hubPreparedBridge); ok {
		bridge.discardPreparedHub(ctx, interactionID, status)
	}
}

func (h approvaldurableHost) Messages() approvaldurable.MessageExecutor {
	return approvaldurable.NewMessageExecutor(messageSendPortFor(h.s), func() approvaldurable.DiscardRecorder {
		return h.s.outboundComposers()
	})
}

func (h approvaldurableHost) Sources() approvaldurable.SourceExecutor {
	return h.s.externalSources()
}

// SaveBinding decodes the repository binding metadata and persists it. The
// component turns a duplicate into ErrStale.
func (h approvaldurableHost) SaveBinding(ctx context.Context, meta json.RawMessage) (string, bool, error) {
	var local struct {
		Binding RepositoryBinding `json:"binding"`
	}
	if err := json.Unmarshal(meta, &local); err != nil {
		return "", false, fmt.Errorf("%w: invalid repository durable metadata: %v", approvalops.ErrNotApplied, err)
	}
	saved, err := h.s.saveRepository(ctx, "", local.Binding)
	if errors.Is(err, repositoryProblem("duplicate")) {
		return "", true, nil
	}
	if err != nil {
		return "", false, h.s.repositoryToolError(ctx, err)
	}
	out, err := json.Marshal(struct {
		repositoryBindingView
		RepoID repository.RepositoryID `json:"repo_id"`
	}{saved.view(), repository.RepositoryID(saved.ID)})
	return string(out), false, err
}

func (h approvaldurableHost) HubKeepsSettings() bool {
	_, ok := h.s.hub.(hubPreparedBridge)
	return ok
}

// journalPort binds the journal flow to the production Delivery. Construction
// stores references only; no timer or I/O starts here.
func journalPort(s *Service) *approvaldurable.Delivery {
	rp := resolvePortFor(s)
	return approvaldurable.NewDelivery(
		&s.approvals, rp, rp, &s.writerLease, s.relays, s, s,
	)
}

// The resolve/replay port embeds the Service's real card display, history end,
// cleanup and hand-back capabilities as narrow interfaces; only the id/status
// conversions and the clarify-send assembly below are port-owned.
type cardWaitCapabilities interface {
	ShowCard(ix proto.Interaction)
	ArmPendingReminder(ix proto.Interaction)
	UpdateInteractionDeadline(ctx context.Context, id string, createdAt, deadline time.Time) error
}

type historyEndCapabilities interface {
	strictEndRecorder
	RecordEndBy(id, status, by string, kept *proto.Resolution)
	ChannelsEnded(ix proto.Interaction, kept *proto.Resolution)
	FinishPending(card *cardbook.Card)
	CheckRecordedInteractionOccurrence(ctx context.Context, ix proto.Interaction) error
	RestoreInteractions(ctx context.Context)
}

type keepAlwaysSource interface {
	KeepAlways(ix proto.Interaction, r proto.Resolution)
}

type durableComponentSource interface {
	Durable() *approvaldurable.Component
}

type sameMachineSource interface {
	SameMachine(a, b string) bool
}

type handbackWaitSource interface {
	PermissionNoHandBack(ix proto.Interaction, inAssistant bool) bool
	WaitInteractionPrepared(ctx context.Context, ix proto.Interaction, prepared *cardbook.Prepared) (proto.Resolution, error)
}

// resolvePort is the root side of the resolve/recovery/replay flows. It only
// assembles the Service's real resources; the decisions stay in approvaldurable.
type resolvePort struct {
	platform.Base
	approvalBindings
	cardWaitCapabilities
	historyEndCapabilities
	keepAlwaysSource
	durableComponentSource
	sameMachineSource
	handbackWaitSource
	s *Service
}

var _ approvaldurable.DetachedReplayPort = resolvePort{}

func resolvePortFor(s *Service) resolvePort {
	return resolvePort{
		Base:                   s,
		approvalBindings:       approvalBindings{s: s},
		cardWaitCapabilities:   s,
		historyEndCapabilities: s,
		keepAlwaysSource:       s,
		durableComponentSource: s,
		sameMachineSource:      inboxHost{s: s},
		handbackWaitSource:     s,
		s:                      s,
	}
}

func (p resolvePort) Cards() *cardbook.Book { return &p.s.fleet.cards }

func (p resolvePort) SessionList() cardbook.Sessions { return &p.s.fleet.list }

func (p resolvePort) Windows() cardbook.Windows {
	return approvaldurable.Windows(p, approvalInitialWait, approvalStaleNoticeAfter)
}

func (p resolvePort) Grace() cardbook.Grace { return p.s.cardGraceEnding("cancelled") }

func (p resolvePort) WaitingWindow() time.Duration { return approvalWaitingWindow }

func (p resolvePort) PauseBudget() time.Duration { return clarificationPauseBudget }

func (p resolvePort) DispatchConversationScheduled(ctx context.Context, machine, session string) bool {
	return p.s.dispatchConversationClass(ctx, machine, session) == dc.ClassScheduled
}

func (p resolvePort) PrepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *approvaldurable.ClarificationOrigin) (approvaldurable.ClarifySend, error) {
	s := p.s
	questionParams := map[string]any{"session_id": ix.SessionID, "text": text, "client_msg_id": clientMsgID}
	if token := assistantwire.ClarificationProofOf(ctx); token != "" {
		questionParams[assistantwire.ClarificationProofParam] = token
		questionParams[assistantwire.ClarificationInteractionParam] = cardID
	}
	params, err := s.SendParams(context.WithValue(ctx, clarifyingCardKey{}, cardID), SendParams{MachineID: ix.MachineID, SessionID: ix.SessionID, Params: questionParams, VerbatimText: true})
	if err != nil {
		return nil, err
	}
	var run *channel.Run
	if origin != nil && origin.Channel == channel.Feishu {
		base := s.lastBase(ctx, ix.MachineID, ix.SessionID)
		run = &channel.Run{ID: "approval-" + cardID + "-" + randomHex(4), Channel: channel.Feishu,
			MachineID: ix.MachineID, SessionID: ix.SessionID, TargetKind: channel.TargetConversation,
			ReplyTo: origin.MessageID, Started: time.Now().UTC(), Base: base.seq, BaseHistory: base.history,
			MsgIDs: []string{clientMsgID}, Ext: map[string]string{"clarify": cardID, "chat": origin.ChatID}}
	}
	return &clarifySendHandle{s: s, machine: ix.MachineID, params: params, run: run}, nil
}

func (p resolvePort) UserSpoke(ctx context.Context, machine, session string) {
	p.s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
}

func (p resolvePort) JustMeSent(machine, session string) {
	p.s.meetingHooks().JustMeSent(machine, session)
}

func (p resolvePort) AlreadyAnswered(id, status string, kept proto.Resolution) error {
	return &answeredJustNow{id: id, status: status, kept: kept}
}

func (p resolvePort) TerminalError(notice cardbook.TerminalNotice) error {
	return &answeredJustNow{
		id:     notice.ID,
		status: notice.Status,
		code:   notice.Code,
		reason: notice.Reason,
		msg:    notice.Msg,
		kept:   notice.Kept,
	}
}

func (p resolvePort) CardBurstResolved(ctx context.Context, ix proto.Interaction, kept proto.Resolution, status string) {
	p.s.cardBurstTracker().OnResolved(p.s.cardBurstScope(ctx, ix), ix, kept, status)
}

func (p resolvePort) InteractionResolvedSoon(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	p.s.interactionResolvedSoon(ctx, InteractionResolved{Interaction: ix, Resolution: r, Status: status})
}

func (p resolvePort) RecoveryLimit() time.Duration { return taskFailTimeout }

func (p resolvePort) ReplayOutcome(id string) (proto.Resolution, bool) {
	_, r, ended := p.s.outcome(id)
	return r, ended
}

func (p resolvePort) OriginalOutcomeStatus(ctx context.Context, id string) (string, error) {
	st := p.s.fleetStore()
	if st == nil {
		return "", nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	status, _, err := st.InteractionOutcome(readCtx, id)
	return status, err
}

// Approval waiting durations (root-adjustable; tests shorten them).
var (
	approvalInitialWait      = 75 * time.Second
	approvalWaitingWindow    = 24 * time.Hour
	clarificationPauseBudget = 24 * time.Hour
	approvalStaleNoticeAfter = cardpolicy.DraftAgeAfter
)

type activeTodoSource interface {
	ActiveTodoOf(machine, session string) string
}

type compositeFacts struct {
	activeTodoSource
	sameMachineSource
	s *Service
}

func (f compositeFacts) CompositeTask(todoID, machine, session string) (found, cancelled, reviewCancelledTask, bound, active bool) {
	cur, ok := f.s.todoNow(todoID)
	if !ok || cur.Cancelled() || cur.Supervision.StateOf(cur) == todobook.ReviewCancelled {
		return false, false, false, false, false
	}
	for _, ag := range cur.Agents {
		if ag.SessionID == session && (ag.MachineID == machine || f.SameMachine(machine, ag.MachineID)) {
			return true, false, false, true, ag.Active()
		}
	}
	return true, false, false, false, true
}

// clarifySendHandle keeps the wire params and optional Feishu run on the root
// side of the durable ClarifySend seam.
type clarifySendHandle struct {
	s       *Service
	machine string
	params  map[string]any
	run     *channel.Run
}

func (h *clarifySendHandle) Send(ctx context.Context) error {
	return h.s.sendOnce(ctx, h.machine, h.params)
}

func (h *clarifySendHandle) StartRun() {
	if h.run != nil {
		h.s.channels().Start(h.run, nil)
	}
}

func (h *clarifySendHandle) RunID() string {
	if h.run != nil {
		return h.run.ID
	}
	return ""
}

type clarifyingCardKey struct{}

// approvalExplanationRoute is the HTTP entry for the owner-input explanation;
// the model selection and unavailable error stay in the root.
func (s *Service) approvalExplanationRoute() {
	s.handle(assistantwire.RouteApprovalExplanation, cardpolicy.Handler(fullRole, func(ctx context.Context, id string, created time.Time) (string, json.RawMessage) {
		if !s.approvalPlainExplainOn(ctx) {
			return "", nil
		}
		return s.fleet.cards.ExplanationInput(id, created)
	},
		func(ctx context.Context, req ai.Request, out any) error {
			client, _, err := s.models().ResolveDirectPurposeClientFailFast(ctx, "inbox.triage", "approval_explanation")
			if err != nil {
				return err
			}
			if client == nil {
				return errors.New("approval explanation model unavailable")
			}
			return client.JSONRequest(ctx, req, out)
		}))
}

// OriginDeleted reports whether the result's originating conversation was
// deleted, without exposing the deletion record itself.
func (s *Service) OriginDeleted(ctx context.Context, machine, session string) (bool, error) {
	_, deleted, err := s.deletedConversation(ctx, machine, session)
	return deleted, err
}

// WakeResult drains the originating conversation when it is currently listed.
func (s *Service) WakeResult(ctx context.Context, machine, session string) {
	if c, ok := s.session(ctx, machine, session); ok {
		s.drainRelays(machine, []proto.Session{c})
	}
}

// MainSession is the configured main conversation id.
func (s *Service) MainSession(ctx context.Context) string {
	return s.settings(ctx).Main
}

// PushRelayRefusal delivers a relay-refusal notification tagged with its card layer.
func (s *Service) PushRelayRefusal(ctx context.Context, n assistantwire.Notification) {
	s.push(withCard(ctx, cardRelayRefusal), n)
}

// HubMachineID projects the configured hub machine id for approval facts.
func (s *Service) HubMachineID(ctx context.Context) string {
	return s.settings(ctx).MachineID
}

// mirrorProfile captures one Settings read for all mirror decisions of a card.
type mirrorProfile struct {
	s *Service
	v Settings
}

func (p mirrorProfile) MirrorValues() (main string, enabled *bool, tools *[]string) {
	return p.v.Main, p.v.ApprovalMirrorMain, p.v.ApprovalMirrorTools
}

func (p mirrorProfile) ConfirmedMain(ctx context.Context) string {
	return p.s.confirmedMainMachine(ctx, p.v)
}

// MirrorProfile returns the settings snapshot the mirror rules read.
func (s *Service) MirrorProfile(ctx context.Context) approvaldurable.MirrorProfile {
	return mirrorProfile{s: s, v: s.settings(ctx)}
}

// MirrorAccess projects the main-read denial and Assistant-space facts.
func (s *Service) MirrorAccess(ctx context.Context, ix proto.Interaction) (deniesRead, inAssistant bool) {
	return s.ixPolicy(ctx, ix).DeniesMainRead(), s.ixInAssistant(ctx, ix)
}

// MirrorExtension reports whether an extension tool is known and read-only.
func (s *Service) MirrorExtension(name string) (known, readOnly bool) {
	if s.ext == nil {
		return false, false
	}
	return s.ext.ToolAccess(name)
}

// MirrorSupport reports whether the hub understands mirror identity.
func (s *Service) MirrorSupport(ctx context.Context) (bool, error) {
	hello, err := s.hub.Hello(ctx)
	return err == nil && hello.ApprovalMirrors, nil
}

// mirrorsFor assembles the mirror projection with the root read catalogues.
func mirrorsFor(s *Service) approvaldurable.Mirrors {
	return approvaldurable.NewMirrors(
		s, s, &s.fleet.cards, inboxReadOnlyTools, inboxReadOnlyPhoneTools, historyTimeout,
	)
}

// The prepared flow's direct Service capabilities are embedded as narrow
// interfaces; the facts that convert root state into its values stay methods
// on preparedFacts.
type preparedAskSource interface {
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	OwnCard(ctx context.Context, ix proto.Interaction) proto.Interaction
	TryAutonomousPreparedCard(ctx context.Context, ix *proto.Interaction, op *approvalops.Operation) (approvalops.Outcome, bool, error)
}

type preparedPublicationSource interface {
	BindInteractionTodo(ctx context.Context, ix proto.Interaction) proto.Interaction
	PhysicalAliases(machine string) []string
	Record(ix proto.Interaction)
	Announce(ix proto.Interaction)
}

type preparedBurstSource interface {
	NoteCardBurstTripped(ix proto.Interaction, v cardburst.Verdict)
}

// preparedFacts is the root resource adapter for the prepared-card flow. It
// only binds real Service capabilities to the narrow interfaces
// approvaldurable.Prepared takes; the decisions stay in the durable package.
type preparedFacts struct {
	preparedAskSource
	preparedPublicationSource
	preparedBurstSource
	s *Service
}

func (f preparedFacts) OriginEvidence(ctx context.Context, machine, session string) (bool, error) {
	if err := f.s.conversationAvailable(ctx, machine, session); err != nil {
		return false, err
	}
	if !f.s.fleet.list.Previous(machine).Listed(session) {
		if _, ok := f.s.session(ctx, machine, session); !ok {
			return false, nil
		}
	}
	return true, nil
}

func (f preparedFacts) RestoreFleetCards(ctx context.Context) {
	if f.s.fleetOn() {
		f.s.RestoreInteractions(ctx)
	}
}

func (f preparedFacts) JustMeNow(machine, session string) bool {
	return f.s.meetingHooks().JustMeNow(machine, session)
}

func (f preparedFacts) CleanTitle(ix proto.Interaction) proto.Interaction {
	return screencard.CleanTitle(ix)
}

// NoteCardBurstTripped satisfies the durable burst seam; the coalesce-only tracker records the supervisor notice
// inside noteCardBurstNotice (no fail-closed denial).
func (s *Service) NoteCardBurstTripped(ix proto.Interaction, v cardburst.Verdict) {
	s.noteCardBurstNotice(ix, v)
}

func (f preparedFacts) ObserveBurst(ctx context.Context, ix proto.Interaction) cardburst.Verdict {
	return f.s.cardBurstTracker().Observe(f.s.cardBurstScope(ctx, ix), ix)
}

// preparedFor assembles the prepared-card value with zero side effects.
func preparedFor(s *Service) approvaldurable.Prepared {
	facts := preparedFacts{
		preparedAskSource:         s,
		preparedPublicationSource: s,
		preparedBurstSource:       s,
		s:                         s,
	}
	return approvaldurable.NewPrepared(
		resolvePortFor(s),
		&s.fleet.admissions,
		facts,
		facts,
		resolvePortFor(s),
		facts,
		facts,
		mirrorsFor(s),
	)
}
