package exitline

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestClaimsReadingCacheSeparatesCarrierReview(t *testing.T) {
	member := &entry.Entry{ID: "i-old", OriginVersion: "daily/20@rules/5"}
	entries := []*entry.Entry{member}
	cache := NewClaimsReadCache(16)
	carrier := func(class entry.MemoryClass) *ClaimsSource {
		return &ClaimsSource{
			ReadCache: cache,
			HotLookup: func(id string) *entry.Entry {
				return &entry.Entry{ID: id, MemoryClassV06: class}
			},
		}
	}
	universal := carrier(entry.ClassUniversalContract)
	ops := carrier(entry.ClassOpsRunbook)
	k1, ok1 := claimsReadingCacheKey(universal, "j-carrier", entries, settle.ClaimsContext{})
	k2, ok2 := claimsReadingCacheKey(ops, "j-carrier", entries, settle.ClaimsContext{})
	if !ok1 || !ok2 {
		t.Fatal("cache keys were not generated")
	}
	if k1 == k2 {
		t.Fatal("universal and non-universal carriers shared a claims cache key")
	}
}
