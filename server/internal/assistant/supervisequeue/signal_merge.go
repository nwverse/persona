package supervisequeue

import (
	"cmp"
	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

// SameJobWake: the outbox slot is stable across reminders. An older in-flight digest
// must never acknowledge a replacement in that slot.
func (g Signal) SameJobWake(other Signal) bool {
	return g.BgJob == other.BgJob || g.BgJob != nil && other.BgJob != nil && *g.BgJob == *other.BgJob
}

// Over is g in the place of cur, which was not told: that cur was rewound goes on with g, also when g is the watch's sight of cur itself.
// Another Agent's was not rewound.
func (g Signal) Over(cur Signal) Signal {
	if !g.SameAgent(cur) {
		return g
	}
	g.Untold = g.Untold || cur.Untold
	if cur.Key == g.Key {
		g.Rewound = cmp.Or(g.Rewound, cur.Rewound)
	}
	return g
}

func (g Signal) MergeWait(cur Signal) Signal {
	if g.Kind == SigAllStopped {
		g.PendingPredecessors = RecordPredecessors(g.Key, g.PendingPredecessors, cur.Key, cur.PendingPredecessors)
	}
	if cur.Key == g.Key {
		g.RetryHold = g.RetryHold.Later(cur.RetryHold)
		if g.Kind == SigAllStopped {
			g.Generation = laterReportTime(cur.Generation, g.Generation)
			g.NotBefore, g.To = g.RetryHold.Reobserve(cur.NotBefore, g.NotBefore, cur.To, g.To)
		}
	}
	return g
}

// MergeReplyPolicy is g with the replies cur still had to tell of. both: they are two of that kind; otherwise it is g.
func (g Signal) MergeReplyPolicy(cur Signal) (_ Signal, both bool) {
	if cur.Kind != SigAgentSendReplies || g.Kind != SigAgentSendReplies {
		return g, false
	}
	g.NotBefore, g.AgentSendReplyWakeInterval = agentwait.MergeReplyWakeTiming(cur.NotBefore, cur.AgentSendReplyWakeInterval, g.NotBefore, g.AgentSendReplyWakeInterval)
	g.AgentSendTargets = agentwait.MergeReplyWakeTargets(cur.AgentSendTargets, g.AgentSendTargets)
	g.Detail, g.AgentSendIncomplete, g.At, _ = agentwait.FormatReplyWakeTargets(g.AgentSendTargets)
	return g, true
}

func (g Signal) NewerFailureThan(other Signal) bool {
	return g.FailedGeneration().After(other.FailedGeneration())
}

func (g Signal) TrimStopLineage(keys []string) Signal {
	g.PendingPredecessors = slices.DeleteFunc(slices.Clone(g.PendingPredecessors), func(k string) bool { return slices.Contains(keys, k) })
	return g
}

func removeStopAncestors(g Signal, keys []string) Signal {
	trimmed := g.TrimStopLineage(keys)
	if len(trimmed.PendingPredecessors) != len(g.PendingPredecessors) {
		trimmed.Untold = false
	}
	return trimmed
}

// PreserveIdleHandoff lets a newer turn idle replace the handoff's key without erasing the undelivered decision.
func PreserveIdleHandoff(cur, next Signal) Signal {
	if cur.Kind == SigIdle && next.Kind == SigIdle && cur.Handoff && !next.Handoff {
		next.Handoff = true
		next.Detail = cur.Detail
	}
	return next
}

// JoinReports folds two queued reports of the same kind in arrival order.
func JoinReports(cur, g Signal) Signal {
	g.LatestReportAt = FoldReportTime(cur.Key, g.Key, cur.LatestReportAt, g.LatestReportAt)
	if g.Key != "" && cur.Key == g.Key {
		return g
	}
	g.At = cur.At
	// A call's permission observation cannot vouch for a report made by another call.
	g.SourcePermission = proto.SourcePermission{}
	g.Detail = JoinReportDetail(cur.Detail, g.Detail)
	g.Evidence = JoinReportEvidence(cur.Evidence, g.Evidence)
	if g.Step == 0 {
		g.Step, g.Steps = cur.Step, cur.Steps
	}
	return g
}

// JoinInbox is inbox signal g in the place of cur, which still waits to be told: the newest item, with the messages of
// both.
func JoinInbox(cur, g Signal) Signal {
	if cur.Inbox == nil || g.Inbox == nil {
		return g
	}
	in := *g.Inbox
	in.Count += cur.Inbox.Count
	g.Inbox = &in
	return g
}

// JoinOutageRecovery coalesces two SigOutageRecovery signals for the same task during one outage.
// When cur and next carry the same hold Key (for example during restore or queue merge), it keeps
// the richer snapshot idempotently without double-counting suppressed symptoms.
func JoinOutageRecovery(cur, next Signal) Signal {
	if cur.Outage == nil {
		return next
	}
	if next.Outage == nil {
		return cur
	}
	out := cur
	meta := cur.Outage.Clone()
	in := next.Outage
	if cur.Key != "" && next.Key != "" && cur.Key == next.Key {
		if in.Suppressed > meta.Suppressed {
			meta.Suppressed = in.Suppressed
		}
		if in.Interrupted > meta.Interrupted {
			meta.Interrupted = in.Interrupted
		}
		if in.Unjudged > meta.Unjudged {
			meta.Unjudged = in.Unjudged
		}
	} else {
		added := max(in.Suppressed, 1)
		meta.Suppressed += added
		meta.Interrupted += in.Interrupted
		meta.Unjudged += in.Unjudged
	}
	for _, tk := range in.TurnKeys {
		meta.AddTurnKey(tk.Kind, tk.Key)
	}
	if !in.LatestAt.Before(meta.LatestAt) {
		meta.LatestAt = in.LatestAt
		if in.LatestKind != "" {
			meta.LatestKind = in.LatestKind
		}
		if in.LatestDetail != "" {
			meta.LatestDetail = in.LatestDetail
		}
		if next.Detail != "" {
			out.Detail = next.Detail
		}
		if next.Machine != "" {
			out.Machine = next.Machine
		}
		if next.Session != "" {
			out.Session = next.Session
		}
	}
	if meta.Provider == "" {
		meta.Provider = in.Provider
	}
	if meta.Source == "" {
		meta.Source = in.Source
	}
	meta.GateHeld = meta.GateHeld || in.GateHeld
	anchor := meta.Since
	if anchor.IsZero() {
		anchor = out.At
	}
	if in.Recovery.After(meta.Recovery) {
		bounded := BoundOutageRecovery(anchor, in.Recovery)
		meta.Recovery = bounded.UTC()
		if bounded.After(out.NotBefore) {
			out.NotBefore = bounded
		}
	}
	out.Outage = meta
	return out
}

// outageHoldMax bounds any outage hold so a malformed or repeatedly extended recovery timestamp can
// never suppress notifications indefinitely.
var outageHoldMax = 24 * time.Hour

func BoundOutageRecovery(anchor, recovery time.Time) time.Time {
	if maxAt := anchor.Add(outageHoldMax); recovery.After(maxAt) {
		return maxAt
	}
	return recovery
}

// MergeTwoSignals merges a newer signal g over an older signal cur with the same id().
func MergeTwoSignals(cur, g Signal) Signal {
	if g.Kind == SigAllStopped {
		if !MayReplaceStop(g.Key, cur.Key, cur.PendingPredecessors, slices.Contains(g.PendingPredecessors, cur.Key)) {
			return cur
		}
		return g.MergeWait(cur)
	}
	if g.Kind == SigReport {
		g = JoinReports(cur, g)
	}
	if g.Kind == SigInbox && cur.Key != g.Key {
		g = JoinInbox(cur, g)
	}
	if g.Kind == SigOutageRecovery {
		g = JoinOutageRecovery(cur, g)
	}
	if g.Recipient == "" && cur.Recipient != "" && cur.Key == g.Key &&
		(g.To == "" || g.To == cur.Recipient) &&
		(cur.To == "" || g.To == "" || cur.To == g.To) {
		g.Recipient = cur.Recipient
	}
	g = PreserveIdleHandoff(cur, g).Over(cur)
	g.P0 = g.P0 || cur.P0
	g.ParkWake = g.ParkWake || cur.ParkWake
	if g.DigestUrgency == "" {
		g.DigestUrgency = cur.DigestUrgency
	}
	if g.DriftCheck == "" && cur.DriftCheck != "" && g.Key == cur.Key {
		g.DriftCheck = cur.DriftCheck
		g.DriftCheckRound = cur.DriftCheckRound
		g.DriftCheckReopenedAt = cur.DriftCheckReopenedAt
	}
	return g
}

// MergeSignals is a with b's signals over its own (one per task and kind), in a's order then b's.
func MergeSignals(a, b []Signal) []Signal {
	return Merge(a, b, Signal.Identity, MergeTwoSignals)
}

func KeepNewer(pending map[string]Signal, g Signal) {
	if cur, ok := pending[g.ID()]; !ok || g.At.After(cur.At) {
		pending[g.ID()] = g.Over(cur)
	} else { // older/equal never wins
		pending[g.ID()] = cur.Over(g)
	}
}

// AckPending removes exactly these stretches while relays.mu is held and the queue is saved atomically.
func AckPending(pending map[string]Signal, list []Signal) {
	Ack(pending, list, Signal.Identity, func(row, ack Signal) bool {
		if !row.IsStop() {
			return row.SameJobWake(ack)
		}
		owner := row.StopOwnership()
		return row.SameStopOwner(ack) || ack.ReservedFrom != nil && owner == *ack.ReservedFrom
	}, removeStopAncestors)
}

// MergePendingDelta applies what this process changed of the pending signals (base to target) to what another writer saved
// (fresh); merged is the plain per-key result of the same three.
func MergePendingDelta(base, target, fresh, merged map[string]Signal) map[string]Signal {
	return MergePending(base, target, fresh, merged,
		func(g Signal) (string, []string, bool) { return g.Key, g.PendingPredecessors, g.Kind == SigAllStopped },
		removeStopAncestors, Signal.SameStopOwner, func(old, local, current Signal) Signal {
			local = local.TrimStopLineage(old.PendingPredecessors)
			if local.Key == current.Key {
				if local.To == old.To || current.To != old.To && current.To != "" {
					local.To, local.Recipient = current.To, current.Recipient
					local.RetryHold = current.RetryHold.Later(local.RetryHold)
				}
				local.Generation = laterReportTime(current.Generation, local.Generation)
			}
			return local.Over(current).MergeWait(current)
		})
}
