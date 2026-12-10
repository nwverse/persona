package source

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// These tests cover the memory bounds of a window read: an oversized scan is not retained, age expires a scan even
// when nobody calls the tool again, the cache enforces a total byte budget, and the parallel fleet read has the
// same lines, evidence and gaps as the serial one.

func memoryTestReader() *Reader {
	r := New(nil)
	r.limits.cacheTTL = time.Hour
	r.limits.cacheEntries = 8
	r.limits.cacheBytes = 1 << 30
	r.limits.cacheEntryBytes = 1 << 30
	return r
}

func startMemoryScan(r *Reader, key ownerScanKey) *ownerScan {
	sc := &ownerScan{done: make(chan struct{})}
	r.mu.Lock()
	r.keepScan(key, sc)
	r.mu.Unlock()
	return sc
}

func cachedScan(r *Reader, key ownerScanKey) (*ownerScan, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sc, ok := r.scans[key]
	return sc, ok
}

func TestOwnerOversizedScanDoesNotEnterCache(t *testing.T) {
	r := memoryTestReader()
	r.limits.cacheEntryBytes = 4096
	key := ownerScanKey{from: ownerT0, until: ownerT0.Add(time.Hour)}
	sc := startMemoryScan(r, key)
	sc.lines = []ownerScanned{{line: ownerLine{item: ownerText(1, ownerT0, strings.Repeat("x", 8192))}}}
	r.finishScan(key, sc)

	if sc.bytes <= r.limits.cacheEntryBytes {
		t.Fatalf("the fixture is %d bytes, under the %d-byte entry limit", sc.bytes, r.limits.cacheEntryBytes)
	}
	if _, kept := cachedScan(r, key); kept {
		t.Fatal("a scan over the entry byte limit stayed in the cache")
	}
	select {
	case <-sc.done:
	default:
		t.Fatal("the scan was removed from the cache but its callers were not released")
	}
}

func TestOwnerCachedScanExpiresWithoutAnotherCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := memoryTestReader()
		r.limits.cacheTTL = 15 * time.Millisecond
		key := ownerScanKey{from: ownerT0, until: ownerT0.Add(time.Hour)}
		sc := startMemoryScan(r, key)
		sc.lines = []ownerScanned{{line: ownerLine{item: ownerText(1, ownerT0, "Expire this finished read.")}}}
		r.finishScan(key, sc)
		if _, kept := cachedScan(r, key); !kept {
			t.Fatal("the new scan was not cached")
		}

		// The cache's own timer must remove it; no Answer, keepScan or other access happens here.
		<-time.After(2 * r.limits.cacheTTL)
		synctest.Wait()
		if _, kept := cachedScan(r, key); kept {
			t.Fatal("the expired scan is still cached with no further tool call")
		}
	})
}

func TestOwnerCacheEvictsTheOldestPastItsTotalBytes(t *testing.T) {
	r := memoryTestReader()
	base := time.Now() // inside the TTL: this test is about byte order, not age expiry
	keys := []ownerScanKey{
		{from: base, until: base.Add(time.Hour)},
		{from: base.Add(time.Hour), until: base.Add(2 * time.Hour)},
		{from: base.Add(2 * time.Hour), until: base.Add(3 * time.Hour)},
	}
	finish := func(i int, at time.Time) *ownerScan {
		sc := startMemoryScan(r, keys[i])
		sc.lines = []ownerScanned{{line: ownerLine{item: ownerText(i+1, at,
			fmt.Sprintf("Cached window %d with some words to keep.", i))}}}
		r.finishScanAt(keys[i], sc, at)
		return sc
	}

	first := finish(0, base)
	one := first.bytes
	// Two entries fit; three of this size do not. The third finish must evict the oldest, not merely count entries.
	r.limits.cacheBytes = 2*one + one/2
	second := finish(1, base.Add(time.Second))
	third := finish(2, base.Add(2*time.Second))

	if _, kept := cachedScan(r, keys[0]); kept {
		t.Fatal("the oldest scan survived the total-byte eviction")
	}
	if _, kept := cachedScan(r, keys[1]); !kept {
		t.Fatal("the second scan was evicted instead of the oldest")
	}
	if _, kept := cachedScan(r, keys[2]); !kept {
		t.Fatal("the newest scan was evicted")
	}
	var total int64
	r.mu.Lock()
	for _, sc := range r.scans {
		if sc.finished() {
			total += sc.bytes
		}
	}
	r.mu.Unlock()
	if total > r.limits.cacheBytes {
		t.Fatalf("cached bytes %d exceed the limit %d (entries %d, %d, %d)", total, r.limits.cacheBytes, first.bytes, second.bytes, third.bytes)
	}
}

