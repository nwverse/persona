package kb

import (
	"fmt"
	"math"
	"sort"
	"testing"
	"time"
)

// Synthetic performance corpus for the tiered search path: a few hundred generic English files with a shared distinctive
// term, mixing derived project/topic pages and original chat day records. Used by the benchmarks and the P95
// budget test; all data is invented.

const tierPerfTerm = "perfterm"

func buildTierPerfEngine(t testing.TB) *Engine {
	t.Helper()
	e, dir := tierTestEngine(t)
	for i := 0; i < 24; i++ {
		tierWrite(t, dir, fmt.Sprintf("topics/topic-perf-%02d/summary.md", i),
			tierRepeatLine("derived topic perf digest", tierPerfTerm, 50))
	}
	for i := 0; i < 16; i++ {
		tierWrite(t, dir, fmt.Sprintf("projects/proj-perf-%02d/summary.md", i),
			tierRepeatLine("derived project perf summary", tierPerfTerm, 40))
		tierWrite(t, dir, fmt.Sprintf("projects/proj-perf-%02d/log.md", i),
			tierRepeatLine("derived project perf log", tierPerfTerm, 30))
	}
	for c := 0; c < 20; c++ {
		for d := 0; d < 12; d++ {
			date := time.Date(2026, 1, 1+d, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
			tierWrite(t, dir,
				fmt.Sprintf("chats/chat-perf-%02d/messages/%s.md", c, date),
				tierRepeatLine("original chat perf record", tierPerfTerm, 25))
		}
	}
	return e
}

func tierP95(d []time.Duration) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	idx := int(math.Ceil(0.95*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	return s[idx]
}

// TestSearchTieredP95Budget compares the new tiered path against the historical SearchRanked baseline on the same
// warm corpus and requires the new P95 to stay within 1.2x. The measured line is printed (not only t.Log) so the
// gate log carries the performance evidence.
func TestSearchTieredP95Budget(t *testing.T) {
	e := buildTierPerfEngine(t)
	const limit = 40
	for i := 0; i < 30; i++ { // warm the walk and text caches
		_ = e.SearchRanked(tierPerfTerm, true, limit)
		_ = e.SearchTiered(tierPerfTerm, true, limit, nil)
	}
	const n = 120
	oldD := make([]time.Duration, n)
	newD := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		start := time.Now()
		_ = e.SearchRanked(tierPerfTerm, true, limit)
		oldD[i] = time.Since(start)

		start = time.Now()
		rep := e.SearchTiered(tierPerfTerm, true, limit, nil)
		newD[i] = time.Since(start)
		if len(rep.Hits) == 0 {
			t.Fatal("tiered perf search returned no hits")
		}
	}
	oldP95, newP95 := tierP95(oldD), tierP95(newD)
	ratio := float64(newP95) / float64(oldP95)
	fmt.Printf("P95_REPORT path=tier-quota corpus=synthetic files~296 samples=%d old_p95=%s new_p95=%s ratio=%.3f budget=1.20\n",
		n, oldP95, newP95, ratio)
	t.Logf("P95 old=%s new=%s ratio=%.3f", oldP95, newP95, ratio)
	if newP95 > oldP95*12/10 {
		t.Fatalf("new tiered path P95 %s exceeds old baseline P95 %s * 1.2 (ratio %.3f)", newP95, oldP95, ratio)
	}
}

func BenchmarkSearchRankedBaseline(b *testing.B) {
	e := buildTierPerfEngine(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = e.SearchRanked(tierPerfTerm, true, 40)
	}
}

func BenchmarkSearchTieredP1(b *testing.B) {
	e := buildTierPerfEngine(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = e.SearchTiered(tierPerfTerm, true, 40, nil)
	}
}
