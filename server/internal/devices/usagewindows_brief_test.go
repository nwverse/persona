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
			return len(u.briefly(t.Context(), sources, time.Now(), briefUsage{wait, func() { behind++ }}))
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
