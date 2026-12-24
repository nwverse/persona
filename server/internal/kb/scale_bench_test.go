package kb

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

func hotPathKBSize(tb testing.TB) int {
	tb.Helper()
	scale := os.Getenv("PERSONA_HOT_PATH_SCALE")
	if scale == "" {
		scale = "large"
	}
	if scale != "large" && scale != "small" {
		tb.Fatalf("PERSONA_HOT_PATH_SCALE = %q, want large or small", scale)
	}
	n := 10000
	if scale == "small" {
		n = 1000
	}
	if raw := os.Getenv("PERSONA_KB_BENCH_ENTRIES"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("PERSONA_KB_BENCH_ENTRIES = %q, want an integer from 1 to 200000", raw)
		}
		n = v
	}
	return n
}

// newHotPathKBStore writes metadata-only English documents through the same Store API the manager uses. The cache is
// allowed to hold the whole fixture for the warm-cache benchmark; the cold benchmark uses a fresh Store with an empty
// cache, and DiskUse walks the files independently of that cache.
func newHotPathKBStore(tb testing.TB, n int) (*Store, string) {
	tb.Helper()
	dir := tb.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		tb.Fatal(err)
	}
	st.SetItemMetaCacheLimits(n, int64(n)*4096+64<<20)
	base := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		at := base.Add(time.Duration(i) * time.Minute)
		item := &Item{
			Kind:       KindDoc,
			ID:         fmt.Sprintf("scale-doc-%06d", i),
			Title:      fmt.Sprintf("Synthetic English design note %06d", i),
			Summary:    "Synthetic metadata-only document for a scale benchmark",
			At:         at,
			ModifiedAt: at,
		}
		if err := st.PutItem(item); err != nil {
			tb.Fatalf("write synthetic document %d: %v", i, err)
		}
	}
	return st, dir
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 32
	if testing.Short() {
		n = 8
	}
	st, dir := newHotPathKBStore(t, n)
	ctx := context.Background()
	cold := &Store{Dir: dir}
	items, err := cold.ItemsContext(ctx, KindDoc)
	if err != nil || len(items) != n {
		t.Fatalf("cold metadata scan returned %d documents, want %d: %v", len(items), n, err)
	}
	items, err = st.ItemsContext(ctx, KindDoc)
	if err != nil || len(items) != n {
		t.Fatalf("warm metadata scan returned %d documents, want %d: %v", len(items), n, err)
	}
	files, _, err := st.DiskUse(ctx)
	if err != nil || files == 0 {
		t.Fatalf("disk use files=%d: %v", files, err)
	}
	counts, err := (&Engine{Store: st}).EntryCounts(ctx)
	if err != nil || counts[KindDoc] != n {
		t.Fatalf("entry counts=%v, want %d documents: %v", counts, n, err)
	}
	if _, err := (&Engine{Store: st}).UpdateSearchIndex(ctx); err != nil {
		t.Fatalf("update search index: %v", err)
	}
}

func BenchmarkHotPathScaleKB(b *testing.B) {
	n := hotPathKBSize(b)
	st, dir := newHotPathKBStore(b, n)
	ctx := context.Background()

	b.Run("cold_metadata_scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			cold := &Store{Dir: dir}
			items, err := cold.ItemsContext(ctx, KindDoc)
			if err != nil || len(items) != n {
				b.Fatalf("cold scan returned %d documents, want %d: %v", len(items), n, err)
			}
		}
	})

	b.Run("warm_metadata_cache", func(b *testing.B) {
		if _, err := st.ItemsContext(ctx, KindDoc); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			items, err := st.ItemsContext(ctx, KindDoc)
			if err != nil || len(items) != n {
				b.Fatalf("warm scan returned %d documents, want %d: %v", len(items), n, err)
			}
		}
	})

	b.Run("disk_scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			files, _, err := st.DiskUse(ctx)
			if err != nil || files == 0 {
				b.Fatalf("disk use files=%d: %v", files, err)
			}
		}
	})

	b.Run("entry_counts", func(b *testing.B) {
		engine := &Engine{Store: st}
		if _, err := engine.EntryCounts(ctx); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			counts, err := engine.EntryCounts(ctx)
			if err != nil || counts[KindDoc] != n {
				b.Fatalf("entry counts=%v, want %d documents: %v", counts, n, err)
			}
		}
	})

	b.Run("search_index_unchanged", func(b *testing.B) {
		engine := &Engine{Store: st}
		if _, err := engine.UpdateSearchIndex(ctx); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := engine.UpdateSearchIndex(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
}