func TestOwnerReadByteBudgetBoundsTheWholeFleet(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(24*time.Hour)
	items := make([]proto.Item, 0, 10)
	for i := 1; i <= 10; i++ {
		at := from.Add(time.Duration(i) * time.Minute)
		items = append(items, ownerText(i, at, fmt.Sprintf("Owner message %d %s", i, strings.Repeat("about the release plan ", 20))))
	}
	pages := &ownerPages{items: map[string][]proto.Item{}}
	var targets []ownerTarget
	for _, m := range []string{"alpha", "beta", "gamma", "delta"} {
		pages.items[m+"/s"] = items
		targets = append(targets, ownerTarget{machine: m, machineName: m, session: "s", title: "Session"})
	}
	oneItem := ownerItemBytes(items[0])
	limit := 2 * oneItem // exactly the fake's two-item page

	sc := ownerScanTargetsWith(context.Background(), targets, from, until, pages.read, nil, 1000,
		ownerReadOptions{maxBytes: limit, maxItemBytes: 1 << 20, readers: 2, machines: 2})
	if sc.readBytes > limit {
		t.Fatalf("the fleet read took %d bytes over its %d-byte budget", sc.readBytes, limit)
	}
	gaps := append([]ownerGap{}, sc.unread...)
	gaps = append(gaps, sc.incomplete...)
	var text strings.Builder
	for _, g := range gaps {
		text.WriteString(g.text)
		text.WriteByte('\n')
	}
	if !strings.Contains(text.String(), "byte budget") {
		t.Fatalf("the stopped read did not name its byte budget: %q", text.String())
	}
}

func TestOwnerParallelReadMatchesTheSerialRead(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(24*time.Hour)
	pages := &ownerPages{items: map[string][]proto.Item{}, fail: map[string]bool{"broken": true}}
	var targets []ownerTarget
	for _, m := range []string{"alpha", "beta", "gamma", "broken"} {
		for _, s := range []string{"one", "two"} {
			key := m + "/" + s
			var items []proto.Item
			for i := 1; i <= 12; i++ {
				at := from.Add(time.Duration(i) * time.Minute)
				if i%3 == 0 {
					items = append(items, ownerToolUse(i, at, "Bash", map[string]any{
						"command": fmt.Sprintf("printf '%s %d'", key, i),
					}))
					continue
				}
				items = append(items, ownerText(i, at, fmt.Sprintf("Message %d from %s about the release plan.", i, key)))
			}
			pages.items[key] = items
			targets = append(targets, ownerTarget{machine: m, machineName: m, session: s, title: s})
		}
	}
	offline := map[string]string{"offline": "Offline"}
	read := func(opts ownerReadOptions) *ownerScan {
		return ownerScanTargetsWith(context.Background(), targets, from, until, pages.read, offline, 1000, opts)
	}
	parallel := read(ownerReadOptions{readers: 4, machines: 0})
	serial := read(ownerReadOptions{readers: 1, machines: 1})

	if got, want := ownerReadSignature(parallel), ownerReadSignature(serial); got != want {
		t.Fatalf("parallel and serial reads differ\n--- parallel ---\n%s\n--- serial ---\n%s", got, want)
	}
}

// ownerReadSignature makes the concurrent accumulation order irrelevant while comparing every retained result.
func ownerReadSignature(sc *ownerScan) string {
	lines := make([]string, 0, len(sc.lines))
	for _, l := range sc.lines {
		lines = append(lines, fmt.Sprintf("%s|%s|%d|%s", l.line.machine, l.line.session, l.line.item.Seq, l.line.item.Text))
	}
	calls := make([]string, 0, len(sc.evidence.calls))
	for _, c := range sc.evidence.calls {
		calls = append(calls, fmt.Sprintf("%d|%s|%s|%s|%s", c.at.UnixNano(), c.machine, c.session, c.name, c.words))
	}
	gaps := make([]string, 0, len(sc.unread)+len(sc.incomplete))
	for _, g := range sc.unread {
		gaps = append(gaps, "unread|"+g.machine+"|"+g.text)
	}
	for _, g := range sc.incomplete {
		gaps = append(gaps, "incomplete|"+g.machine+"|"+g.text)
	}
	for _, list := range [][]string{lines, calls, gaps} {
		sort.Strings(list)
	}
	return "lines:\n" + strings.Join(lines, "\n") + "\ncalls:\n" + strings.Join(calls, "\n") +
		"\ngaps:\n" + strings.Join(gaps, "\n")
}
