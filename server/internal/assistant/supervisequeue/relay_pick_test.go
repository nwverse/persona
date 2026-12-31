package supervisequeue_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

// relayCandidate is a queued message; stuck: it is the one that failed last.
type relayCandidate struct {
	hold                     time.Duration
	stuck, owner, urgentConv bool
	rank                     int
	queuedSince              time.Time
}

// relayLine is the queue a relay.Delivery picks from, by index. A message of an urgent rank has the one supervisequeue.RelayRankInWith gives
// it, with urgent relays on or off.
type relayLine struct {
	items  []relayCandidate
	urgent bool
}

func (l relayLine) To() string      { return "conv" }
func (l relayLine) ID(i int) string { return strconv.Itoa(i) }
func (l relayLine) Line(queue []int, _ time.Time) (line []relay.Candidate) {
	for _, i := range queue {
		line = append(line, l.candidate(i))
	}
	return line
}
func (l relayLine) candidate(i int) relay.Candidate {
	c := l.items[i]
	for priority, rank := range map[string]int{relaypriority.P0: supervisequeue.RankUrgentP0, relaypriority.Urgent: supervisequeue.RankUrgent} {
		if c.rank == rank {
			c.rank = supervisequeue.RelayRankInWith("conversation_send", "ask_answer", "notice", "", false, false, priority, l.urgent)
			break
		}
	}
	return relay.NewCandidate(strconv.Itoa(i), c.rank, c.queuedSince).Hold(c.hold).Owner(c.owner).Awaited(c.rank <= supervisequeue.RankDecision).Urgent(l.urgent && c.urgentConv)
}

func pickRelay(items []relayCandidate, now time.Time, maxWait time.Duration, urgentRelay bool) (int, time.Duration) {
	var tries relay.Attempts[int]
	queue := make([]int, len(items))
	for i, c := range items {
		if queue[i] = i; c.stuck {
			tries.HeadMissed("conv", strconv.Itoa(i), i, now, false, false)
		}
	}
	return relay.NewDelivery[int, any](nil, nil, &tries, nil, nil).Within(maxWait).Next(relayLine{items, urgentRelay}, queue, now)
}

func TestPriorityOvertakesRoutineWorkButNotDecision(t *testing.T) {
	now := time.Unix(500, 0)
	items := []relayCandidate{
		relayCandidate{0, false, false, false, supervisequeue.RankOther, now.Add(-time.Minute)},
		relayCandidate{0, false, false, true, supervisequeue.RankUrgentP0, now},
		relayCandidate{0, false, false, false, supervisequeue.RankDecision, now},
	}
	if idx, _ := pickRelay(items, now, 5*time.Minute, true); idx != 2 {
		t.Fatalf("picked index %d, want the pending decision", idx)
	}
	if idx, _ := pickRelay(items[:2], now, 5*time.Minute, true); idx != 1 {
		t.Fatalf("picked index %d, want the p0 ahead of routine work when enabled", idx)
	}
	if idx, _ := pickRelay(items[:2], now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("picked index %d, want routine FIFO when priority is disabled", idx)
	}
}

func TestPickRelayIndexUrgentAndDefaultOff(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
	now := t0.Add(10 * time.Minute) // older normal message is past maxWait (5m)

	items := []relayCandidate{
		relayCandidate{0, false, false, false, supervisequeue.RankOther, t0},                           // aged normal message
		relayCandidate{0, false, false, true, supervisequeue.RankUrgent, now.Add(-time.Minute)},        // urgent
		relayCandidate{0, false, false, true, supervisequeue.RankUrgentP0, now.Add(-10 * time.Second)}, // p0
		relayCandidate{0, false, false, true, supervisequeue.RankUrgentP0, now.Add(-5 * time.Second)},  // second p0 (FIFO behind idx 2)
	}

	// With urgentRelay enabled, p0 jumps ahead of fresh normal work and urgent, preserving FIFO among p0s.
	freshItems := append([]relayCandidate(nil), items...)
	freshItems[0].queuedSince = now.Add(-time.Minute)
	if idx, _ := pickRelay(freshItems, now, 5*time.Minute, true); idx != 2 {
		t.Fatalf("pickRelay(urgentRelay=true with fresh normal) = %d, want 2 (first p0)", idx)
	}
	// Once normal work reaches maxWait, it gets a turn even while urgent work keeps arriving.
	if idx, _ := pickRelay(items, now, 5*time.Minute, true); idx != 0 {
		t.Fatalf("pickRelay(urgentRelay=true with aged normal) = %d, want 0 (aged normal)", idx)
	}

	// With urgentRelay disabled, every candidate keeps normal rank and the aged normal message wins.
	if idx, _ := pickRelay(items, now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("pickRelay(urgentRelay=false with p0) = %d, want 0 (normal FIFO)", idx)
	}
	if idx, _ := pickRelay(items[:2], now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("pickRelay(urgentRelay=false with urgent) = %d, want 0 (normal FIFO)", idx)
	}
	// With urgentRelay disabled and no explicit priority, normal aged message wins FIFO.
	offItems := []relayCandidate{
		relayCandidate{0, false, false, false, supervisequeue.RankOther, t0},
		relayCandidate{0, false, false, false, supervisequeue.RankOther, now.Add(-time.Minute)},
	}
	if idx, _ := pickRelay(offItems, now, 5*time.Minute, false); idx != 0 {
		t.Fatalf("pickRelay(urgentRelay=false) = %d, want 0", idx)
	}

	// Owner answer still beats urgent conversation_send.
	ownerItems := []relayCandidate{
		relayCandidate{0, false, false, true, supervisequeue.RankUrgentP0, t0},
		relayCandidate{0, false, true, false, supervisequeue.RankAnswer, now},
	}
	if idx, _ := pickRelay(ownerItems, now, 5*time.Minute, true); idx != 1 {
		t.Fatalf("PickRelayIndex owner vs p0 = %d, want 1 (owner)", idx)
	}

	// When all candidates are held, PickRelayIndex returns -1 and the shortest hold.
	heldItems := []relayCandidate{
		relayCandidate{2 * time.Minute, false, false, false, supervisequeue.RankOther, t0},
		relayCandidate{30 * time.Second, false, false, true, supervisequeue.RankUrgent, now},
	}
	if idx, wait := pickRelay(heldItems, now, 5*time.Minute, true); idx != -1 || wait != 30*time.Second {
		t.Fatalf("PickRelayIndex all held = (%d, %v), want (-1, 30s)", idx, wait)
	}
}
