package hostpressure

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Foreground is what the process's foreground provider reads: active interactive requests and the foreground
// database pool. The totals are cumulative counters; the sampler turns them into per-sample deltas.
type Foreground struct {
	Active                int64
	DBWaiting             int64
	DBUtilization         int // 0-100
	DBSaturatedTotal      int64
	DBLockNotAvailableTotal int64
}

// provider is one registered foreground source; its address identifies the registration.
type provider struct{ read func() Foreground }

var foreground atomic.Pointer[provider]

// ProvideForeground makes read the process's foreground source and returns the undo, which clears it only while it
// is still the one registered (a later registration wins and is not undone by an earlier one's undo).
func ProvideForeground(read func() Foreground) (undo func()) {
	p := &provider{read: read}
	foreground.Store(p)
	return func() { foreground.CompareAndSwap(p, nil) }
}

func readForeground() (Foreground, bool) {
	if p := foreground.Load(); p != nil && p.read != nil {
		return p.read(), true
	}
	return Foreground{}, false
}

// Sources are where a Sampler reads. The zero value reads nothing; LocalSources reads this process and machine.
type Sources struct {
	Foreground func() (Foreground, bool)
	ReadFile   func(string) ([]byte, error) // /proc/pressure/{io,cpu} and /proc/loadavg
	CPUs       int
	// Memory is the live heap and the soft memory limit in bytes (limit 0: none).
	Memory func() (live, limit uint64)
}

// LocalSources reads the registered foreground provider, Linux procfs (missing files read as zero elsewhere) and
// the Go runtime's live heap against the soft memory limit memguard sets.
func LocalSources() Sources {
	return Sources{Foreground: readForeground, ReadFile: os.ReadFile, CPUs: max(runtime.NumCPU(), 1), Memory: runtimeMemory}
}

const liveHeapMetric = "/gc/heap/live:bytes"

func runtimeMemory() (live, limit uint64) {
	sample := []metrics.Sample{{Name: liveHeapMetric}}
	metrics.Read(sample)
	if sample[0].Value.Kind() == metrics.KindUint64 {
		live = sample[0].Value.Uint64()
	}
	if l := debug.SetMemoryLimit(-1); l > 0 && l != math.MaxInt64 {
		limit = uint64(l)
	}
	return live, limit
}

// Sampler grades samples through one controller and keeps the latest snapshot. Safe for concurrent use.
type Sampler struct {
	src Sources

	mu        sync.Mutex
	ctrl      *controller
	last      Snapshot
	sampled   bool
	prevSat   int64
	prevLock  int64
	prevKnown bool
}

// NewSampler makes a sampler at L0 that reads src.
func NewSampler(src Sources) *Sampler {
	return &Sampler{src: src, ctrl: newController(defaultPolicy())}
}

// Sample reads every source once at now and returns the debounced snapshot.
func (s *Sampler) Sample(now time.Time) Snapshot {
	r := s.read()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.fgKnown {
		if s.prevKnown {
			r.readings.DBSaturatedDelta = max(r.satTotal-s.prevSat, 0)
			r.readings.DBLockContentionDelta = max(r.lockTotal-s.prevLock, 0)
		}
		s.prevSat, s.prevLock, s.prevKnown = r.satTotal, r.lockTotal, true
	} else {
		s.prevKnown = false
	}
	s.last, s.sampled = s.ctrl.observe(now, r.readings), true
	return s.last
}

// Current is the latest snapshot, or Unavailable at now before the first sample.
func (s *Sampler) Current(now time.Time) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sampled {
		return Unavailable(now)
	}
	return s.last
}

type reading struct {
	readings            Readings
	fgKnown             bool
	satTotal, lockTotal int64
}

func (s *Sampler) read() reading {
	var out reading
	if s.src.Foreground != nil {
		if fg, ok := s.src.Foreground(); ok {
			out.fgKnown = true
			out.readings.ForegroundKnown = true
			out.readings.ForegroundActive = max(fg.Active, 0)
			out.readings.DBForegroundWaiting = max(fg.DBWaiting, 0)
			out.readings.DBForegroundUtilization = min(max(fg.DBUtilization, 0), 100)
			out.satTotal, out.lockTotal = fg.DBSaturatedTotal, fg.DBLockNotAvailableTotal
		}
	}
	if s.src.ReadFile != nil {
		if raw, err := s.src.ReadFile("/proc/pressure/io"); err == nil {
			out.readings.IOSomeAvg10, out.readings.IOFullAvg10 = parsePSI(raw)
		}
		if raw, err := s.src.ReadFile("/proc/pressure/cpu"); err == nil {
			out.readings.CPUSomeAvg10, _ = parsePSI(raw)
		}
		if raw, err := s.src.ReadFile("/proc/loadavg"); err == nil && s.src.CPUs > 0 {
			if load, ok := parseLoad1(raw); ok {
				out.readings.LoadPerCPU = round3(load / float64(s.src.CPUs))
			}
		}
	}
	if s.src.Memory != nil {
		if live, limit := s.src.Memory(); limit > 0 {
			out.readings.MemorySoftLimitRatio = round3(float64(live) / float64(limit))
		}
	}
	return out
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// parsePSI reads the avg10 percentages of a /proc/pressure/* file. Malformed or negative values read as zero.
func parsePSI(raw []byte) (some, full float64) {
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "some" && fields[0] != "full" {
			continue
		}
		for _, f := range fields[1:] {
			v, ok := strings.CutPrefix(f, "avg10=")
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
				break
			}
			if fields[0] == "some" {
				some = n
			} else {
				full = n
			}
			break
		}
	}
	return some, full
}

// parseLoad1 reads the 1-minute load average of /proc/loadavg.
func parseLoad1(raw []byte) (float64, bool) {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// installed is the process's running sampler, read by the extension host's host.pressure.
var installed atomic.Pointer[Sampler]

// Install makes s the process's sampler and returns the undo (which clears it only while s is still installed).
func Install(s *Sampler) (undo func()) {
	installed.Store(s)
	return func() { installed.CompareAndSwap(s, nil) }
}

// Current is the installed sampler's latest snapshot, or Unavailable when none runs in this process.
func Current(now time.Time) Snapshot {
	if s := installed.Load(); s != nil {
		return s.Current(now)
	}
	return Unavailable(now)
}
