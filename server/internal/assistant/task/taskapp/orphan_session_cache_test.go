package taskapp_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOrphanSessionCacheCompletenessAliasAndProbe(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	reconnectWait := 2 * time.Minute
	oldConn := now.Add(-10 * time.Minute)
	freshConn := now.Add(-30 * time.Second)

	t.Run("incomplete snapshot fails closed for unlisted agent without probing", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		fetches, probes := 0, 0
		_, listed, ok := cache.Resolve("box", "worker-missing", oldConn, reconnectWait, now,
			func(string) ([]proto.Session, bool, error) {
				fetches++
				return []proto.Session{{SessionID: "other-live", Status: proto.StatusWorking}}, false, nil
			},
			func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
				probes++
				return true, false, nil, false, false
			},
		)
		if ok || listed || fetches != 1 || probes != 0 {
			t.Fatalf("Resolve(incomplete unlisted) = (listed=%v, ok=%v, fetches=%d, probes=%d), want (false, false, 1, 0)",
				listed, ok, fetches, probes)
		}
		// Listed agent in the same incomplete snapshot is still resolved and uses the cached fetch.
		row, listed, ok := cache.Resolve("box", "other-live", oldConn, reconnectWait, now,
			func(string) ([]proto.Session, bool, error) {
				fetches++
				return nil, false, errors.New("should not refetch")
			},
			nil,
		)
		if !ok || !listed || row.SessionID != "other-live" || fetches != 1 {
			t.Fatalf("Resolve(incomplete listed) = (row=%+v, listed=%v, ok=%v, fetches=%d)", row, listed, ok, fetches)
		}
	})

	t.Run("aliased session resolves as listed without probing", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		aliased := proto.Session{SessionID: "canon-live", Agent: "claude", Status: proto.StatusWorking, PaneID: "w1:p1"}
		aliased.SetAliases([]string{"worker-orig"})
		probes := 0
		row, listed, ok := cache.Resolve("box", "worker-orig", oldConn, reconnectWait, now,
			func(string) ([]proto.Session, bool, error) { return []proto.Session{aliased}, true, nil },
			func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
				probes++
				return true, false, nil, false, false
			},
		)
		if !ok || !listed || row.SessionID != "canon-live" || probes != 0 {
			t.Fatalf("Resolve(alias) = (row=%+v, listed=%v, ok=%v, probes=%d)", row, listed, ok, probes)
		}
	})

	t.Run("ambiguous alias collision fails closed locally without probing", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		a := proto.Session{SessionID: "canon-a", Agent: "claude", Status: proto.StatusWorking}
		a.SetAliases([]string{"shared-alias"})
		b := proto.Session{SessionID: "canon-b", Agent: "claude", Status: proto.StatusWorking}
		b.SetAliases([]string{"shared-alias"})
		probes := 0
		_, listed, ok := cache.Resolve("box", "shared-alias", oldConn, reconnectWait, now,
			func(string) ([]proto.Session, bool, error) { return []proto.Session{a, b}, true, nil },
			func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
				probes++
				return true, false, nil, false, false
			},
		)
		if ok || listed || probes != 0 {
			t.Fatalf("Resolve(ambiguous alias) = (listed=%v, ok=%v, probes=%d), want (false, false, 0)", listed, ok, probes)
		}
	})

	t.Run("unlisted past reconnect window requires confirmed probe absence", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		probes := 0
		fetch := func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil }
		// Live probe contradicts or cannot confirm absence -> ok=false (not orphaned), memoized.
		for range 2 {
			_, listed, ok := cache.Resolve("box", "still-running", oldConn, reconnectWait, now, fetch,
				func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
					probes++
					return false, false, nil, false, false
				},
			)
			if ok || listed {
				t.Fatalf("Resolve(probe unknown) = (listed=%v, ok=%v), want (false, false)", listed, ok)
			}
		}
		if probes != 1 {
			t.Fatalf("probe calls = %d, want 1 (memoized per pass)", probes)
		}
		// Confirmed absent -> listed=false, ok=true.
		_, listed, ok := cache.Resolve("box", "truly-gone", oldConn, reconnectWait, now, fetch,
			func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
				return true, false, nil, false, false
			},
		)
		if !ok || listed {
			t.Fatalf("Resolve(probe confirmed missing) = (listed=%v, ok=%v), want (false, true)", listed, ok)
		}
	})

	t.Run("within reconnect window skips live probe", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		probes := 0
		_, listed, ok := cache.Resolve("box", "reconnecting", freshConn, reconnectWait, now,
			func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil },
			func(string, string, time.Duration) (bool, bool, []proto.Session, bool, bool) {
				probes++
				return true, false, nil, false, false
			},
		)
		if !ok || listed || probes != 0 {
			t.Fatalf("Resolve(reconnect grace) = (listed=%v, ok=%v, probes=%d), want (false, true, 0)", listed, ok, probes)
		}
	})

	t.Run("machine circuit breaker short-circuits failing machine without affecting peers", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		probesByMachine := map[string]int{}
		fetch := func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil }
		probe := func(machine, _ string, _ time.Duration) (bool, bool, []proto.Session, bool, bool) {
			probesByMachine[machine]++
			if machine == "stuck-box" {
				return false, true, nil, false, false
			}
			return true, false, nil, false, false
		}
		if _, _, ok := cache.Resolve("stuck-box", "s1", oldConn, reconnectWait, now, fetch, probe); ok {
			t.Fatal("first failing probe on stuck-box should fail closed")
		}
		if _, _, ok := cache.Resolve("stuck-box", "s2", oldConn, reconnectWait, now, fetch, probe); ok {
			t.Fatal("second session on tripped stuck-box should fail closed")
		}
		if probesByMachine["stuck-box"] != 1 {
			t.Fatalf("stuck-box probes = %d, want 1 (tripped after first failure)", probesByMachine["stuck-box"])
		}
		if _, listed, ok := cache.Resolve("healthy-box", "s3", oldConn, reconnectWait, now, fetch, probe); !ok || listed {
			t.Fatalf("healthy-box Resolve = (listed=%v, ok=%v), want (false, true)", listed, ok)
		}
		if probesByMachine["healthy-box"] != 1 {
			t.Fatalf("healthy-box probes = %d, want 1", probesByMachine["healthy-box"])
		}
	})

	t.Run("reuses one sessions.list fallback per machine per pass", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		probes := 0
		fetch := func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil }
		liveFallback := []proto.Session{{SessionID: "alive-on-node", Agent: "claude"}}
		probe := func(_ string, _ string, _ time.Duration) (bool, bool, []proto.Session, bool, bool) {
			probes++
			return true, false, liveFallback, true, true
		}
		if _, listed, ok := cache.Resolve("legacy-box", "gone-1", oldConn, reconnectWait, now, fetch, probe); !ok || listed {
			t.Fatalf("Resolve(gone-1) = (listed=%v, ok=%v), want (false, true)", listed, ok)
		}
		if _, listed, ok := cache.Resolve("legacy-box", "gone-2", oldConn, reconnectWait, now, fetch, probe); !ok || listed {
			t.Fatalf("Resolve(gone-2) = (listed=%v, ok=%v), want (false, true)", listed, ok)
		}
		if _, listed, ok := cache.Resolve("legacy-box", "alive-on-node", oldConn, reconnectWait, now, fetch, probe); ok || listed {
			t.Fatalf("Resolve(alive-on-node in cached fallback) = (listed=%v, ok=%v), want (false, false)", listed, ok)
		}
		if probes != 1 {
			t.Fatalf("legacy-box fallback probes = %d, want 1", probes)
		}

		// Incomplete fallback list caches fail-closed for all subsequent sessions on that machine.
		incompleteCache := taskapp.NewOrphanSessionCache()
		incProbes := 0
		incProbe := func(_ string, _ string, _ time.Duration) (bool, bool, []proto.Session, bool, bool) {
			incProbes++
			return true, false, []proto.Session{}, false, true
		}
		for _, sid := range []string{"a1", "a2", "a3"} {
			if _, _, ok := incompleteCache.Resolve("inc-box", sid, oldConn, reconnectWait, now, fetch, incProbe); ok {
				t.Fatalf("Resolve(%s) on incomplete fallback should fail closed", sid)
			}
		}
		if incProbes != 1 {
			t.Fatalf("incomplete fallback probes = %d, want 1", incProbes)
		}
	})

	t.Run("bounds total pass probe budget and probe count", func(t *testing.T) {
		clock := now
		cache := taskapp.NewOrphanSessionCache().WithProbeLimits(5*time.Second, 10, func() time.Time { return clock })
		probes := 0
		fetch := func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil }
		probe := func(_ string, _ string, remaining time.Duration) (bool, bool, []proto.Session, bool, bool) {
			probes++
			if remaining <= 0 {
				t.Fatalf("expected positive remaining budget, got %v", remaining)
			}
			clock = clock.Add(3 * time.Second)
			return true, false, nil, false, false
		}
		if _, _, ok := cache.Resolve("m1", "s1", oldConn, reconnectWait, now, fetch, probe); !ok {
			t.Fatal("first probe within budget should succeed")
		}
		if _, _, ok := cache.Resolve("m2", "s2", oldConn, reconnectWait, now, fetch, probe); !ok {
			t.Fatal("second probe within budget should succeed")
		}
		// 6s spent >= 5s budget -> third probe skipped and fails closed.
		if _, _, ok := cache.Resolve("m3", "s3", oldConn, reconnectWait, now, fetch, probe); ok {
			t.Fatal("third probe after budget exhausted should fail closed")
		}
		if probes != 2 {
			t.Fatalf("probes = %d, want 2", probes)
		}
	})
}
