package codexhome

import (
	"fmt"
	"time"
)

// UnavailableLogInfo carries the timing and count facts for the one diagnostic
// line the node emits when a bounded home index cannot verify a home. The node
// owns the cache locks and the snapshot/refresh lookups; this renders the exact
// stable line so the format and its millisecond math live in the node-free core.
type UnavailableLogInfo struct {
	home       string
	reason     string
	holder     string
	held       time.Duration
	rows       int
	suppressed int

	now            time.Time
	scanStarted    time.Time
	probeStarted   time.Time
	refreshStarted time.Time
}

// NewUnavailableLogInfo groups the facts for one unavailable-home line.
func NewUnavailableLogInfo(home, reason, holder string, held time.Duration, rows, suppressed int, now, scanStarted, probeStarted, refreshStarted time.Time) UnavailableLogInfo {
	return UnavailableLogInfo{
		home: home, reason: reason, holder: holder, held: held,
		rows: rows, suppressed: suppressed, now: now,
		scanStarted: scanStarted, probeStarted: probeStarted, refreshStarted: refreshStarted,
	}
}

// UnavailableLogLine renders the stable
// "codex home unavailable home=... reason=... ..." diagnostic. Zero run starts
// render a zero millisecond span.
func UnavailableLogLine(in UnavailableLogInfo) string {
	holder := in.holder
	if holder == "" {
		holder = "-"
	}
	return fmt.Sprintf(
		"codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=%d holder=%s held_ms=%d",
		in.home, in.reason, in.rows,
		elapsedMS(in.now, in.scanStarted), elapsedMS(in.now, in.probeStarted), elapsedMS(in.now, in.refreshStarted),
		in.suppressed, holder, in.held.Milliseconds(),
	)
}

func elapsedMS(now, started time.Time) int64 {
	if started.IsZero() {
		return 0
	}
	return max(int64(0), now.Sub(started).Milliseconds())
}
