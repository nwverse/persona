package supervisequeue

import (
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"slices"
	"strings"
	"time"
)

// Clone is g with nothing in it shared: whoever has the one cannot change the other. Nil and empty lists stay what they
// are, and so does what only this process remembers.
func (g Signal) Clone() Signal {
	g.BgJob, g.WakeDelivery, g.CoveredByDone = copied(g.BgJob), copied(g.WakeDelivery), copied(g.CoveredByDone)
	g.MergeTrainTurn, g.WriteConflict, g.Thread = copied(g.MergeTrainTurn), copied(g.WriteConflict), copied(g.Thread)
	g.RenderedDetail, g.ReservedFrom, g.Breaker = copied(g.RenderedDetail), copied(g.ReservedFrom), copied(g.Breaker)
	g.PendingPredecessors, g.MergedPRs, g.BlockerPRs = slices.Clone(g.PendingPredecessors), slices.Clone(g.MergedPRs), slices.Clone(g.BlockerPRs)
	g.Deliveries, g.AgentSendTargets, g.Unlinked = slices.Clone(g.Deliveries), slices.Clone(g.AgentSendTargets), slices.Clone(g.Unlinked)
	g.Evidence, g.Cards, g.Outage = slices.Clone(g.Evidence), slices.Clone(g.Cards), g.Outage.Clone()
	if g.ClosedChildren = copied(g.ClosedChildren); g.ClosedChildren != nil {
		children := slices.Clone(g.ClosedChildren.Children)
		for i := range children {
			children[i].PRs = slices.Clone(children[i].PRs)
		}
		g.ClosedChildren.Children = children
	}
	if g.Decision = copied(g.Decision); g.Decision != nil {
		g.Decision.Options = slices.Clone(g.Decision.Options)
	}
	if g.Inbox = copied(g.Inbox); g.Inbox != nil {
		g.Inbox.PRs = slices.Clone(g.Inbox.PRs)
	}
	return g
}

