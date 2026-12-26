package devices

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A brief read goes on without a slow computer and says so. The computer finishes behind, so the next read has it. With
// more time it waits for it.
func TestABriefUsageRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		u := &usageWindowsHub{}
		source := func(id string, after time.Duration) usageSource {
			return usageSource{id: id, online: true, ask: func(ctx context.Context) (proto.UsageSnapshot, error) {
				select {
				case <-time.After(after):
				case <-ctx.Done():
					return proto.UsageSnapshot{}, ctx.Err()
				}
				win := []proto.UsageWindow{uw("7d", 10080, 10, now.Add(time.Hour))}
				return proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{{UsageAccount: proto.UsageAccount{Provider: "codex", Name: id, SampledAt: now, Windows: win}}}}, nil
			}}
		}
		sources := []usageSource{source("quick", 100*time.Millisecond), source("slow", 4*time.Second)}
		behind := 0
		read := func(wait time.Duration) int {
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			return len(u.briefly(ctx, sources, time.Now(), func() { behind++ }))
		}
		start := time.Now()
		if n := read(2 * time.Second); n != 1 || behind != 1 || time.Since(start) != 2*time.Second {
			t.Errorf("%d accounts after %s, behind %d", n, time.Since(start), behind)
		}
		if n := read(6 * time.Second); n != 2 || behind != 1 || time.Since(start) != 4*time.Second {
			t.Errorf("%d accounts after %s, behind %d", n, time.Since(start), behind)
		}
		if n := read(0); n != 2 || behind != 1 || time.Since(start) != 4*time.Second {
			t.Errorf("a fresh answer: %d accounts after %s, behind %d", n, time.Since(start), behind)
		}
		refreshed := make(chan struct{})
		go func() { defer close(refreshed); _, _ = u.refreshNow(t.Context(), sources) }()
		synctest.Wait()
		if n := read(6 * time.Second); n != 2 || time.Since(start) != 4*time.Second {
			t.Errorf("during a Refresh now: %d accounts after %s", n, time.Since(start))
		}
		<-refreshed
	})
}

// Whoever has little time left gets what is known when that is over, or at once when there is none left, whichever way the
// usage is read and whatever is known. Without WithBriefUsage a reader has the time it had before.
func TestAReadOfTheUsageEndsInTime(t *testing.T) {
	kept := []proto.UsageAccount{{Provider: "codex", Name: "kept"}}
	for state, prepare := range map[string]func(u *usageWindowsHub, now time.Time){
		"nothing is known yet":  func(*usageWindowsHub, time.Time) {},
		"an answer of long ago": func(u *usageWindowsHub, now time.Time) { u.merged, u.at = kept, now.Add(-usageHubKept) },
		"an answer of just now": func(u *usageWindowsHub, now time.Time) { u.merged, u.at = kept, now.Add(-usageHubFresh) },
		"a quota that changed": func(u *usageWindowsHub, now time.Time) {
			u.merged, u.at, u.quotaPending = kept, now, true
			u.at = time.Time{}
		},
	} {
		for reader, read := range map[string]func(d *Devices, ctx context.Context){
			"accounts": func(d *Devices, ctx context.Context) { d.UsageAccounts(ctx) },
			"capacity": func(d *Devices, ctx context.Context) { d.CapacitySnapshot(ctx) },
		} {
			for _, left := range []time.Duration{50 * time.Millisecond, 0} {
				t.Run(state+"/"+reader+"/"+left.String(), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						d := New(Options{})
						prepare(&d.usageWin, time.Now())
						d.usageWin.loading = make(chan struct{}) // a computer that does not answer is being asked
						ctx, cancel := context.WithTimeout(t.Context(), left)
						defer cancel()
						behind := 0
						start := time.Now()
						read(d, WithBriefUsage(ctx, func() { behind++ }))
						if took := time.Since(start); took > left || behind != 1 {
							t.Errorf("it took %s with %s left, behind %d", took, left, behind)
						}
					})
				})
			}
		}
	}
}
