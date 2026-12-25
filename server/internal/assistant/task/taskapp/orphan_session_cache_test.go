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
			func(string, string) bool {
				probes++
				return true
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
			func(string, string) bool {
				probes++
				return true
			},
		)
		if !ok || !listed || row.SessionID != "canon-live" || probes != 0 {
			t.Fatalf("Resolve(alias) = (row=%+v, listed=%v, ok=%v, probes=%d)", row, listed, ok, probes)
		}
	})

	t.Run("unlisted past reconnect window requires confirmed probe absence", func(t *testing.T) {
		cache := taskapp.NewOrphanSessionCache()
		probes := 0
		fetch := func(string) ([]proto.Session, bool, error) { return []proto.Session{}, true, nil }
		// Live probe contradicts or cannot confirm absence -> ok=false (not orphaned), memoized.
		for range 2 {
			_, listed, ok := cache.Resolve("box", "still-running", oldConn, reconnectWait, now, fetch,
				func(string, string) bool {
					probes++
					return false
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
			func(string, string) bool { return true },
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
			func(string, string) bool {
				probes++
				return true
			},
		)
		if !ok || listed || probes != 0 {
			t.Fatalf("Resolve(reconnect grace) = (listed=%v, ok=%v, probes=%d), want (false, true, 0)", listed, ok, probes)
		}
	})
}
