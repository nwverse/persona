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

	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"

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
		AssistantConversation: s.assistantConversation,
		Models:                s.models,
		MachineByName:         s.machineByName,
		MachineKnown: func(ctx context.Context, machine string) bool {
			if s.devs != nil {
				return s.devs.Has(machine)
			}
			dev, ok := s.machineByName(ctx, machine)
			return ok && dev.ID == machine
		},
		LogicalExecutionMachine: s.logicalExecutionMachine,
		FleetOn:                 s.fleetOn,
		SessionNow:              s.sessionNow,
		LogicalPickConversation: func(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
			return s.logicalHistory().LogicalPickConversation(ctx, machine, session)
		},
		// The engine probes this dynamic value for its device notifier and in-turn Signal sink. The logical-history
		// convergence moved the old physicalDevices accessor behind logicalHistory().
		PhysicalDevices: func() any { return s.logicalHistory().PhysicalDevices() },
		GuestOf:         s.guestOf,
		SelfSpace:       s.selfSpace,
		NodeExecutable:  s.nodeExecutable,
		IsA2ASubagent:   s.isA2ASubagent,
		ArchivedRow:     s.archives().Lookup,
		DeletedConversation: func(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error) {
			dc, ok, err := s.deletedConversation(ctx, machine, id)
			return a2ahop.DeletedConvView{Hidden: dc.Hidden}, ok, err
		},
		ConversationAvailable:    s.conversationAvailable,
		HiddenByDirectory:        s.hiddenByDirectory,
		IsArchived:               func(id string) bool { return s.archive().Has(id) },
		IsBackground:             s.isBackground,
		ConversationModelPurpose: s.conversationModelPurpose,
		ProbeUnlistedSession: func(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView {
			p := s.probeUnlistedSession(ctx, machine, id, matchPrefix)
			return a2ahop.SessionPresenceView{Listed: p.listed, Absent: p.absent}
		},
		ReceiptRoute: func(machine, session string) a2ahop.ReceiptRouteView {
			return a2ahop.ResolveReceiptRoute(machine, session, s.logicalHistory().ReceiptRoute, s.nodeSession, s.sessionHiddenByHubDeletion)
		},
		PendingInteractionsForSession: s.pendingInteractionsForSession,
		MachinePending:                s.machinePending,
		JustMeNow: func(machine, session string) bool {
			return s.meetingHooks().JustMeNow(machine, session)
		},
		IsAssistantRow:  s.isAssistantRow,
		IsAside:         s.isAside,
		OutwardReader:   s.outwardReader,
		AssistantCaller: s.assistantCaller,
		ListedAssistant: s.listedAssistant,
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
		RelayCanExpandEvent: s.relayCanExpandEvent,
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
		PublishSessions:             s.publishSessions,
		PutConversationCategories:   s.putConversationCategories,
		DismissAgentSendReplyTarget: s.dismissAgentSendReplyTarget,
		NotifyMCPChanges:            func() { s.mcpChanges.Notify() },
		CredentialRevoked: func(ctx context.Context, id string) (bool, error) {
			return s.hub.CredentialRevoked(ctx, id)
		},
		ManagerID:        func() string { return s.id },
		AdoptedTaskEntry: s.adoptedTaskEntry,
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
		PrepareSpace:            s.prepareSpace,
		AgentWorkdirBlocked:     s.agentWorkdirBlocked,
		CallerCwd:               s.callerCwd,
		CallerCapabilityCeiling: s.callerCapabilityCeiling,
		CheckDispatchCapacity:   s.checkDispatchCapacity,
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
			if err := s.stopLossTargets().CheckStart(ctx, callerTodo, to.Machine, launcher, model); err != nil {
				return err
			}
			if to.Session != "" {
				if t, ok := s.taskOf(ctx, to.Machine, to.Session); ok && t.ID != "" && t.ID != callerTodo {
					return s.stopLossTargets().CheckStart(ctx, t.ID, to.Machine, launcher, model)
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
		StartResultUnknown:    startResultUnknown,
		SendUnknown:           sendUnknown,
		RecordA2ASubagent:     s.recordA2ASubagent,
		ForgetA2ASubagent:     s.forgetA2ASubagent,
		A2ACanSendMessage:     s.a2aCanSendMessage,
		RefusalStops:          s.refusalStops,
		OwnerTurnActive:       func(sessionID string, now time.Time) bool { return s.relays.OwnerTurnActive(sessionID, now) },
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
