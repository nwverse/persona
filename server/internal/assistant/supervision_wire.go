package assistant

import (
	"context"
	"time"
)

// The supervision digest policy's side of the root package: the names the rest of the root calls it by, the settings
// it resolves, the to-do and the model it reads, a superviseSignal as the policy reads it (digestSignal), and the parts
// that stay with the supervise book and the signal's own vocabulary.

// supervisionDigestPolicy is the routine-wake policy in effect. Enabled is the explicit new master switch. LegacyBatch
// keeps the pre-#24025 manager-configured batch interval working when the master has never been written; an explicit
// false switches all optional per-recipient batching off while retaining the ordinary recipient cooldown.
type supervisionDigestPolicy struct {
	Enabled      bool // the unified policy, not merely the legacy batch interval
	Batch        time.Duration
	TodoInterval time.Duration
	DedupWindow  time.Duration
}

// The urgency verdicts the enabled digest records on a signal (superviseSignal.digestUrgency).
const (
	supervisionUrgencyRoutine   = digestUrgencyRoutine
	supervisionUrgencyImmediate = digestUrgencyImmediate
)

func validSupervisionDigestMinutes(v *int) bool { return validDigestMinutes(v) }

// supervisionDigestPolicyOf is v's routine-wake policy.
func supervisionDigestPolicyOf(v Settings) supervisionDigestPolicy {
	var p supervisionDigestPolicy
	p.Enabled, p.Batch, p.TodoInterval, p.DedupWindow = digestPolicyOf(supervisionBatchMinutesOf(v),
		v.SupervisionDigestEnabled, v.SupervisionBatchMinutes, v.SupervisionTodoIntervalMinutes,
		v.SupervisionDedupWindowMinutes)
	return p
}

func (s *Service) supervisionDigestPolicy(ctx context.Context) supervisionDigestPolicy {
	return supervisionDigestPolicyOf(s.settings(ctx))
}

func supervisionDigestSwitchOn(v Settings) bool { return digestSwitchOn(v.SupervisionDigestEnabled) }

func supervisionBatchViewMinutes(v Settings, policy supervisionDigestPolicy) int {
	return digestBatchViewMinutes(policy.Enabled, policy.Batch, supervisionBatchMinutesOf(v))
}

func supervisionTodoIntervalMinutesOf(v Settings) int {
	return digestTodoIntervalMinutes(v.SupervisionTodoIntervalMinutes)
}

func supervisionDedupWindowMinutesOf(v Settings) int {
	return digestDedupWindowMinutes(v.SupervisionDedupWindowMinutes)
}

// refreshPendingDigestPriority rechecks structured priority before the scheduler filters on a previous batch deadline.
// A to-do promoted to P0 while its notice was already held must become immediate without waiting for that deadline.
// Todo reads happen outside b.mu to preserve the existing lock order (todo locks before supervise.mu).
func (s *Service) refreshPendingDigestPriority() {
	b := &s.supervise
	b.mu.Lock()
	list := make([]superviseSignal, 0, len(b.pending))
	for _, g := range b.pending {
		list = append(list, g)
	}
	b.mu.Unlock()
	s.markDigestNotices(digestNotices(list))
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.digestUrgency != supervisionUrgencyImmediate {
			continue
		}
		if cur, ok := b.pending[g.id()]; ok && cur.digestUrgency != supervisionUrgencyImmediate {
			cur.digestUrgency = supervisionUrgencyImmediate
			b.pending[g.id()] = cur
		}
	}
}

// digestWaitForPolicy is how long until the pending signals are due under the enabled digest (waitForDigestPolicy).
func digestWaitForPolicy(now time.Time, pending []superviseSignal, p superviseTimings) (time.Duration, bool) {
	return waitForDigestPolicy(now, digestNotices(pending), p.gather)
}

// supervisionDigestMustWake reports whether list must wake its recipient now (digestMustWake), and list with the
// urgency verdicts the policy recorded; list itself is left as it is.
func (s *Service) supervisionDigestMustWake(ctx context.Context, list []superviseSignal) (bool, []superviseSignal) {
	next := make([]superviseSignal, len(list))
	copy(next, list)
	return s.digestMustWake(ctx, digestNotices(next)), next
}

// supervisionDigestKnownRoutine is the deterministic routine allowlist. Only notices outside it need the small model;
// in particular a common no-progress sweep must not become immediate merely because no model is configured.
func supervisionDigestKnownRoutine(g superviseSignal) bool {
	switch g.Kind {
	case sigNoProgress, sigLoopNoop, sigParkedSummary:
		return true
	case sigStalled:
		return !g.reportedBlock()
	case sigUnjudged:
		return g.JudgeDown
	case sigCheck:
		return g.Report == checkNoProgressReport
	}
	return false
}

// digestSignal is a superviseSignal as the digest policy reads it (digestNotice); SetUrgency writes the signal.
type digestSignal struct{ g *superviseSignal }

// digestNotices is list as the digest policy reads it, each entry the signal in list.
func digestNotices(list []superviseSignal) []digestNotice {
	out := make([]digestNotice, len(list))
	for i := range list {
		out[i] = digestSignal{&list[i]}
	}
	return out
}

func (n digestSignal) Todo() string              { return n.g.Todo }
func (n digestSignal) Kind() string              { return n.g.Kind }
func (n digestSignal) Report() string            { return n.g.Report }
func (n digestSignal) Detail() string            { return n.g.Detail }
func (n digestSignal) Ask() string               { return n.g.Ask }
func (n digestSignal) Minutes() int              { return n.g.Minutes }
func (n digestSignal) Immediate() bool           { return n.g.immediate() }
func (n digestSignal) AtOnce() bool              { return n.g.digestAtOnce() }
func (n digestSignal) KnownRoutine() bool        { return supervisionDigestKnownRoutine(*n.g) }
func (n digestSignal) Urgency() string           { return n.g.digestUrgency }
func (n digestSignal) SetUrgency(urgency string) { n.g.digestUrgency = urgency }
func (n digestSignal) GatherAt(gather time.Duration) time.Time {
	return superviseGatherAt(*n.g, gather)
}
func (n digestSignal) NotBefore() time.Time  { return n.g.NotBefore }
func (n digestSignal) BatchUntil() time.Time { return n.g.batchUntil }

// digestTodoNow is to-do id's title and saved priority as the to-do book has them now (todoNow); ok is false when there
// is no such to-do.
func (s *Service) digestTodoNow(id string) (title, priority string, ok bool) {
	t, ok := s.todoNow(id)
	if !ok {
		return "", "", false
	}
	return t.Title, t.Priority, true
}

// digestModel is the small model that judges a notice's urgency: the Service's own when a test set one, else the
// inbox triage purpose's.
func (s *Service) digestModel() jsonModel {
	model := s.digestUrgencyModel
	if model == nil {
		model = s.models().PurposeModelFor("inbox.triage", "supervision_triage")
	}
	return model
}
