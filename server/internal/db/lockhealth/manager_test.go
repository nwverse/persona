package lockhealth_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/lockhealth"
)

func TestManagerLockWaitsSaturateWithoutPoolExhaustion(t *testing.T) {
	rep := assistantwire.HealthDeepReport{
		DBReachable: true,
		Pools: []assistantwire.PoolStatView{
			{Role: assistantwire.PoolRoleForeground, MaxConns: 12, Acquired: 2, Idle: 10},
		},
		DBLockWaiting: 1,
		DBLockWaitRows: []assistantwire.LockWaitView{
			{AgeSeconds: 1, Query: `UPDATE settings SET value = $1`},
		},
	}
	saturated, reason := lockhealth.Manager(rep)
	if !saturated || reason != "manager_"+lockhealth.ReasonCriticalTable {
		t.Fatalf("Manager(settings lock) = (%v, %q), want saturation", saturated, reason)
	}
}

func TestManagerOrdinaryLockWaitDoesNotSaturate(t *testing.T) {
	rep := assistantwire.HealthDeepReport{
		DBReachable:   true,
		Pools:         []assistantwire.PoolStatView{{Role: assistantwire.PoolRoleForeground, MaxConns: 12, Acquired: 2, Idle: 10}},
		DBLockWaiting: 1,
		DBLockWaitRows: []assistantwire.LockWaitView{
			{AgeSeconds: 1, Query: `UPDATE todos SET done = true WHERE id = $1`},
		},
	}
	if saturated, reason := lockhealth.Manager(rep); saturated || reason != "" {
		t.Fatalf("Manager(short ordinary wait) = (%v, %q), want healthy", saturated, reason)
	}
}
