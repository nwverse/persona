package supervisequeue

import "time"

// DigestPolicy is the routine-wake policy in effect. Enabled is the explicit master switch of the digest. Batch also keeps
// the pre-#24025 manager-configured batch interval working when that switch has never been written; an explicit false
// switches all optional per-recipient batching off while retaining the ordinary recipient cooldown.
type DigestPolicy struct {
	enabled                          bool
	batch, todoInterval, dedupWindow time.Duration
	interval                         time.Duration
	directions                       map[string]time.Duration
}

// NewDigestPolicy is the policy of the digest settings. enabled is the unified policy, not merely the legacy batch interval.
func NewDigestPolicy(enabled bool, batch, todoInterval, dedupWindow time.Duration) DigestPolicy {
	return DigestPolicy{enabled: enabled, batch: batch, todoInterval: todoInterval, dedupWindow: dedupWindow}
}

// Every is p with interval as how often to follow up (#52130): the least time between two rounds of one conversation.
// Above zero it is what spaces the rounds; the deduplication window is about content and stays.
func (p DigestPolicy) Every(interval time.Duration) DigestPolicy {
	if p.interval = interval; interval > 0 {
		p.batch, p.todoInterval = 0, 0
	}
	return p
}

// WithDirections is p with the interval of each direction that has its own (#52142), by its conversation.
func (p DigestPolicy) WithDirections(own map[string]time.Duration) DigestPolicy {
	p.directions = own
	return p
}

func (p DigestPolicy) Enabled() bool               { return p.enabled }
func (p DigestPolicy) Batch() time.Duration        { return p.batch }
func (p DigestPolicy) TodoInterval() time.Duration { return p.todoInterval }
func (p DigestPolicy) DedupWindow() time.Duration  { return p.dedupWindow }
func (p DigestPolicy) Interval() time.Duration     { return p.interval }

// For is the policy that holds for conversation to. Its own interval is all there is to its timing.
func (p DigestPolicy) For(to string) DigestPolicy {
	if own, ok := p.directions[to]; ok {
		return DigestPolicy{interval: own, dedupWindow: p.dedupWindow}
	}
	p.directions = nil
	return p
}

// Paced reports whether an interval holds for any conversation.
func (p DigestPolicy) Paced() bool {
	for _, own := range p.directions {
		if own > 0 {
			return true
		}
	}
	return p.interval > 0
}

// Holds reports whether the policy may hold a recipient's signals.
func (p DigestPolicy) Holds() bool { return p.enabled || p.batch > 0 || p.Paced() }

// Split parts list into what an interval holds for and the rest. A signal without a recipient yet goes by the assistant's.
func (p DigestPolicy) Split(list []Signal) (rounds, rest []Signal) {
	for _, g := range list {
		if p.For(g.BatchTo).interval > 0 {
			rounds = append(rounds, g)
		} else {
			rest = append(rest, g)
		}
	}
	return rounds, rest
}
