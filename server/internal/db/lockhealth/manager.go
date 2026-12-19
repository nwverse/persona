package lockhealth

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// LockReason classifies the hub's or manager's current lock waits from wire rows.
func LockReason(waiting int, rows []assistantwire.LockWaitView) string {
	waits := make([]Wait, 0, len(rows))
	for _, row := range rows {
		waits = append(waits, Wait{Age: time.Duration(row.AgeSeconds * float64(time.Second)), Query: row.Query})
	}
	return Reason(waiting, waits)
}

// HubReason returns the readiness reason for Hub-local lock waits, or "". Hub callers keep this
// separate from manager saturation so it cannot trigger a manager restart.
func HubReason(waiting int, rows []assistantwire.LockWaitView) string {
	if reason := LockReason(waiting, rows); reason != "" {
		return "hub_" + reason
	}
	return ""
}

// LockWaitViews converts database lock-wait rows for the deep-health response and classifier.
func LockWaitViews(rows []db.LockWait) []assistantwire.LockWaitView {
	out := make([]assistantwire.LockWaitView, 0, len(rows))
	for _, row := range rows {
		out = append(out, assistantwire.LockWaitView{
			PID: row.PID, Application: row.Application, AgeSeconds: row.Age.Seconds(),
			WaitEvent: row.WaitEvent, Query: row.Query,
		})
	}
	return out
}

// Manager reports whether the child manager cannot serve its foreground work. Lock contention
// contention is included even when the pool is not fully acquired: a settings or
// conversation-table lock can stall every request while pool waiting remains at zero.
func Manager(rep assistantwire.HealthDeepReport) (bool, string) {
	if !rep.DBReachable {
		return true, "manager_db_unreachable"
	}
	for _, p := range rep.Pools {
		if (p.Role == assistantwire.PoolRoleForeground || p.Role == assistantwire.PoolRoleSingle) && p.MaxConns > 0 && p.Acquired >= p.MaxConns && p.Waiting > 0 {
			return true, "manager_fg_pool_saturated"
		}
	}
	if rep.AgedIdleInTx > 0 {
		return true, "manager_aged_idle_in_tx"
	}
	if reason := LockReason(rep.DBLockWaiting, rep.DBLockWaitRows); reason != "" {
		return true, "manager_" + reason
	}
	return false, ""
}
