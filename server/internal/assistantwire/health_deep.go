package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
)

// MethodHealthDeep queries the manager's deep health diagnostics over the bus using its
// control pool (:ctl), so it still answers even when :fg is saturated (#18578 PR-3).
const MethodHealthDeep = "assistant.health_deep"

// HealthDeepMethod is the typed bus descriptor for MethodHealthDeep.
var HealthDeepMethod = buswire.Method[buswire.None, HealthDeepReport]{Name: MethodHealthDeep}

// PoolStatView is one DB pool's live status in /api/v1/health/deep.
type PoolStatView struct {
	Role        string `json:"role"`
	Application string `json:"application"`
	MaxConns    int32  `json:"max_conns"`
	Total       int32  `json:"total"`
	Acquired    int32  `json:"acquired"`
	Idle        int32  `json:"idle"`
	Waiting     int64  `json:"waiting"`
	Saturated   bool   `json:"saturated"`
}

// IdleInTxView describes one backend session idle in transaction beyond the age threshold.
type IdleInTxView struct {
	PID         int32   `json:"pid"`
	Application string  `json:"application"`
	AgeSeconds  float64 `json:"age_seconds"`
	Query       string  `json:"query,omitempty"`
}

// HealthDeepReport is returned by assistant.health_deep and embedded in GET /api/v1/health/deep.
type HealthDeepReport struct {
	OK                            bool           `json:"ok"`
	DBReachable                   bool           `json:"db_reachable"`
	DBError                       string         `json:"db_error,omitempty"`
	Pools                         []PoolStatView `json:"pools"`
	AgedIdleInTx                  int            `json:"aged_idle_in_tx"`
	AgedIdleInTxRows              []IdleInTxView `json:"aged_idle_in_tx_rows,omitempty"`
	DBPoolReentrantAcquireTotal   int64          `json:"db_pool_reentrant_acquire_total"`
	DBPoolSaturatedTotal          int64          `json:"db_pool_saturated_total"`
	ExtensionLeaseRenewAgeSeconds float64        `json:"extension_lease_renew_age_seconds"`
	Timestamp                     time.Time      `json:"timestamp"`
}
