package hostpressure

import (
	"errors"
	"testing"
	"time"
)

func fakeFiles(files map[string]string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if s, ok := files[name]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("absent")
	}
}

// The sampler reads PSI, load and memory, turns the pool's cumulative counters into deltas and clamps bad values.
func TestSamplerReadsSourcesAndDeltas(t *testing.T) {
	fg := Foreground{Active: 1, DBWaiting: 0, DBUtilization: 140, DBSaturatedTotal: 10, DBLockNotAvailableTotal: 4}
	known := true
	s := NewSampler(Sources{
		Foreground: func() (Foreground, bool) { return fg, known },
		ReadFile: fakeFiles(map[string]string{
			"/proc/pressure/io":  "some avg10=12.50 avg60=1.00 avg300=0.00 total=1\nfull avg10=3.25 avg60=0.00 avg300=0.00 total=1\n",
			"/proc/pressure/cpu": "some avg10=bad avg60=0 avg300=0 total=1\n",
			"/proc/loadavg":      "6.00 1.00 0.50 1/100 42\n",
		}),
		CPUs:   4,
		Memory: func() (uint64, uint64) { return 600, 1000 },
	})
	r := s.Sample(at(0)).Readings
	if r.IOSomeAvg10 != 12.5 || r.IOFullAvg10 != 3.25 || r.CPUSomeAvg10 != 0 || r.LoadPerCPU != 1.5 || r.MemorySoftLimitRatio != 0.6 {
		t.Fatalf("readings %+v", r)
	}
	if !r.ForegroundKnown || r.ForegroundActive != 1 || r.DBForegroundUtilization != 100 || r.DBSaturatedDelta != 0 || r.DBLockContentionDelta != 0 {
		t.Fatalf("first sample has no deltas: %+v", r)
	}
	fg.DBSaturatedTotal, fg.DBLockNotAvailableTotal = 13, 3
	r = s.Sample(at(time.Second)).Readings
	if r.DBSaturatedDelta != 3 || r.DBLockContentionDelta != 0 {
		t.Fatalf("deltas %+v", r)
	}
	known = false
	if r = s.Sample(at(2 * time.Second)).Readings; r.ForegroundKnown || r.ForegroundActive != 0 {
		t.Fatalf("unknown foreground %+v", r)
	}
}

// Nothing to read is L0, and so is a process without a sampler.
func TestSamplerWithoutSourcesIsL0(t *testing.T) {
	s := NewSampler(Sources{})
	if c := s.Current(at(0)); c.Tier != TierL0 || len(c.Reasons) != 1 || c.Reasons[0] != ReasonSamplerUnavailable {
		t.Fatalf("before the first sample: %+v", c)
	}
	if c := s.Sample(at(0)); c.Tier != TierL0 || len(c.Reasons) != 0 {
		t.Fatalf("%+v", c)
	}
	if c := s.Current(at(time.Hour)); c.SampledAtUnix != at(0).Unix() {
		t.Fatalf("Current is the last sample: %+v", c)
	}
}

func TestInstallAndForegroundUndoOnlyTheirOwn(t *testing.T) {
	a, b := NewSampler(Sources{}), NewSampler(Sources{})
	b.Sample(at(0))
	undoA := Install(a)
	undoB := Install(b)
	undoA() // a is no longer installed: b stays
	if c := Current(at(time.Minute)); c.SampledAtUnix != at(0).Unix() {
		t.Fatalf("b must stay installed: %+v", c)
	}
	undoB()
	if c := Current(at(0)); c.Reasons[0] != ReasonSamplerUnavailable {
		t.Fatalf("nothing installed: %+v", c)
	}

	undo1 := ProvideForeground(func() Foreground { return Foreground{Active: 1} })
	undo2 := ProvideForeground(func() Foreground { return Foreground{Active: 2} })
	undo1()
	if fg, ok := readForeground(); !ok || fg.Active != 2 {
		t.Fatalf("second provider must stay: %+v %v", fg, ok)
	}
	undo2()
	if _, ok := readForeground(); ok {
		t.Fatal("no provider left")
	}
}

func TestParsersRejectMalformedValues(t *testing.T) {
	if some, full := parsePSI([]byte("some avg10=-1\nfull avg10=NaN\n")); some != 0 || full != 0 {
		t.Fatalf("%v %v", some, full)
	}
	if _, ok := parseLoad1([]byte("")); ok {
		t.Fatal("empty load")
	}
	if _, ok := parseLoad1([]byte("Inf 1 1")); ok {
		t.Fatal("infinite load")
	}
}
