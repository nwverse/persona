package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
)

// The supervision digest policy's side of the root package (internal/assistant/task/supervision): the component and
// its Host, the names the rest of the root calls the policy by, the settings it resolves, a supervisequeue.Signal as the
// policy reads it (digestSignal), and the parts that stay with the supervise book and the signal's own vocabulary.

// taskSupervisionOf is the Service's digest policy (internal/assistant/task/supervision). It holds no state, so each
// use makes it on the Service, a Service a test builds as a literal too, and the move adds no field; it is no Service
// method, so the move adds none either.
func taskSupervisionOf(s *Service) *supervision.Component {
	return supervision.New(supervisionHost{s, s})
}

// supervisionDigestPolicy is the routine-wake policy in effect. Enabled is the explicit new master switch. LegacyBatch
// keeps the pre-#24025 manager-configured batch interval working when the master has never been written; an explicit
// false switches all optional per-recipient batching off while retaining the ordinary recipient cooldown.
type supervisionDigestPolicy struct {
	Enabled      bool // the unified policy, not merely the legacy batch interval
	Batch        time.Duration
	TodoInterval time.Duration
	DedupWindow  time.Duration
	Interval     time.Duration // how often to follow up (#52130): the least time between two rounds of one conversation
}

// The urgency verdicts the enabled digest records on a signal (supervisequeue.Signal.digestUrgency).
const (
	supervisionUrgencyRoutine   = supervision.UrgencyRoutine
	supervisionUrgencyImmediate = supervision.UrgencyImmediate
)

func validSupervisionDigestMinutes(v *int) bool { return supervision.ValidMinutes(v) }

// supervisionDigestPolicyOf is v's routine-wake policy.
func supervisionDigestPolicyOf(v Settings) supervisionDigestPolicy {
	var p supervisionDigestPolicy
	p.Enabled, p.Batch, p.TodoInterval, p.DedupWindow = supervision.PolicyOf(supervisionBatchMinutesOf(v),
		v.SupervisionDigestEnabled, v.SupervisionBatchMinutes, v.SupervisionTodoIntervalMinutes,
		v.SupervisionDedupWindowMinutes)
	if p.Interval = time.Duration(supervisionIntervalMinutesOf(v)) * time.Minute; p.Interval > 0 {
		p.Batch, p.TodoInterval = 0, 0 // one interval spaces the rounds; the deduplication window is about content
	}
	return p
}

func supervisionIntervalMinutesOf(v Settings) int {
	return settings.SupervisionIntervalMinutesOf(v.SupervisionIntervalMinutes)
}

// supervisionFrequencyOf is how often to follow up as the settings name it: custom also when digest settings that no
// choice has are in effect.
func supervisionFrequencyOf(v Settings) string {
	p := supervisionDigestPolicyOf(v)
	return settings.SupervisionFrequencyOf(supervisionIntervalMinutesOf(v), p.Enabled || p.Batch > 0)
}

func (s *Service) supervisionDigestPolicy(ctx context.Context) supervisionDigestPolicy {
	return supervisionDigestPolicyOf(s.settings(ctx))
}

func supervisionDigestSwitchOn(v Settings) bool {
	return supervision.SwitchOn(v.SupervisionDigestEnabled)
}

func supervisionBatchViewMinutes(v Settings, policy supervisionDigestPolicy) int {
	return supervision.BatchViewMinutes(policy.Enabled, policy.Batch, supervisionBatchMinutesOf(v))
}

func supervisionTodoIntervalMinutesOf(v Settings) int {
	return supervision.TodoIntervalMinutes(v.SupervisionTodoIntervalMinutes)
}

func supervisionDedupWindowMinutesOf(v Settings) int {
	return supervision.DedupWindowMinutes(v.SupervisionDedupWindowMinutes)
}

