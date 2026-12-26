package maintenance_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices/maintenance"
)

type pools struct{ background db.PoolStat }

func (p *pools) PoolStats() db.PoolStatsReport {
	return db.PoolStatsReport{Pools: []db.PoolStat{{Role: "fg", Waiting: 1}, p.background}}
}

func TestBusyGroupDefersWithoutHoldingUpWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var gate maintenance.Gate
		release := make(chan struct{})
		entered := make(chan struct{})
		go gate.Run(ctx, nil, 0, time.Minute, t.Logf, maintenance.OlderThan("metrics", time.Hour, func(context.Context, time.Time) (int64, error) {
			close(entered)
			<-release
			return 1, nil
		}))
		<-entered
		start := time.Now()
		var calls []string
		step := func(name string) maintenance.Step {
			return maintenance.OlderThan(name, time.Hour, func(_ context.Context, before time.Time) (int64, error) {
				if !before.Equal(start.Add(5*time.Second - time.Hour)) {
					t.Errorf("stale cutoff %v", before)
				}
				calls = append(calls, name)
				return 1, nil
			})
		}
		go gate.Run(ctx, nil, 0, time.Minute, t.Logf, step("minutes"), step("hours"), step("prune"))
		synctest.Wait()
		close(release)
		synctest.Wait()
		if len(calls) != 0 {
			t.Fatalf("busy pass started early: %v", calls)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !slices.Equal(calls, []string{"minutes", "hours", "prune"}) {
			t.Fatalf("catch-up pass: %v", calls)
		}
	})
}

func TestPoolPressureAndFailedRollupKeepInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var gate maintenance.Gate
		store := &pools{db.PoolStat{Role: db.PoolBackground.String(), MaxConns: 5, Acquired: 5}}
		var rolls, prunes, warnings int
		go gate.Run(ctx, store, 0, time.Minute, func(string, ...any) { warnings++ },
			maintenance.OlderThan("rollup", time.Hour, func(context.Context, time.Time) (int64, error) {
				rolls++
				if rolls == 1 {
					return 0, errors.New("rollup unavailable")
				}
				return 1, nil
			}),
			maintenance.OlderThan("prune", time.Hour, func(context.Context, time.Time) (int64, error) {
				prunes++
				return 1, nil
			}))
		advance := func(d time.Duration, wantRolls, wantPrunes int) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			if rolls != wantRolls || prunes != wantPrunes {
				t.Fatalf("rollups and prunes = %d, %d, want %d, %d", rolls, prunes, wantRolls, wantPrunes)
			}
		}
		advance(time.Minute, 0, 0)
		if warnings != 1 {
			t.Fatalf("deferral warnings = %d", warnings)
		}
		store.background.Acquired = 4
		advance(5*time.Second, 0, 0)
		store.background.Acquired, store.background.Waiting = 0, 1
		advance(5*time.Second, 0, 0)
		store.background.Waiting = 0
		advance(5*time.Second, 1, 0)
		advance(time.Minute, 2, 1)
		cancel()
		advance(time.Minute, 2, 1)
	})
}
