package store

import (
	"strings"
	"testing"
)

// TestReadCacheByteCapIsStrict verifies the shared 12 MiB budget across all
// domains: every insertion sequence leaves charged bytes at or below the hard
// cap and eviction actually happens, regardless of entry count.
func TestReadCacheByteCapIsStrict(t *testing.T) {
	c := newServeReadCache()
	if c.maxBytes != ServeReadCacheMaxBytes || ServeReadCacheMaxBytes != 12*1024*1024 {
		t.Fatalf("hard cap = %d, want 12 MiB", ServeReadCacheMaxBytes)
	}

	const big = 4 * 1024 // 4 KiB rendered value
	domains := []ReadCacheDomain{ReadCacheMemberSummary, ReadCacheEvidence, ReadCacheColdFields, ReadCacheQuotes}
	for i := 0; i < 4000; i++ {
		domain := domains[i%len(domains)]
		id := "synth-id-" + strings.Repeat("a", 16) + "-" + itoa(i)
		c.put(domain, 3, id, strings.Repeat("x", big))
		if got := c.Stats().Bytes; got > ServeReadCacheMaxBytes {
			t.Fatalf("bytes %d exceed cap %d after insert %d", got, ServeReadCacheMaxBytes, i)
		}
	}
	st := c.Stats()
	if st.Evictions == 0 {
		t.Fatal("expected LRU evictions under a 12 MiB budget")
	}
	if st.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("final bytes %d exceed cap", st.Bytes)
	}
	if st.Entries > 4000 {
		t.Fatalf("entries %d > inserted", st.Entries)
	}

	// A single oversized value must never be retained and must not break the cap.
	before := c.Stats()
	c.put(ReadCacheQuotes, 3, "huge", strings.Repeat("y", int(ServeReadCacheMaxBytes)+1024))
	after := c.Stats()
	if after.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("oversized insert pushed bytes to %d", after.Bytes)
	}
	if after.Entries != before.Entries {
		t.Fatal("oversized value was retained")
	}
}

// TestReadCacheKeyIncludesGenerationAndResetDropsDomain verifies
// generation is part of the key and a domain reset frees its bytes while other
// domains survive.
func TestReadCacheKeyIncludesGenerationAndResetDropsDomain(t *testing.T) {
	c := newServeReadCache()
	c.put(ReadCacheEvidence, 1, "e1", strings.Repeat("e", 1024))
	c.put(ReadCacheEvidence, 2, "e1", strings.Repeat("f", 1024))
	c.put(ReadCacheQuotes, 1, "q1", strings.Repeat("q", 1024))

	if _, ok := c.get(ReadCacheEvidence, 1, "e1"); !ok {
		t.Fatal("generation 1 entry missing before reset")
	}
	if _, ok := c.get(ReadCacheEvidence, 2, "e1"); !ok {
		t.Fatal("generation 2 entry missing")
	}
	dropped := c.resetDomain(ReadCacheEvidence)
	if dropped <= 0 {
		t.Fatal("resetDomain should report dropped bytes")
	}
	if _, ok := c.get(ReadCacheEvidence, 1, "e1"); ok {
		t.Fatal("old generation entry survived domain reset")
	}
	if _, ok := c.get(ReadCacheQuotes, 1, "q1"); !ok {
		t.Fatal("unrelated quote domain was dropped")
	}
	if c.Stats().Bytes == 0 {
		t.Fatal("quote bytes should remain charged after evidence reset")
	}
	// Resetting an absent domain is harmless and reports zero.
	if n := c.resetDomain(ReadCacheColdFields); n != 0 {
		t.Fatalf("reset of empty domain dropped %d bytes", n)
	}
}

// TestReadCacheEstimateChargesKeyAndValue locks the accounting ingredients.
func TestReadCacheEstimateChargesKeyAndValue(t *testing.T) {
	base := estimateReadCacheBytes(ReadCacheEvidence, 7, "id", "")
	withValue := estimateReadCacheBytes(ReadCacheEvidence, 7, "id", strings.Repeat("v", 500))
	if withValue <= base+400 {
		t.Fatalf("value bytes not charged: base=%d withValue=%d", base, withValue)
	}
	withLongID := estimateReadCacheBytes(ReadCacheEvidence, 7, strings.Repeat("i", 200), "")
	if withLongID <= base {
		t.Fatal("id bytes not charged")
	}
}

// TestReadCacheShrinkForPressure halves occupancy and never exceeds the cap.
func TestReadCacheShrinkForPressure(t *testing.T) {
	c := newServeReadCache()
	for i := 0; i < 2000; i++ {
		c.put(ReadCacheMemberSummary, 1, "m"+itoa(i), strings.Repeat("m", 4096))
	}
	before := c.Stats().Bytes
	if before == 0 || before > ServeReadCacheMaxBytes {
		t.Fatalf("unexpected pre-shrink bytes %d", before)
	}
	c.ShrinkForPressure()
	after := c.Stats().Bytes
	if after >= before {
		t.Fatalf("pressure shrink did not reduce bytes: before=%d after=%d", before, after)
	}
	if after > ServeReadCacheMaxBytes {
		t.Fatalf("bytes %d exceed cap after shrink", after)
	}
}

// TestReadCacheNilSafe ensures nil hubs are no-ops for direct callers.
func TestReadCacheNilSafe(t *testing.T) {
	var c *serveReadCache
	c.put(ReadCacheQuotes, 1, "x", "y")
	if _, ok := c.get(ReadCacheQuotes, 1, "x"); ok {
		t.Fatal("nil cache returned a value")
	}
	c.resetDomain(ReadCacheQuotes)
	c.ShrinkForPressure()
	if c.Stats().Bytes != 0 {
		t.Fatal("nil stats non-zero")
	}
}