// refreshPendingDigestPriority rechecks structured priority before the scheduler filters on a previous batch deadline.
// A to-do promoted to P0 while its notice was already held must become immediate without waiting for that deadline.
// So must one that is due by soon (zero: no matter when). Todo reads happen outside b.mu to preserve the existing lock order (todo locks before supervise.mu).
func (s *Service) refreshPendingDigestPriority(soon time.Time) {
	b := &s.supervise
	b.mu.Lock()
	list := make([]supervisequeue.Signal, 0, len(b.pending))
	for _, g := range b.pending {
		list = append(list, g)
	}
	b.mu.Unlock()
	taskSupervisionOf(s).MarkPriority(digestNotices(list), soon)
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, g := range list {
		if g.DigestUrgency != supervisionUrgencyImmediate {
			continue
		}
		if cur, ok := b.pending[g.ID()]; ok && cur.DigestUrgency != supervisionUrgencyImmediate {
			cur.DigestUrgency = supervisionUrgencyImmediate
			b.pending[g.ID()] = cur
		}
	}
}

// digestWaitForPolicy is how long until the pending signals are due under the enabled digest
// (supervision.WaitForPolicy).
func digestWaitForPolicy(now time.Time, pending []supervisequeue.Signal, p superviseTimings) (time.Duration, bool) {
	return supervision.WaitForPolicy(now, digestNotices(pending), p.gather)
}

// supervisionDigestMustWake reports whether list must wake its recipient now (supervision's MustWake), and list with the
// urgency verdicts the policy recorded; list itself is left as it is.
func (s *Service) supervisionDigestMustWake(ctx context.Context, list []supervisequeue.Signal) (bool, []supervisequeue.Signal) {
	next := make([]supervisequeue.Signal, len(list))
	copy(next, list)
	return taskSupervisionOf(s).MustWake(ctx, digestNotices(next)), next
}

// supervisionDigestKnownRoutine is the deterministic routine allowlist. Only notices outside it need the small model;
// in particular a common no-progress sweep must not become immediate merely because no model is configured.
func supervisionDigestKnownRoutine(g supervisequeue.Signal) bool {
	switch g.Kind {
	case supervisequeue.SigNoProgress, supervisequeue.SigLoopNoop, supervisequeue.SigParkedSummary:
		return true
	case supervisequeue.SigStalled:
		return !g.ReportedBlock()
	case supervisequeue.SigUnjudged:
		return g.JudgeDown
	case supervisequeue.SigCheck:
		return g.Report == checkNoProgressReport
	}
	return false
}

// digestSignal is a supervisequeue.Signal as the digest policy reads it (supervision.Notice); SetUrgency writes the signal.
type digestSignal struct{ g *supervisequeue.Signal }

// digestNotices is list as the digest policy reads it, each entry the signal in list.
func digestNotices(list []supervisequeue.Signal) []supervision.Notice {
	out := make([]supervision.Notice, len(list))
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
func (n digestSignal) Immediate() bool           { return relay.SignalClass(*n.g).AtOnce() }
func (n digestSignal) AtOnce() bool              { return relay.DigestAtOnce(*n.g) }
func (n digestSignal) KnownRoutine() bool        { return supervisionDigestKnownRoutine(*n.g) }
func (n digestSignal) Urgency() string           { return n.g.DigestUrgency }
func (n digestSignal) SetUrgency(urgency string) { n.g.DigestUrgency = urgency }
func (n digestSignal) GatherAt(gather time.Duration) time.Time {
	return (*n.g).GatherAt(gather)
}
func (n digestSignal) NotBefore() time.Time  { return n.g.RetryHold.Due(n.g.NotBefore) }
func (n digestSignal) BatchUntil() time.Time { return n.g.BatchUntil }

// supervisionHost is the digest policy's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type supervisionHost struct {
	platform.Base
	s *Service
}

var _ supervision.Host = supervisionHost{}

func (h supervisionHost) TodoNow(id string) (title, priority string, ok bool) {
	t, ok := h.s.todoNow(id)
	if !ok {
		return "", "", false
	}
	return t.Title, t.Priority, true
}

func (h supervisionHost) TodoDueBy(id string, by time.Time) bool {
	t, ok := h.s.todoNow(id)
	if !ok {
		return false
	}
	due, has := t.DueBy(h.s.location(context.Background()))
	return has && !due.After(by)
}

func (h supervisionHost) UrgencyModel() supervision.Model {
	model := h.s.digestUrgencyModel
	if model == nil {
		model = h.s.models().PurposeModelFor("inbox.triage", "supervision_triage")
	}
	return model
}