func copied[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// CloneSignals is list with each of them cloned.
func CloneSignals(list []Signal) []Signal {
	out := slices.Clone(list)
	for i := range out {
		out[i] = out[i].Clone()
	}
	return out
}

func (g Signal) MatterWake() bool {
	return g.Kind == truth.Unattended || g.Kind == truth.Escalated
}

func (g Signal) Level() string {
	if g.Kind == SigParkedSummary {
		return SupervisionInfo
	}
	if g.Kind == SigReport && g.Report == UpReportProgress {
		return SupervisionInfo
	}
	return SupervisionTriage
}

// PRConflictURL returns the PR URL carried by a SigPRConflict signal, falling back to the prefix before "@" in Key
// for signals queued without PRURL before multi-PR conflict tracking (#15611).
func (g Signal) PRConflictURL() string {
	if g.PRURL != "" {
		return g.PRURL
	}
	if url, _, ok := strings.Cut(g.Key, "@"); ok && url != "" {
		return url
	}
	return ""
}

// ID names what a newer signal replaces while it waits: the task's signal of that kind (scoped per agent when attributed).
func (g Signal) ID() string {
	var mergeRepo, conflictPeer, inboxTo, leaderID, replyID string
	if g.Kind == leaderdown.Kind {
		leaderID = leaderdown.ID(g.Machine, g.Session)
	} else if g.Kind == SigAgentSendReplies {
		replyID = agentwait.ReplyWakeID(g.Todo, g.To)
	}
	if g.Kind == SigMergeTrainTurn && g.MergeTrainTurn != nil {
		mergeRepo = g.MergeTrainTurn.RepoKey
	}
	if g.Kind == SigWriteConflict && g.WriteConflict != nil {
		conflictPeer = g.WriteConflict.PeerTodo
	}
	if g.Kind == SigInbox && g.Inbox != nil {
		inboxTo = g.Inbox.ToAgent
	}
	d := DescribeSlot(g.Todo, g.Kind, g.Key, g.Report, g.Machine, g.Session, g.To).
		WithPR(g.PRURL, g.PREventID, g.DeliveryAssociationPR, g.GenerationKey).
		WithRoute(mergeRepo, conflictPeer, inboxTo, leaderID, replyID).
		WithFlags(g.HasTodoDelivery(), len(g.Cards) > 0, g.InboxForwardFailed(), g.DecisionHandback(), g.Kind == truth.Escalated,
			g.Kind == SigParkedDue && strings.HasSuffix(g.Key, WakeRefusalSuffix) || g.Kind == SigOwnerWords || g.Kind == bgjob.Alert || g.Kind == bgjob.Escalated || g.Kind == bgjob.Completed || g.Kind == SigNeedsUserExternalInfo)
	return SignalSlotID(d, taskapp.NormalizePRURL)
}

// Own names g among those its task's Agents may have of one kind, which share a slot.
func (g Signal) Own() string { return strings.TrimSuffix(g.ID()+"@"+g.Session, "@") }

// SameAgent says g and cur are of one task and kind, and not of two Agents.
func (g Signal) SameAgent(cur Signal) bool {
	return g.ID() == cur.ID() && (g.Session == cur.Session || g.Session == "" || cur.Session == "")
}

func (g Signal) Identity() (string, string) { return g.ID(), g.Key }

func (g Signal) DecisionHandback() bool {
	return IsDecisionHandoff(g.Kind, g.Key, g.Handoff)
}

func (g Signal) InboxForwardFailed() bool {
	return g.Kind == SigInbox && g.Report == InboxForwardFailure && g.Inbox != nil
}

func (g Signal) TodoV2Wake() bool {
	switch g.Kind {
	case SigBlockersUnblocked, SigMergeTrainTurn, SigWriteConflict:
		return true
	}
	return false
}

func (g Signal) DeadlineWake() bool {
	return (g.Kind == SigStuck || g.Kind == SigStuckEscalated) && OverdueSignal(g.Key)
}

// FailedGeneration names the start event independently of its queue position. queueSignal keeps At of an older
// pending failure to preserve its place, so At alone cannot decide which of two attempts is newer.
func (g Signal) FailedGeneration() time.Time {
	if !g.Generation.IsZero() {
		return g.Generation
	}
	return g.At // documents written by the first WIP version have no separate generation
}

func (g Signal) OrdinaryTaskReview() bool {
	return g.Kind == SigReview && g.Recipient == "" && g.Rewound.IsZero() && !g.ParkWake && !g.Handoff && !g.ExternalPRReview()
}

// SupervisorFollowUp is a decision backstop, not routine noise or a turn judgment.
func (g Signal) SupervisorFollowUp() bool {
	return g.Kind == SigIdle && strings.HasPrefix(g.Key, "supervisor-follow-up:")
}

func (g Signal) ReportedBlock() bool {
	return g.Kind == SigStalled && g.Report == UpReportBlocked
}

func (g Signal) ExternalPRReview() bool {
	return g.Kind == SigReview && strings.HasPrefix(g.Key, ExternalPRReviewPrefix)
}

// Outcome reports whether g is told also where only outcomes are.
func (g Signal) Outcome() bool {
	return Outcome(g.Kind, g.Report, g.InboxForwardFailed(), g.CoveredByDone != nil && g.CoveredByDone.HealthReason != "")
}

func (g Signal) DoneReport() bool { return g.Kind == SigReport && g.Report == UpReportDone }

// MatchesReply reports whether g, kept under id, tells self (empty: anybody) of the replies to what was sent for todoID.
func (g Signal) MatchesReply(id, self, todoID string) bool {
	return g.Kind == SigAgentSendReplies && g.Todo == todoID && strings.HasPrefix(id, todoID+"|"+SigAgentSendReplies+"@") && (self == "" || g.To == self)
}

func (g Signal) ReplyNotice() agentwait.ReplyNotice {
	return agentwait.PendingReply(g.To, g.Todo, g.Key, g.AgentSendReplyWake, g.At, g.NotBefore, g.AgentSendReplyWakeInterval, g.AgentSendTargets)
}

func (g Signal) HasTodoDelivery() bool { return len(g.Deliveries) != 0 }

// ToldAlone: the message that tells g may not be told with others. A task's result is known by the message that tells it,
// and a progress note with a delivery to account for would be left out beside what came after it.
func (g Signal) ToldAlone() bool {
	return g.TaskResultID != "" || g.HasTodoDelivery() && IsSupersededTransient(g.Kind, g.Report, g.Handoff)
}

// OneRound returns what says whether one round can also tell list, asked of each message in turn. It can not when list has
// another delivery of a task and kind that the round tells already: only the newer would be said, and the other's receipt
// never settled.
func OneRound() func(list []Signal) bool {
	told := map[string]Signal{}
	return func(list []Signal) bool {
		for _, g := range list {
			if cur, ok := told[g.ID()]; ok && !slices.Equal(cur.Deliveries, g.Deliveries) {
				return false
			}
		}
		for _, g := range list {
			told[g.ID()] = g
		}
		return true
	}
}

func (g Signal) TurnScopedReport() bool {
	return g.Kind == SigReport && g.DeliveryAssociationPR == "" && TurnScopedReportKey(g.Key)
}

func (g Signal) TurnScopedIdle() bool {
	return g.Kind == SigIdle && !g.DecisionHandback() && !g.SupervisorFollowUp()
}

func (g Signal) TurnTime() time.Time {
	return SignalTurnTime(g.Kind == SigReport, g.Kind == SigIdle, g.Key, g.LatestReportAt, g.At)
}

// TurnScoped is g as the turn ledger's handled marks read it.
func (g Signal) TurnScoped() TurnScoped {
	report := g.TurnScopedReport()
	return NewTurnScoped(g.Todo, g.Key, report, !report && g.TurnScopedIdle(), g.TurnTime(), g.At)
}

// TurnSignalKind: a signal that says how a turn ended, kept on its turn.
func (g Signal) TurnSignalKind() bool {
	return !g.SupervisorFollowUp() && !g.ExternalPRReview() && (g.Kind == SigReview || g.Kind == SigIdle || g.Kind == SigUnjudged || g.Kind == SigInterrupted)
}

func (g Signal) GatherAt(gather time.Duration) time.Time {
	if g.Kind == SigIdle && g.Handoff || g.TaskResultID != "" {
		return g.At
	}
	return g.At.Add(gather)
}

func (g Signal) Meta() SignalMeta {
	return DescribeSignal(g.Todo, g.ID(), g.Kind, g.Report, g.Handoff, g.At)
}

func (g Signal) NotBeforePending(now time.Time) bool {
	return g.RetryHold.Pending(now) || Holds(g.NotBefore, now, g.Kind == SigOutageRecovery)
}

func (g Signal) IsStop() bool { return g.Kind == SigAllStopped }

// StopOwnership: only the reservation that read a pending row can retire it.
func (g Signal) StopOwnership() Owner {
	return Ownership(g.Generation, g.To, g.Recipient)
}

func (g Signal) SameStopOwner(other Signal) bool {
	return g.StopOwnership() == other.StopOwnership()
}

// LeaderEvent is what g settles: a stop, or its place in a message to a leader.
func LeaderEvent(g Signal) StopReceipt {
	if !g.IsStop() {
		return LeaderMember(g.Todo, g.ID(), g.Key, g.RetryEpoch)
	}
	return StopEvent(g.Todo, g.Key, g.To, g.Recipient, g.Generation)
}

// WithoutDeliveries is list without the signals the to-do outbox accounts for.
func WithoutDeliveries(list []Signal) []Signal {
	return slices.DeleteFunc(slices.Clone(list), Signal.HasTodoDelivery)
}
