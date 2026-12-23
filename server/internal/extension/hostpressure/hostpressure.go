// Package hostpressure grades how busy this machine's foreground is into one debounced tier, for background work
// that wants to step aside (docs/extensions/extensions.md, "Host pressure: host.pressure"). L0 is normal, L1 asks
// background work to slow down, L2 asks it to yield. The readings are the ones the Manager already uses to pace its
// own background work (#39089, #39183): active foreground knowledge requests, foreground database pool waiters and
// utilization, the pool's saturation and lock-contention counters, Linux PSI and the load average, plus the Go live
// heap as a fraction of the soft memory limit memguard sets.
//
// One Sampler per process reads them about once a second. Its result reaches two kinds of reader: the extensions,
// through the read-only host.pressure call the extension host answers by itself for every extension (no manifest
// scope), and processes on the same machine without credentials, through a small snapshot file in the runtime
// directory that is replaced atomically (snapshot.go). Nothing here holds user data: the readings are counts,
// percentages and ratios.
//
//persona:layer library
package hostpressure

import "time"

// Method is the extension protocol method that returns the current Snapshot.
const Method = "host.pressure"

// Tier is a pressure grade. The strings are the protocol's and the snapshot file's.
type Tier string

const (
	TierL0 Tier = "L0" // normal: background work runs at its own pace
	TierL1 Tier = "L1" // elevated: stretch the gaps between background steps
	TierL2 Tier = "L2" // high: yield, and look again after retry_after_ms
)

// level orders the tiers for the controller; an unknown string is L0.
func (t Tier) level() int {
	switch t {
	case TierL1:
		return 1
	case TierL2:
		return 2
	default:
		return 0
	}
}

func tierAt(level int) Tier {
	switch level {
	case 1:
		return TierL1
	case 2:
		return TierL2
	default:
		return TierL0
	}
}

// Reasons are the stable strings a Snapshot's reasons hold. A reader may show or count them; it must ignore one it
// does not know (a newer Manager may add reasons).
const (
	ReasonDBForegroundWait  = "db_fg_wait"          // a request is waiting for a foreground database connection
	ReasonDBForegroundUtil  = "db_fg_util"          // the foreground database pool is mostly in use
	ReasonDBPoolSaturated   = "db_pool_saturated"   // an acquire waited its whole budget since the previous sample
	ReasonDBLockContention  = "db_lock_contention"  // lock_timeout / NOWAIT refusals since the previous sample
	ReasonForegroundActive  = "fg_active"           // interactive knowledge requests are in flight
	ReasonIOPSI             = "io_psi"              // Linux IO pressure stall
	ReasonCPUPSI            = "cpu_psi"             // Linux CPU pressure stall
	ReasonLoad              = "load"                // load average per CPU
	ReasonMemorySoftLimit   = "memory_soft_limit"   // the live heap is close to the soft memory limit
	ReasonSamplerUnavailable = "sampler_unavailable" // no sampler runs in the process that answered (L0)
)

// Readings are the raw values one sample saw. Zero means the platform or process does not expose that signal (no
// PSI outside Linux, no database pool in a process without one, no soft memory limit set).
type Readings struct {
	ForegroundActive        int64   `json:"foreground_active"`              // interactive knowledge requests in flight
	DBForegroundWaiting     int64   `json:"db_foreground_waiting"`          // acquires waiting on the foreground pool now
	DBForegroundUtilization int     `json:"db_foreground_utilization_pct"`  // 0-100, acquired of the pool's maximum
	DBSaturatedDelta        int64   `json:"db_saturated_delta"`             // saturated acquires since the previous sample
	DBLockContentionDelta   int64   `json:"db_lock_contention_delta"`       // 55P03 refusals since the previous sample
	IOSomeAvg10             float64 `json:"io_some_avg10"`                  // /proc/pressure/io some avg10, percent
	IOFullAvg10             float64 `json:"io_full_avg10"`                  // /proc/pressure/io full avg10, percent
	CPUSomeAvg10            float64 `json:"cpu_some_avg10"`                 // /proc/pressure/cpu some avg10, percent
	LoadPerCPU              float64 `json:"load_per_cpu"`                   // 1-minute load average / CPUs
	MemorySoftLimitRatio    float64 `json:"memory_soft_limit_ratio"`        // live heap / soft memory limit (0: no limit)
	ForegroundKnown         bool    `json:"foreground_known"`               // the foreground and database readings were read
}

// Snapshot is host.pressure's result and the snapshot file's content. Fields are only ever added.
type Snapshot struct {
	Version         int      `json:"version"` // 1
	Tier            Tier     `json:"tier"`
	Reasons         []string `json:"reasons"`          // never null; empty at L0
	RetryAfterMS    int64    `json:"retry_after_ms"`   // 0 at L0: when looking again is worthwhile
	SampledAt       string   `json:"sampled_at"`       // RFC 3339, UTC
	SampledAtUnix   int64    `json:"sampled_at_unix"`  // seconds
	SampledAtUnixMS int64    `json:"sampled_at_unix_ms"`
	Readings        Readings `json:"readings"`
}

// SnapshotVersion is Snapshot.Version.
const SnapshotVersion = 1

func newSnapshot(at time.Time, tier Tier, reasons []string, retry time.Duration, r Readings) Snapshot {
	at = at.UTC()
	if reasons == nil {
		reasons = []string{}
	}
	return Snapshot{Version: SnapshotVersion, Tier: tier, Reasons: reasons, RetryAfterMS: max(retry.Milliseconds(), 0),
		SampledAt: at.Format(time.RFC3339), SampledAtUnix: at.Unix(), SampledAtUnixMS: at.UnixMilli(), Readings: r}
}

// Unavailable is the answer of a process that runs no sampler: L0, which never holds anyone back.
func Unavailable(at time.Time) Snapshot {
	return newSnapshot(at, TierL0, []string{ReasonSamplerUnavailable}, 0, Readings{})
}
