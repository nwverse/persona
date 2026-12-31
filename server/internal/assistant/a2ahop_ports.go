package assistant

// The ports the A2A engine (a2ahop) works through, behind kernel/assembly's Deps adapter.

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	registerLoop(seam.NewLoopName("a2a-delivery"), func(s *Service, ctx context.Context) {
		s.a2aHop.A2ALoop(ctx)
	})
}

func (s *Service) DispatchCollabTurn(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
	return s.a2aHop.DispatchCollabTurn(ctx, req, live)
}

// newA2AHopPorts answers every A2A-specific question the engine asks. The platform base and session lookup are
// passed separately to assembly.NewA2AHop; the root never hands the assembly adapter *Service itself, which would
// promote its whole method set.
func newA2AHopPorts(s *Service) assembly.A2AHopPorts {
	return assembly.A2AHopPorts{
		Settings: func(ctx context.Context) a2ahop.SettingsView {
			st := s.settings(ctx)
			return a2ahop.SettingsView{
				Main:                      st.Main,
				RelayMaxHops:              autonomy.EffectiveRelayMaxHops(st.Permissions.SavedPolicy(), st.RelayMaxHops),
				RelayNoInterruptOwnerTurn: st.RelayNoInterruptOwnerTurn,
			}
		},
		TrackPolicy: func(ctx context.Context, space string) a2ahop.TrackPolicyView {
			p := s.trackPolicy(ctx, space)
			return a2ahop.TrackPolicyView{ConfirmOutbound: p.ConfirmsOutbound(), DenyMainRead: p.DeniesMainRead()}
		},
		SpaceTrack: func(ctx context.Context, slug string) (a2ahop.TrackInfo, bool) {
			te, ok := s.spaceTrack(ctx, slug)
			return a2ahop.TrackInfo{DirName: te.DirName, Config: te.Config}, ok
		},
		ComputerState: func(machine string) a2ahop.ComputerStateView {
			return a2ahop.ComputerStateView{State: s.computerState(machine).state}
		},
		WorkdirCatalog: func(ctx context.Context, dev a2ahop.Device) spaceprofileadapt.Catalog {
			return workdirCatalog(dev, s.tracks(ctx))
		},
		AssistantConversation: func(ctx context.Context, id string) (proto.Session, error) {
			return s.assistantConversation(ctx, id)
		},
		Models: func() *models.Component { return s.models() },
		MachineByName: func(ctx context.Context, id string) (a2ahop.Device, bool) {
			return s.machineByName(ctx, id)
		},
		MachineKnown: func(ctx context.Context, machine string) bool {
			if s.devs != nil {
				return s.devs.Has(machine)
			}
			dev, ok := s.machineByName(ctx, machine)
			return ok && dev.ID == machine
		},
		LogicalExecutionMachine: s.logicalExecutionMachine,
		FleetOn:                 func() bool { return s.fleetOn() },
		SessionNow:              s.sessionNow,
		LogicalPickConversation: func(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
			return s.logicalHistory().LogicalPickConversation(ctx, machine, session)
		},
		// The engine probes this dynamic value for its device notifier and in-turn Signal sink. The logical-history
		// convergence moved the old physicalDevices accessor behind logicalHistory().
		PhysicalDevices: func() any { return s.logicalHistory().PhysicalDevices() },
		GuestOf: func(ctx context.Context, machine, session string) ([]string, bool, error) {
			return s.guestOf(ctx, machine, session)
		},
		SelfSpace: func(ctx context.Context, self string) (string, bool) {
			return s.selfSpace(ctx, self)
		},
		NodeExecutable: func(ctx context.Context, machine string) string {
			return s.nodeExecutable(ctx, machine)
		},
		IsA2ASubagent: func(ctx context.Context, ref a2ahop.Ref) bool {
			return s.isA2ASubagent(ctx, ref)
		},
		ArchivedRow: func(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
			return s.archivedRow(ctx, machine, sid)
		},
		DeletedConversation: func(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error) {
			dc, ok, err := s.deletedConversation(ctx, machine, id)
			return a2ahop.DeletedConvView{Hidden: dc.Hidden}, ok, err
		},
		ConversationAvailable: func(ctx context.Context, machine, id string) error {
			return s.conversationAvailable(ctx, machine, id)
		},
		HiddenByDirectory: func(machine string, sess proto.Session) bool {
			return s.hiddenByDirectory(machine, sess)
		},
		IsArchived: func(id string) bool { return s.archive().Has(id) },
		IsBackground: func(ctx context.Context, id string) bool {
			return s.isBackground(ctx, id)
		},
		ConversationModelPurpose: func(ctx context.Context, machine, sid string) string {
			return s.conversationModelPurpose(ctx, machine, sid)
		},
		ProbeUnlistedSession: func(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView {
			p := s.probeUnlistedSession(ctx, machine, id, matchPrefix)
			return a2ahop.SessionPresenceView{Listed: p.listed, Absent: p.absent}
		},
		ReceiptRoute: func(machine, session string) a2ahop.ReceiptRouteView {
			return a2ahop.ResolveReceiptRoute(machine, session, s.logicalHistory().ReceiptRoute, s.nodeSession, s.sessionHiddenByHubDeletion)
		},
		PendingInteractionsForSession: func(machine, session string) []proto.Interaction {
			return s.pendingInteractionsForSession(machine, session)
		},
		MachinePending: func(ctx context.Context, machine string) bool {
			return s.machinePending(ctx, machine)
		},
		JustMeNow: func(machine, session string) bool {
			return s.meetingHooks().JustMeNow(machine, session)
		},
		IsAssistantRow: func(c proto.Session) bool { return s.isAssistantRow(c) },
		IsAside:        func(ctx context.Context, id string) bool { return s.isAside(ctx, id) },
		OutwardReader: func(ctx context.Context, machine, session string) bool {
			return s.outwardReader(ctx, machine, session)
		},
		AssistantCaller: func(ctx context.Context, machine, session string) bool {
			return s.assistantCaller(ctx, machine, session)
		},
		ListedAssistant: func(machine, session string) bool {
			return s.listedAssistant(machine, session)
		},
		IsShadowedAssistant: func(ctx context.Context, machine, sid string) bool {
			return s.isShadowedAssistant(s.settings(ctx), machine, sid)
		},
		SessionSpacePolicyBlocked: func(ctx context.Context, hintMachine, sid string) bool {
			return s.sessionSpacePolicyBlocked(ctx, hintMachine, sid)
		},
		QuoteWords: func(ctx context.Context, quote any) any {
			var qr *quoteverify.Request
			if q, ok := quote.(*quoteverify.Request); ok {
				qr = q
			}
			return s.quoteWords(ctx, qr)
		},
		RelayText: func(m a2ahop.Conv, words any) string {
			w, _ := words.(quoteWords)
			return relayText(relay.FromHopConv(m), w)
		},
		CardShownInTurnWithPrev: func(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool) {
			return s.fleet.cards.ShowInTurn(to, id, at, time.Now(), forWake)
		},
		CommitCardShownInTurnWake: func(to, id string, at time.Time) {
			s.fleet.cards.KeepShown(to, id, at)
		},
		UndoCardShownInTurn: func(to, id string, at, prevSince, prevInTurn time.Time) bool {
			return s.fleet.cards.UndoShown(to, id, at, prevSince, prevInTurn, time.Now())
		},
		RelayCanExpandEvent: func(ctx context.Context, machine, session string) bool {
			return s.relayCanExpandEvent(ctx, machine, session)
		},
		BudgetSystemEvent: func(ctx context.Context, machine, session string, event a2ahop.SystemEventView) (string, error) {
			return s.budgetSystemEvent(ctx, machine, session, systemEvent{
				budget:       event.Budget,
				key:          event.Key,
				title:        event.Title,
				source:       event.Source,
				status:       event.Status,
				link:         event.Link,
				payload:      event.Payload,
				excerpt:      event.Excerpt,
				excerptBytes: event.ExcerptBytes,
			})
		},
		PublishSessions: func(machine string) { s.publishSessions(machine) },
		PutConversationCategories: func(ctx context.Context, machine, sid string, params map[string]any) {
			s.putConversationCategories(ctx, machine, sid, params)
		},
		DismissAgentSendReplyTarget: func(self string, ref a2ahop.SessionRef, at time.Time) {
			s.dismissAgentSendReplyTarget(self, ref, at)
		},
		NotifyMCPChanges: func() { s.mcpChanges.Notify() },
		CredentialRevoked: func(ctx context.Context, id string) (bool, error) {
			return s.hub.CredentialRevoked(ctx, id)
		},
		ManagerID: func() string { return s.id },
		AdoptedTaskEntry: func(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
			return s.adoptedTaskEntry(ctx, machine, c)
		},
		StartResolved: func(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody a2ahop.CustodyMeta) (proto.Session, error) {
			return s.startResolved(ctx, r, params, launchCustodyMeta{
				ParentKind:    custody.ParentKind,
				ParentMachine: custody.ParentMachine,
				ParentSession: custody.ParentSession,
				Origin:        custody.Origin,
				A2ATaskID:     custody.A2ATaskID,
				TodoID:        custody.TodoID,
			})
		},
		PrepareSpace: func(ctx context.Context, machine, space string) (string, error) {
			return s.prepareSpace(ctx, machine, space)
		},
		AgentWorkdirBlocked: func(ctx context.Context, m a2ahop.Device, cwd string) bool {
			return s.agentWorkdirBlocked(ctx, m, cwd)
		},
		CallerCwd: func(ctx context.Context, machine, session string) string {
			return s.callerCwd(ctx, machine, session)
		},
		CallerCapabilityCeiling: func(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
			return s.callerCapabilityCeiling(ctx, machine, sessionID, assistantEntry...)
		},
		CheckDispatchCapacity: func(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error {
			return s.checkDispatchCapacity(ctx, from, now, surface)
		},
		AdmitA2ALaunchBudget: func(ctx context.Context, from a2ahop.Ref, taskID string) error {
			return budgetRuntime(s).ReserveDispatch(ctx, from.Machine, from.Session, taskID)
		},
		AdmitA2AStopLoss: func(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error {
			var callerTodo string
			if from.Session != "" {
				if t, ok := s.taskOf(ctx, from.Machine, from.Session); ok {
					callerTodo = t.ID
				}
			}
			if err := checkStopLossStart(s, ctx, callerTodo, to.Machine, launcher, model); err != nil {
				return err
			}
			if to.Session != "" {
				if t, ok := s.taskOf(ctx, to.Machine, to.Session); ok && t.ID != "" && t.ID != callerTodo {
					return checkStopLossStart(s, ctx, t.ID, to.Machine, launcher, model)
				}
			}
			return nil
		},
		PropagateA2ATaint: func(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint {
			return s.autonomyEngine().PropagateTaint(ctx, s.canonical(from.Machine), from.Session, extra, text, nil, "", sessionScoped, time.Now())
		},
		RecordSessionContentTaint: func(machine, session string, ct *proto.ContentTaint) {
			s.autonomyEngine().SetSessionContentTaint(s.canonical(machine), session, ct, time.Now())
		},
		AgentStartListTimeout: func() time.Duration { return agentStartListTimeout },
		StartResultUnknown:    func(err error) bool { return startResultUnknown(err) },
		SendUnknown:           func(err error) bool { return sendUnknown(err) },
		RecordA2ASubagent:     func(t *a2ahop.Task) { s.recordA2ASubagent(t) },
		ForgetA2ASubagent:     func(taskID string) { s.forgetA2ASubagent(taskID) },
		A2ACanSendMessage: func(ctx context.Context, from, to a2ahop.Ref, text string) error {
			return s.a2aCanSendMessage(ctx, from, to, text)
		},
		RefusalStops:    s.refusalStops,
		OwnerTurnActive: func(sessionID string, now time.Time) bool { return s.relays.OwnerTurnActive(sessionID, now) },
		CheckHop: func(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (int, bool, error) {
			return s.relays.HopCheck(ctx, from, to, now, fromMain, maxHops, verify)
		},
		ConsumeHopAnswer:   func(ctx context.Context, session string) { s.relays.TakeHopAnswer(ctx, session) },
		RecordDeliveredHop: func(ctx context.Context, t *a2ahop.Task, e a2ahop.Event) { s.relays.ObserveHop(ctx, t, e) },
		TakeQueued: func(conversation string, durable, reserve bool, drop func(a2ahop.Conv) bool) []a2ahop.Conv {
			return s.relays.TakeQueued(conversation, durable, reserve, drop)
		},
		RestoreQueued: func(conversation string, msgs []a2ahop.Conv) bool { return s.relays.RestoreQueued(conversation, msgs) },
		QueuedFor:     func(id string) int { return s.relays.QueueCount(id) },
		RelayDelivered: func(ctx context.Context, to string, m a2ahop.Conv) {
			s.relayDeliveredWithLater(ctx, to, relay.FromHopConv(m), false)
		},
		QueueFind: func(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool) { return s.relays.FindQueued(id, pred) },
	}
}
