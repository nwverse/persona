package mcpcatalog

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSnapshotRetention(t *testing.T) {
	var cache Snapshots
	now := time.Unix(100, 0)
	query := assistantwire.MCPToolsQuery{Assistant: true, SessionID: "chat"}
	key, ok := CacheKey(query)
	if !ok {
		t.Fatal("ordinary discovery must be cacheable")
	}
	query.CatalogOnly = true
	if _, ok := CacheKey(query); ok {
		t.Fatal("probe can read a cached snapshot")
	}
	reply := assistantwire.MCPToolsReply{CatalogDigest: "new"}
	for _, tc := range []struct {
		name             string
		transport, epoch uint64
		elapsed          time.Duration
		want             bool
	}{
		{"fresh", 1, 1, TTL - time.Nanosecond, true},
		{"expired", 1, 1, TTL, false},
		{"transport", 2, 1, 0, false},
		{"epoch", 1, 2, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache.Put(key, 1, 1, reply, now)
			cache.Prepare("chat", "new")
			_, hit := cache.Get(key, tc.transport, tc.epoch, now.Add(tc.elapsed))
			if hit != tc.want {
				t.Fatalf("hit = %v", hit)
			}
		})
	}
	cache.Put(key, 1, 1, reply, now)
	cache.Prepare("chat", "later")
	if cache.Len() != 0 {
		t.Fatal("obsolete snapshot retained")
	}
}

func TestPrewarmQueryUsesTheCacheableAssistantSnapshot(t *testing.T) {
	for _, assistant := range []bool{true, false} {
		query := PrewarmQuery("chat", assistant)
		if query.SessionID != "chat" || query.Assistant != assistant || !query.WithVisibility ||
			query.CatalogOnly || query.Revision != "" || query.Guest {
			t.Fatalf("prewarm query = %+v", query)
		}
		key, ok := CacheKey(query)
		if !ok {
			t.Fatalf("prewarm query is not cacheable: %+v", query)
		}
		var cache Snapshots
		now := time.Unix(100, 0)
		cache.Put(key, 1, 1, assistantwire.MCPToolsReply{Revision: "r1"}, now)
		if _, hit := cache.Get(key, 1, 1, now); !hit {
			t.Fatal("prewarmed snapshot did not survive the ordinary cache path")
		}
		probe := query
		probe.CatalogOnly = true
		if _, ok := CacheKey(probe); ok {
			t.Fatal("the launch catalog probe must not read or replace the prewarmed snapshot")
		}
	}
}
