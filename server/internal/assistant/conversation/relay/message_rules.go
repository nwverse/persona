package relay

import (
	"cmp"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

func (msg Message) StandalonePermission() bool {
	return msg.Card != "" && cardpolicy.StandalonePermissionTool(msg.Tool)
}

func (m Message) WatchesCardWake() bool {
	return m.Tool == AskAnswerTool && m.Owner || m.StandalonePermission()
}

// HoldsSupervisionTurn reports whether delivering msg opens a supervised turn.
func (msg Message) HoldsSupervisionTurn() bool {
	return msg.Tool == SuperviseTool || msg.StandalonePermission()
}

func (msg Message) Source() *proto.MessageSource {
	return supervisequeue.RelayMessageSource(msg.Tool, msg.From, msg.FromTitle, msg.State, ApprovalResultFrom, msg.ApprovalResultMarker, SuperviseTool, NoticeTool, AskAnswerTool, ExtensionEventTool, ExternalQuietTool, noticeSourceTools, msg.StandalonePermission(), msg.Owner, prompts.ParseInjected(msg.Text) == nil,
		msg.Quote != nil, // only a quote the hub verified for this sender (relay_quote.go) is the owner's words
	)
}

func (msg Message) DecisionWaiting() bool {
	return supervisequeue.DecisionWaiting(msg.Tool, msg.State, AskAnswerTool, SuperviseTool, NoticeTool, msg.Urgent, msg.StandalonePermission())
}

// NoticeSource: the message is a notice of the hub's own, whose title says enough and whose text goes in as written.
func (msg Message) NoticeSource() bool { return slices.Contains(noticeSourceTools, msg.Tool) }

// Tier is the priority tier the message waits in.
func (msg Message) Tier() int { return relaypriority.QueueTier(msg.Tool, msg.Priority) }

func (msg Message) Rank() int { return msg.RankIn(false) }

func (msg Message) RankIn(lead bool) int { return msg.RankInWith(lead, false) }

func (msg Message) RankInWith(lead, urgentRelay bool) int {
	return supervisequeue.RelayRankInWith(msg.Tool, AskAnswerTool, NoticeTool, msg.Handover, msg.DecisionWaiting(), lead, msg.Priority, urgentRelay)
}

func (msg Message) FailedStartWake() bool {
	if msg.Tool != SuperviseTool || !msg.Urgent {
		return false
	}
	signals, ok := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	return ok && slices.ContainsFunc(signals, func(g supervisequeue.Signal) bool { return g.Kind == supervisequeue.SigFailed })
}

func (m Message) WakeMeta(inDoubt bool) reconcile.WakeMeta {
	sigs, structured := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
	tracked := structured && slices.ContainsFunc(sigs, func(g supervisequeue.Signal) bool { return g.HasTodoDelivery() || g.TaskResultID != "" })
	return reconcile.NewWakeMeta(m.Tool, m.From, m.State, m.WakeReason, structured && len(sigs) > 0, tracked,
		!m.TriedAt.IsZero() || m.Looks > 0 || !m.LookAfter.IsZero(), inDoubt || !m.DoubtedAt.IsZero(), m.DeliveryQueued, m.Withdrawn,
		m.Owner, m.Private, m.Quote != nil, m.Handover != "", m.Answers != "", m.Card != "", m.Continuation, m.TodoDeliveryID != "", m.Chat != nil, !m.Due.IsZero()).OnOwnClock(m.Tool == SuperviseTool && AnyDecision(sigs)) // a decision's escalation times its own QueuedAt
}

// QueuedAs is msg taking queued message old's place: it has waited since old was queued.
func (msg Message) QueuedAs(old Message) Message {
	msg.QueuedAt, msg.Depth = old.QueuedAt, old.Depth
	return msg
}

// Replacing is msg taking queued message old's place at now; it has waited since old queued (QueuedAs).
func (msg Message) Replacing(old Message, now time.Time) Message {
	msg = msg.QueuedAs(old)
	msg.DecisionAt = time.Time{}
	if msg.DecisionWaiting() {
		if old.DecisionWaiting() {
			msg.DecisionAt = old.DecisionAt
		} else {
			msg.DecisionAt = now.UTC()
		}
	}
	return msg
}

func (msg Message) DecisionSince() time.Time {
	return supervisequeue.DecisionSince(msg.DecisionAt, msg.QueuedAt, msg.At)
}

func (msg Message) QueuedSince() time.Time {
	return supervisequeue.QueuedSince(msg.QueuedAt, msg.At)
}

// UnresolvedSupervision reports whether msg is a supervision relay whose transcript outcome is not yet reconciled.
func (msg Message) UnresolvedSupervision() bool {
	return msg.Tool == SuperviseTool && (!msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Withdrawn)
}

func (m Message) ConversationSend() bool { return m.Tool == "conversation_send" && m.From != "" }

func (m Message) WatchedKeptSend() bool { return keptwatch.WatchedSend(m.Tool, m.From, m.NoWake) }

func (m Message) KeptUnwoken(lookBy time.Time) Message {
	m.DeferredWake, m.LookBy = false, cmp.Or(m.LookBy, lookBy)
	return m
}

func (msg Message) AttemptWaitKey() string {
	return supervisequeue.AttemptWaitKey((*Stored)(&msg))
}

// FromPerson reports whether msg carries what a person said or decided, so the closed gate (safetyrefusal) lets it through.
func (msg Message) FromPerson() bool {
	return msg.Quote != nil || msg.Tool == AskAnswerTool && safetyrefusal.FromPerson(msg.ApprovalResultMarker, msg.Text)
}

// ReadyInTurn reports whether a queued conversation relay is eligible to be claimed now.
func (m Message) ReadyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && m.Quote == nil && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

func (msg *Message) ClearAttemptState() { supervisequeue.ClearRelayAttempt((*Stored)(msg)) }

var noticeSourceTools = []string{
	PrFollowupTool, TaskEndTool, RefusedTool, relaypriority.RelayAlertTool, keptwatch.Tool, PushDeliveryFailedTool, SpawnNoticeTool, ChatReplyTool, "compact_audit", "promise_check"}
