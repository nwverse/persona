package local

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestFindCacheTTLAndSingleFlight(t *testing.T) {
	c := NewFindCache()
	c.TTL = time.Hour
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	key := FindKey("/proj", 100)

	e1, owner1 := c.Get(key, base)
	if !owner1 {
		t.Fatal("first caller must own the fetch")
	}
	e2, owner2 := c.Get(key, base.Add(time.Second))
	if owner2 || e2 != e1 {
		t.Fatal("concurrent caller must join in-flight entry")
	}
	c.Finish(key, e1, []string{"one.txt"}, nil, base.Add(2*time.Second))
	if err := e2.Wait(context.Background()); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if got := e2.Res.([]string); len(got) != 1 || got[0] != "one.txt" {
		t.Fatalf("shared res = %v", got)
	}

	// Within TTL, cached entry is reused.
	e3, owner3 := c.Get(key, base.Add(30*time.Minute))
	if owner3 || e3 != e1 {
		t.Fatal("entry within TTL must be reused")
	}
	// Past TTL, a fresh entry is allocated.
	e4, owner4 := c.Get(key, base.Add(2*time.Hour))
	if !owner4 || e4 == e1 {
		t.Fatal("expired entry must be refreshed")
	}
	// Failures are never cached.
	boom := errors.New("scan failed")
	c.Finish(key, e4, nil, boom, base.Add(2*time.Hour))
	if !errors.Is(e4.Err, boom) {
		t.Fatalf("err = %v, want %v", e4.Err, boom)
	}
	_, owner5 := c.Get(key, base.Add(2*time.Hour+time.Second))
	if !owner5 {
		t.Fatal("failed entry must not remain cached")
	}
}

func TestFindCacheEvictsOldestBeyondMax(t *testing.T) {
	c := NewFindCache()
	c.TTL = time.Hour
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	for i := range findCacheMax + 3 {
		k := FindKey(fmt.Sprintf("/dir-%02d", i), 10)
		ts := base.Add(time.Duration(i) * time.Second)
		e, owner := c.Get(k, ts)
		if !owner {
			t.Fatalf("dir %d should be fresh", i)
		}
		c.Finish(k, e, i, nil, ts)
	}
	if got := len(c.m); got != findCacheMax {
		t.Fatalf("cache size = %d, want %d", got, findCacheMax)
	}
	// The oldest keys (0, 1, 2) were evicted while the newest remain.
	if _, ok := c.m[FindKey("/dir-00", 10)]; ok {
		t.Fatal("oldest key should have been evicted")
	}
	if _, ok := c.m[FindKey(fmt.Sprintf("/dir-%02d", findCacheMax+2), 10)]; !ok {
		t.Fatal("newest key should remain cached")
	}
}
