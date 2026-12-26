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

type pools struct{ background chan db.PoolStat }

func (p *pools) PoolStats() db.PoolStatsReport {
	return db.PoolStatsReport{Pools: []db.PoolStat{{Role: "fg", Waiting: 1}, <-p.background}}
}

func TestBusyGroupDefersAndCatchesUp(t *testing.T) {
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
		calls := make(chan string, 4)
		step := func(name string) maintenance.Step {
			return maintenance.OlderThan(name, time.Hour, func(_ context.Context, before time.Time) (int64, error) {
				if !before.Equal(start.Add(5*time.Second - time.Hour)) {
					t.Errorf("stale cutoff %v", before)
				}
				calls <- name
				return 1, nil
			})
		}
		go gate.Run(ctx, nil, 0, time.Minute, t.Logf, step("minutes"), step("hours"), step("prune"))
		synctest.Wait()
		close(release)
		synctest.Wait()
		if len(calls) != 0 {
			t.Fatal("busy pass started early")
		}
		var got []string
		for range 3 {
			select {
			case name := <-calls:
				got = append(got, name)
			case <-time.After(6 * time.Second):
				t.Fatalf("missing catch-up step after %v", got)
			}
		}
		if !slices.Equal(got, []string{"minutes", "hours", "prune"}) {
			t.Fatalf("catch-up pass: %v", got)
		}
	})
}

func TestPoolPressureAndFailedRollupKeepInputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var gate maintenance.Gate
		store := &pools{make(chan db.PoolStat)}
		pressure := db.PoolStat{Role: db.PoolBackground.String(), MaxConns: 5, Acquired: 5}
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
		pass := func(after time.Duration, wantRolls, wantPrunes int) {
			t.Helper()
			start := time.Now()
			select {
			case store.background <- pressure:
			case <-time.After(after + time.Second):
				t.Fatal("maintenance did not check pressure")
			}
			synctest.Wait()
			if time.Since(start) != after || rolls != wantRolls || prunes != wantPrunes {
				t.Fatalf("after %v: rollups and prunes = %d, %d, want %d, %d after %v", time.Since(start), rolls, prunes, wantRolls, wantPrunes, after)
			}
		}
		pass(0, 0, 0)
		for range 12 {
			pass(5*time.Second, 0, 0)
		}
		if warnings != 1 {
			t.Fatalf("deferral warnings = %d", warnings)
		}
		pressure.Acquired = 4
		pass(5*time.Second, 0, 0)
		pressure.Acquired, pressure.Waiting = 0, 1
		pass(5*time.Second, 0, 0)
		pressure.Waiting = 0
		pass(5*time.Second, 1, 0)
		pass(time.Minute, 2, 1)
		cancel()
		synctest.Wait()
	})
}
