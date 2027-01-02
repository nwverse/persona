package relay

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// The rules of the owner's follow-up interval (#52130): what can wait for a conversation's next supervision round, and
// what ends that wait.

// SentAlone: a task result and a decision with images are messages of their own, ahead of the round they came with.
func SentAlone(g supervisequeue.Signal) bool {
	return g.TaskResultID != "" || g.DecisionImageAskKey != ""
}

// StartsRound reports whether supervision message m is a round, which the next one keeps its distance from.
func (m Message) StartsRound() bool {
	signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
	return m.Tool == SuperviseTool && !slices.ContainsFunc(signals, SentAlone)
}

// AllWaitForRound: nothing in list keeps its round from waiting.
func AllWaitForRound(list []supervisequeue.Signal) bool {
	return !slices.ContainsFunc(list, func(g supervisequeue.Signal) bool { return !WaitsForRound(g) })
}

// HeldForRound reports whether g stays where it is while another conversation's round or an urgent signal goes out.
func HeldForRound(g supervisequeue.Signal, now time.Time) bool {
	return WaitsForRound(g) && g.BatchUntil.After(now.Add(time.Second))
}

// DigestDue is how long until pending is to be looked at (false: nothing is pending): an urgent signal after its gather,
// every other one also every after last, the spacing all conversations share, and at its own deadline. digest says that the
// digest's verdicts count. Without it this is the legacy schedule, which ignores them.
func DigestDue(now, last time.Time, pending []supervisequeue.Signal, gather, every time.Duration, digest bool) (time.Duration, bool) {
	return due(now, last, pending, gather, every, func(g supervisequeue.Signal) (bool, bool) {
		atOnce := SignalClass(g).AtOnce() || digest && DigestAtOnce(g)
		return atOnce, atOnce
	})
}

// RoundDue is DigestDue under an interval: what waits for the next round keeps its deadline. Only notices keep the shared
// spacing, as before, because a leader Agent's have no other.
func RoundDue(now, last time.Time, pending []supervisequeue.Signal, gather, every time.Duration) (time.Duration, bool) {
	return due(now, last, pending, gather, every, func(g supervisequeue.Signal) (bool, bool) { return DigestAtOnce(g), !WaitsForRound(g) })
}

func due(now, last time.Time, pending []supervisequeue.Signal, gather, every time.Duration, goes func(supervisequeue.Signal) (unspaced, atOnce bool)) (time.Duration, bool) {
	var next supervisequeue.DigestDue
	for _, g := range pending {
		unspaced, atOnce := goes(g)
		var spaced time.Time
		if !last.IsZero() && !unspaced {
			spaced = last.Add(every)
		}
		next.Add(g.GatherAt(gather), g.RetryHold.Due(g.NotBefore), spaced, g.BatchUntil, atOnce)
	}
	return next.Wait(now)
}

// RoundWaits reports whether what is queued for conversation to can wait for its next round. Something that cannot ends
// the wait, also when it is still gathered: some signals never queue, as they are checked again right before the send,
// and they need the queue empty. waits says whether a signal can wait as its to-do is now, and target is where it goes.
func (v SignalView) RoundWaits(to string, waits func(supervisequeue.Signal) bool, target func(supervisequeue.Signal) string) bool {
	for _, m := range v.Queues[to] {
		if m.Tool != SuperviseTool {
			continue
		}
		signals, ok := supervisequeue.DecodeSignals[supervisequeue.Signal](m.Signals)
		if !ok || slices.ContainsFunc(signals, func(g supervisequeue.Signal) bool { return !waits(g) }) {
			return false
		}
	}
	for _, g := range v.Pending {
		if !waits(g) && target(g) == to {
			return false
		}
	}
	return true
}

// RoundsQueued is the conversations that a supervision message waits for.
func (v SignalView) RoundsQueued() (to []string) {
	for id, queue := range v.Queues {
		if slices.ContainsFunc(queue, func(m Message) bool { return m.Tool == SuperviseTool }) {
			to = append(to, id)
		}
	}
	return to
}
