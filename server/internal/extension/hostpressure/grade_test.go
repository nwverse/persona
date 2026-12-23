package hostpressure

import (
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

// The raw grade uses the entry thresholds from L0 and the lower hold thresholds once the tier is that high.
func TestGradeEntryAndHoldBands(t *testing.T) {
	cases := []struct {
		name    string
		r       Readings
		current int
		want    int
		reason  string
	}{
		{"quiet", Readings{}, 0, 0, ""},
		{"io some enters L1", Readings{IOSomeAvg10: 15}, 0, 1, ReasonIOPSI},
		{"io some under L1 entry stays L0", Readings{IOSomeAvg10: 12}, 0, 0, ""},
		{"io some holds L1", Readings{IOSomeAvg10: 12}, 1, 1, ReasonIOPSI},
		{"io full enters L2", Readings{IOFullAvg10: 15}, 0, 2, ReasonIOPSI},
		{"io full holds L2", Readings{IOFullAvg10: 11}, 2, 2, ReasonIOPSI},
		{"io full under L2 hold falls to L1", Readings{IOFullAvg10: 9}, 2, 1, ReasonIOPSI},
		{"cpu psi L2", Readings{CPUSomeAvg10: 55}, 0, 2, ReasonCPUPSI},
		{"load L1", Readings{LoadPerCPU: 0.9}, 0, 1, ReasonLoad},
		{"load L2", Readings{LoadPerCPU: 1.6}, 0, 2, ReasonLoad},
		{"db util L2", Readings{DBForegroundUtilization: 90}, 0, 2, ReasonDBForegroundUtil},
		{"db util held L2", Readings{DBForegroundUtilization: 80}, 2, 2, ReasonDBForegroundUtil},
		{"db waiter L2", Readings{DBForegroundWaiting: 1}, 0, 2, ReasonDBForegroundWait},
		{"saturated with busy pool", Readings{DBSaturatedDelta: 1, DBForegroundUtilization: 76}, 0, 2, ReasonDBPoolSaturated},
		{"saturated alone is nothing", Readings{DBSaturatedDelta: 3}, 0, 0, ""},
		{"lock contention needs a busy pool", Readings{DBLockContentionDelta: 2, DBForegroundUtilization: 30}, 0, 0, ""},
		{"foreground activity caps at L1", Readings{ForegroundActive: 50}, 2, 1, ReasonForegroundActive},
		{"memory L1", Readings{MemorySoftLimitRatio: 0.8}, 0, 1, ReasonMemorySoftLimit},
		{"memory L2", Readings{MemorySoftLimitRatio: 0.95}, 0, 2, ReasonMemorySoftLimit},
		{"memory held L2", Readings{MemorySoftLimitRatio: 0.86}, 2, 2, ReasonMemorySoftLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, reasons := grade(c.r, c.current)
			if got != c.want {
				t.Fatalf("level = %d, want %d (reasons %v)", got, c.want, reasons)
			}
			if c.reason == "" && len(reasons) != 0 || c.reason != "" && !slices.Contains(reasons, c.reason) {
				t.Fatalf("reasons = %v, want %q", reasons, c.reason)
			}
		})
	}
}

// Reasons list every elevated signal, the highest tier's first; only a foreground pool waiter is immediate.
func TestGradeReasonsOrderAndImmediacy(t *testing.T) {
	level, immediate, reasons := grade(Readings{ForegroundActive: 1, IOFullAvg10: 20, LoadPerCPU: 0.9}, 0)
	if level != 2 || immediate {
		t.Fatalf("level %d immediate %v", level, immediate)
	}
	if want := []string{ReasonIOPSI, ReasonForegroundActive, ReasonLoad}; !slices.Equal(reasons, want) {
		t.Fatalf("reasons = %v, want %v", reasons, want)
	}
	if _, immediate, _ := grade(Readings{DBForegroundWaiting: 2}, 0); !immediate {
		t.Fatal("a foreground pool waiter must skip the debounce")
	}
}

// L0 -> L1 -> L2 needs consecutive samples, a waiter jumps straight to L2, and the tier falls only after its
// dwell time and consecutive cool samples.
func TestControllerDebounceHoldAndRecovery(t *testing.T) {
	c := newController(defaultPolicy())
	if s := c.observe(at(0), Readings{IOSomeAvg10: 20}); s.Tier != TierL0 {
		t.Fatalf("one elevated sample must not escalate: %s", s.Tier)
	}
	if s := c.observe(at(100*time.Millisecond), Readings{IOSomeAvg10: 20}); s.Tier != TierL0 {
		t.Fatalf("samples closer than the gap count once: %s", s.Tier)
	}
	s := c.observe(at(time.Second), Readings{IOSomeAvg10: 20})
	if s.Tier != TierL1 || !slices.Equal(s.Reasons, []string{ReasonIOPSI}) || s.RetryAfterMS < 2000 {
		t.Fatalf("second spaced sample: %+v", s)
	}
	// A blip down and back resets the escalation streak.
	c.observe(at(2*time.Second), Readings{IOFullAvg10: 20})
	c.observe(at(3*time.Second), Readings{IOSomeAvg10: 20})
	if s := c.observe(at(4*time.Second), Readings{IOFullAvg10: 20}); s.Tier != TierL1 {
		t.Fatalf("interrupted streak must not escalate: %s", s.Tier)
	}
	if s := c.observe(at(5*time.Second), Readings{IOFullAvg10: 20}); s.Tier != TierL2 {
		t.Fatalf("two spaced L2 samples: %s", s.Tier)
	}
	// Inside L2's dwell a quiet sample keeps L2.
	if s := c.observe(at(6*time.Second), Readings{}); s.Tier != TierL2 || s.RetryAfterMS < 5000 {
		t.Fatalf("within dwell: %+v", s)
	}
	// After the dwell, three spaced quiet samples bring it down; two do not.
	c.observe(at(21*time.Second), Readings{})
	if s := c.observe(at(22*time.Second), Readings{}); s.Tier != TierL2 {
		t.Fatalf("two quiet samples: %s", s.Tier)
	}
	s = c.observe(at(23*time.Second), Readings{})
	if s.Tier != TierL0 || len(s.Reasons) != 0 || s.Reasons == nil || s.RetryAfterMS != 0 {
		t.Fatalf("recovered: %+v", s)
	}
	// A foreground pool waiter skips the debounce.
	if s := c.observe(at(24*time.Second), Readings{DBForegroundWaiting: 1}); s.Tier != TierL2 || s.Reasons[0] != ReasonDBForegroundWait {
		t.Fatalf("waiter: %+v", s)
	}
}

// A value hovering between the hold and entry thresholds keeps the tier it reached instead of flapping.
func TestControllerHysteresisNoFlap(t *testing.T) {
	c := newController(defaultPolicy())
	c.observe(at(0), Readings{LoadPerCPU: 1.6})
	c.observe(at(time.Second), Readings{LoadPerCPU: 1.6})
	for i := 2; i < 60; i++ {
		v := 1.3
		if i%2 == 0 {
			v = 1.45
		}
		if s := c.observe(at(time.Duration(i)*time.Second), Readings{LoadPerCPU: v}); s.Tier != TierL2 {
			t.Fatalf("sample %d (%.2f): %s", i, v, s.Tier)
		}
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	p := defaultPolicy()
	p.holdL2 = time.Hour
	c := newController(p)
	s := c.observe(at(0), Readings{DBForegroundWaiting: 1})
	if s.Tier != TierL2 || s.RetryAfterMS != p.retryMost.Milliseconds() {
		t.Fatalf("%+v", s)
	}
}
