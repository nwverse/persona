package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BenchmarkSearchHybridOverflow measures searchHybrid on an indexed archive whose file count
// and total bytes exceed the v2 resident view budget (v2MaxFiles / v2MaxBytes), forcing
// selectView + scanOverflow to run against the .search/ index.
//
// Custom metrics reported per op:
//   - stat_checked/op: total os.Stat calls across selectView and scanOverflow
//   - files_read/op: disk/cache file reads executed in scanOverflow
//   - index_excluded/op: overflow files pruned by the .search/ index filter
func BenchmarkSearchHybridOverflow(b *testing.B) {
	cases := []struct {
		name        string
		query       string
		fillerFiles int
		noiseFiles  int
		residentHit bool
	}{
		{
			name:        "cjk_strict_resident_hit/overflow_2000",
			query:       "量子网关 灰度发布",
			fillerFiles: 280,
			noiseFiles:  1000, // 1000 noise meta.json + 1000 noise chat days in overflow
			residentHit: true,
		},
		{
			name:        "mixed_strict_resident_hit/overflow_2000",
			query:       "gateway 灰度发布",
			fillerFiles: 280,
			noiseFiles:  1000,
			residentHit: true,
		},
		{
			name:        "cjk_strict_overflow_hit_dynamic_tighten/overflow_2000",
			query:       "星云探针 版本发布",
			fillerFiles: 280,
			noiseFiles:  1000,
			residentHit: false,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			e, dir := tierTestEngine(b)
			_ = os.Remove(filepath.Join(dir, "README.md"))
			e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })

			if tc.residentHit {
				tierWrite(b, dir, "projects/alpha/summary.md", "# Alpha\n量子网关 gateway 灰度发布 已完成\n")
			}

			pad := strings.Repeat("ordinary baseline archive filler line without target terms\n", 280)
			baseDay := time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)
			for i := range tc.fillerFiles {
				day := baseDay.AddDate(0, 0, -i).Format(time.DateOnly)
				tierWrite(b, dir, fmt.Sprintf("chats/fill-%03d/messages/%s.md", i%16, day), pad)
			}

			if !tc.residentHit {
				firstOverflowDay := baseDay.AddDate(0, 0, -(tc.fillerFiles + 1)).Format(time.DateOnly)
				tierWrite(b, dir, fmt.Sprintf("chats/fill-000/messages/%s.md", firstOverflowDay),
					"里程碑: 星云探针 版本发布 顺利上线\n"+pad)
			}

			for i := range tc.noiseFiles {
				tierWrite(b, dir, fmt.Sprintf("chats/noise-%04d/meta.json", i),
					fmt.Sprintf(`{"id":"noise-%04d","name":"日常发布通知 %04d","kind":"group"}`+"\n", i, i))
				day := baseDay.AddDate(0, 0, -(tc.fillerFiles + 2 + i)).Format(time.DateOnly)
				tierWrite(b, dir, fmt.Sprintf("chats/noise-%04d/messages/%s.md", i%32, day),
					fmt.Sprintf("今天下午有一次常规发布同步 %04d\n", i))
			}

			tierWrite(b, dir, "chats/fill-000/messages/2020-01-01.md", "历史记录: 量子网关 gateway 灰度发布 方案评审\n")

			if err := ageFiles(dir, 2*time.Hour); err != nil {
				b.Fatal(err)
			}
			if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
				b.Fatal(err)
			}
			// Simulate large unwatched archive (matches production where inotify watch cap or read-only store applies).
			e.Store.search.replaceDirectory(nil)

			// Warm the resident v2 snapshot once.
			if _, _, _, _, _, _, _, _, _, err := e.SearchCoverageContextOutcome(context.Background(), tc.query, "", true, 20, nil); err != nil {
				b.Fatal(err)
			}
			// Keep disk reads observable without masking over-broad filter I/O behind findCache.
			e.SetFindCacheLimits(1, 1)

			var totalStat, totalRead, totalExcl int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				st := newSearchRunStats()
				ctx := contextWithSearchStats(context.Background(), st)
				rep := e.searchTieredCovered(ctx, nil, tc.query, "", true, 20, nil)
				if len(rep.Hits) == 0 {
					b.Fatalf("expected hits for %q", tc.query)
				}
				totalStat += st.statChecked.Load()
				totalRead += st.filesRead.Load()
				totalExcl += st.indexExcluded.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalStat)/float64(b.N), "stat_checked/op")
			b.ReportMetric(float64(totalRead)/float64(b.N), "files_read/op")
			b.ReportMetric(float64(totalExcl)/float64(b.N), "index_excluded/op")
		})
	}
}
