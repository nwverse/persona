package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

// buildHybridOverflowFixture constructs an indexed archive that exceeds v2MaxBytes
// so searchHybrid exercises both the resident view and scanOverflow.
//
// Layout:
//   - residentStrict: small high-priority project summary matching the strict query ("量子网关 灰度发布").
//   - fillerFiles: recent chat days filling the 4 MiB v2 view budget.
//   - overflowNoise: non-day chat meta.json + old chat days containing only a single common CJK bigram ("发布")
//     from the relaxed OR fallback, which must NOT be read from disk once the strict stage matches.
//   - overflowStrict: one old overflow chat day that also matches the strict query, verifying recall.
func buildHybridOverflowFixture(tb testing.TB, fillerFiles, noiseFiles int) (*Engine, string, string) {
	tb.Helper()
	e, dir := tierTestEngine(tb)
	_ = os.Remove(filepath.Join(dir, "README.md"))
	e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })

	// High-priority resident file that hits stage 0 strict AND ("量子网关 灰度发布").
	tierWrite(tb, dir, "projects/alpha/summary.md", "# Alpha\n量子网关 灰度发布 已完成\n")

	// Fill the 4 MiB v2 view budget using recent chat days (~16 KiB each, ~270 files exceed 4 MiB)
	// so older chat days and remaining docs/meta files spill into overflow.
	pad := strings.Repeat("ordinary baseline archive filler line without target terms\n", 280)
	baseDay := time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)
	for i := range fillerFiles {
		day := baseDay.AddDate(0, 0, -i).Format(time.DateOnly)
		tierWrite(tb, dir, fmt.Sprintf("chats/fill-%03d/messages/%s.md", i%16, day), pad)
	}

	// Overflow non-day files and old chat days containing only the common CJK bigram "发布"
	// (part of relaxed OR expansion for "量子网关 灰度发布", never matching strict AND).
	for i := range noiseFiles {
		tierWrite(tb, dir, fmt.Sprintf("chats/noise-%04d/meta.json", i),
			fmt.Sprintf(`{"id":"noise-%04d","name":"日常发布通知 %04d","kind":"group"}`+"\n", i, i))
		day := baseDay.AddDate(0, 0, -(fillerFiles + 1 + i)).Format(time.DateOnly)
		tierWrite(tb, dir, fmt.Sprintf("chats/noise-%04d/messages/%s.md", i%32, day),
			fmt.Sprintf("今天下午有一次常规发布同步 %04d\n", i))
	}

	// One old overflow day that genuinely matches the strict query.
	overflowHitRel := "chats/fill-000/messages/2020-01-01.md"
	tierWrite(tb, dir, overflowHitRel, "历史记录: 量子网关 灰度发布 方案评审\n")

	if err := ageFiles(dir, 2*time.Hour); err != nil {
		tb.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		tb.Fatal(err)
	}
	// Force the non-watched directory path (large archives where inotify watch budget is exceeded
	// or read-only/unwatched stores), which is where selectView + scanOverflow stat amplification occurs.
	e.Store.search.replaceDirectory(nil)
	return e, dir, overflowHitRel
}

func TestSearchHybridOverflowStrictTightensFilterAndAvoidsDoubleStat(t *testing.T) {
	const fillerFiles = 280 // ~4.5 MiB -> exhausts v2MaxBytes (4 MiB)
	const noiseFiles = 300  // 300 noise meta.json + 300 noise chat days in overflow
	e, _, overflowHitRel := buildHybridOverflowFixture(t, fillerFiles, noiseFiles)

	// Warm the hybrid v2 snapshot first, then inspect a warm query's stats.
	if _, _, _, _, _, _, _, _, _, err := e.SearchCoverageContextOutcome(context.Background(), "量子网关 灰度发布", "", true, 20, nil); err != nil {
		t.Fatal(err)
	}

	e.SetFindCacheLimits(1, 1) // force disk reads to observe every non-excluded file read clearly
	logs := stage1Logs(e)
	text, _, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), "量子网关 灰度发布", "", true, 20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason != kbwire.SearchStopComplete && reason != kbwire.SearchStopResultLimit {
		t.Fatalf("unexpected stop: reason=%s", reason)
	}
	if !strings.Contains(text, "projects/alpha/summary.md") || !strings.Contains(text, overflowHitRel) {
		t.Fatalf("missing expected strict hits:\n%s", text)
	}

	line := stage1LogText(logs)
	filesTotal := slowField(t, line, "files_total")
	statChecked := slowField(t, line, "stat_checked")
	filesRead := slowField(t, line, "files_read")
	indexExcluded := slowField(t, line, "index_excluded")
	t.Logf("observed stats: files_total=%d stat_checked=%d files_read=%d index_excluded=%d",
		filesTotal, statChecked, filesRead, indexExcluded)

	// 1. No double-stat amplification: total stats must not exceed files_total (+ small slack for reading the 1 overflow hit).
	if statChecked > filesTotal+4 {
		t.Fatalf("double stat amplification: stat_checked=%d > files_total=%d+4\n%s", statChecked, filesTotal, line)
	}
	// 2. Strict hit in memory must tighten scanOverflow index filter so the 600 single-bigram noise files are excluded, not read.
	if filesRead > 10 {
		t.Fatalf("over-broad scanOverflow filter read too many noise files: files_read=%d (want <= 10)\n%s", filesRead, line)
	}
	if indexExcluded < noiseFiles*2-10 {
		t.Fatalf("expected index to exclude noise overflow files: index_excluded=%d (want >= %d)\n%s", indexExcluded, noiseFiles*2-10, line)
	}
}

// TestSearchHybridOverflowDynamicStageTightening verifies that when the resident view has NO strict hit
// (so scanOverflow begins with multiple stages including fallbackRelaxedOR), as soon as an early overflow
// file matches stage 0 strict AND and truncates p.stages, the multi-stage searchFilter tightens in-flight
// and excludes all remaining overflow files that only contain relaxed OR bigrams.
func TestSearchHybridOverflowDynamicStageTightening(t *testing.T) {
	e, dir := tierTestEngine(t)
	_ = os.Remove(filepath.Join(dir, "README.md"))
	e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })

	// Resident files have NO hit for "星云探针 版本发布" (nor any of its terms).
	pad := strings.Repeat("ordinary filler line without target tokens\n", 280)
	baseDay := time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)
	const fillerFiles = 275
	for i := range fillerFiles {
		day := baseDay.AddDate(0, 0, -i).Format(time.DateOnly)
		tierWrite(t, dir, fmt.Sprintf("chats/fill-%02d/messages/%s.md", i%8, day), pad)
	}

	// First overflow day (newest among overflow days) matches strict AND ("星云探针 版本发布").
	// Make it large enough (>remaining bytes, or placed after an earlier day that sets olderDays)
	// so it is guaranteed to spill into overflow rather than fitting in remaining v2MaxBytes.
	firstOverflowDay := baseDay.AddDate(0, 0, -(fillerFiles + 1)).Format(time.DateOnly)
	strictOverflowRel := fmt.Sprintf("chats/fill-00/messages/%s.md", firstOverflowDay)
	tierWrite(t, dir, strictOverflowRel, "里程碑: 星云探针 版本发布 顺利上线\n"+pad)

	// Hundreds of older overflow days contain only the relaxed OR bigram "发布".
	const noiseDays = 250
	for i := range noiseDays {
		day := baseDay.AddDate(0, 0, -(fillerFiles + 2 + i)).Format(time.DateOnly)
		tierWrite(t, dir, fmt.Sprintf("chats/noise-%02d/messages/%s.md", i%8, day),
			fmt.Sprintf("例行发布记录 %04d\n", i))
	}

	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Store.search.replaceDirectory(nil)

	// Warm resident view once, and assert strictOverflowRel is NOT in the resident v2 snapshot.
	if _, _, _, _, _, _, _, _, _, err := e.SearchCoverageContextOutcome(context.Background(), "星云探针 版本发布", "", true, 10, nil); err != nil {
		t.Fatal(err)
	}
	if snap := e.Store.search.hybrid.slots[0]; snap == nil {
		t.Fatal("expected published hybrid snapshot")
	} else {
		for _, f := range snap.files {
			if f.rel == strictOverflowRel {
				t.Fatalf("fixture error: %s was admitted to resident view instead of overflow", strictOverflowRel)
			}
		}
	}

	e.SetFindCacheLimits(1, 1)
	logs := stage1Logs(e)
	text, _, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), "星云探针 版本发布", "", true, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason != kbwire.SearchStopComplete || !strings.Contains(text, strictOverflowRel) {
		t.Fatalf("expected strict overflow hit %s, reason=%s text=%q", strictOverflowRel, reason, text)
	}
	line := stage1LogText(logs)
	filesRead := slowField(t, line, "files_read")
	indexExcluded := slowField(t, line, "index_excluded")
	t.Logf("dynamic tightening stats: files_read=%d index_excluded=%d", filesRead, indexExcluded)

	// strictOverflowRel itself must be read from disk (files_read >= 1), and once it matches in
	// the first scan group (<= scanWorkers files), tightening must exclude almost all remaining
	// noiseDays instead of reading all 250 single-bigram files.
	if filesRead < 1 || filesRead > 32 {
		t.Fatalf("unexpected files_read=%d (want in [1, 32]):\n%s", filesRead, line)
	}
	if indexExcluded < noiseDays-32 {
		t.Fatalf("expected dynamic tightening to exclude noise days: index_excluded=%d (want >= %d)\n%s", indexExcluded, noiseDays-32, line)
	}
}

// TestSearchHybridOverflowFileCountCapStopsSelectViewStat verifies that when the archive exceeds
// v2MaxFiles (4096) small files, selectView stops stat'ing after filling v2MaxFiles instead of
// stat'ing all remaining files twice.
func TestSearchHybridOverflowFileCountCapStopsSelectViewStat(t *testing.T) {
	if testing.Short() {
		t.Skip("creates >4096 files")
	}
	e, dir := tierTestEngine(t)
	_ = os.Remove(filepath.Join(dir, "README.md"))
	e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })

	const totalDocs = v2MaxFiles + 600
	tierWrite(t, dir, "projects/p0/summary.md", "量子网关 灰度发布\n")
	for i := range totalDocs {
		tierWrite(t, dir, fmt.Sprintf("docs/d-%05d.md", i), fmt.Sprintf("常规发布备忘 %05d\n", i))
	}
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Store.search.replaceDirectory(nil)

	// Warm v2 snapshot.
	if _, _, _, _, _, _, _, _, _, err := e.SearchCoverageContextOutcome(context.Background(), "量子网关 灰度发布", "", true, 10, nil); err != nil {
		t.Fatal(err)
	}

	e.SetFindCacheLimits(1, 1)
	logs := stage1Logs(e)
	text, _, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), "量子网关 灰度发布", "", true, 10, nil)
	if err != nil || reason != kbwire.SearchStopComplete || !strings.Contains(text, "projects/p0/summary.md") {
		t.Fatalf("unexpected result: reason=%s err=%v text=%q", reason, err, text)
	}
	line := stage1LogText(logs)
	filesTotal := slowField(t, line, "files_total")
	statChecked := slowField(t, line, "stat_checked")
	filesRead := slowField(t, line, "files_read")
	t.Logf("file-cap stats: files_total=%d stat_checked=%d files_read=%d", filesTotal, statChecked, filesRead)

	// Each file should be stat'd at most once across selectView + scanOverflow.
	if statChecked > filesTotal+4 {
		t.Fatalf("stat_checked=%d > files_total=%d+4 (double stat not eliminated)\n%s", statChecked, filesTotal, line)
	}
	if filesRead != 0 {
		t.Fatalf("expected 0 overflow disk reads when resident hit already satisfied strict query, got files_read=%d\n%s", filesRead, line)
	}
}

// TestSearchHybridOverflowVisibilityRedactionZeroLeak verifies that with skipPath set on an
// overflow archive, denied files never leak into hits, coverage, or redacted slow-log counts.
func TestSearchHybridOverflowVisibilityRedactionZeroLeak(t *testing.T) {
	e, _, overflowHitRel := buildHybridOverflowFixture(t, 275, 40)

	var deniedCalls atomic.Int64
	skip := func(rel string) bool {
		if rel == overflowHitRel {
			deniedCalls.Add(1)
			return true
		}
		return false
	}

	logs := stage1Logs(e)
	text, total, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), "量子网关 灰度发布", "", true, 20, skip)
	if err != nil || reason != kbwire.SearchStopComplete {
		t.Fatalf("search failed: reason=%s err=%v", reason, err)
	}
	if strings.Contains(text, overflowHitRel) || total != 1 {
		t.Fatalf("hidden overflow file leaked: total=%d text=%q", total, text)
	}
	line := stage1LogText(logs)
	for _, field := range []string{"files_total", "index_excluded"} {
		if got := slowField(t, line, field); got != 0 {
			t.Fatalf("redacted field %s = %d, want 0:\n%s", field, got, line)
		}
	}
	if deniedCalls.Load() == 0 {
		t.Fatal("expected skipPath to be evaluated for the non-excluded overflow candidate")
	}
}

// TestSearchHybridOverflowMissingFileInterrupts verifies PR #51153's completeness contract:
// a file enumerated in the archive that disappears before stat/read must mark the search
// incomplete and return ErrSearchIncomplete, both for resident-selected files and for
// unstat'd overflow tail files.
func TestSearchHybridOverflowMissingFileInterrupts(t *testing.T) {
	t.Run("missing_overflow_day", func(t *testing.T) {
		e, dir, overflowHitRel := buildHybridOverflowFixture(t, 275, 40)

		// Populate the ranked walk cache so the next search enumerates the cached order without
		// noticing the removal until selectView/scanOverflow stats or reads the file.
		_ = e.rankedFiles("", true)

		// Remove the strict-matching overflow file AND reset its parent directory's mtime back so
		// currentRankedLocked reuses the cached directory listing, simulating a concurrent removal
		// between enumeration and stat/read.
		target := filepath.Join(dir, overflowHitRel)
		parent := filepath.Dir(target)
		parentInfo, err := os.Stat(parent)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(parent, parentInfo.ModTime(), parentInfo.ModTime()); err != nil {
			t.Fatal(err)
		}

		text, total, hitCount, ids, truncated, alias, partial, reason, _, err := e.SearchCoverageContextOutcome(
			context.Background(), "量子网关 灰度发布", "", true, 20, nil)
		if !errors.Is(err, ErrSearchIncomplete) || reason != kbwire.SearchStopIncomplete || text != "" || total != 0 || hitCount != 0 || len(ids) != 0 || truncated || alias || partial {
			t.Fatalf("missing overflow day did not interrupt search: text=%q total=%d hits=%d reason=%s err=%v",
				text, total, hitCount, reason, err)
		}
	})

	t.Run("missing_unstatd_overflow_non_day", func(t *testing.T) {
		if testing.Short() {
			t.Skip("creates >4096 files")
		}
		e, dir := tierTestEngine(t)
		_ = os.Remove(filepath.Join(dir, "README.md"))
		e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
		tierWrite(t, dir, "projects/p0/summary.md", "量子网关 灰度发布\n")
		const totalDocs = v2MaxFiles + 128
		for i := range totalDocs {
			tierWrite(t, dir, fmt.Sprintf("docs/d-%05d.md", i), fmt.Sprintf("常规发布备忘 %05d\n", i))
		}
		if err := ageFiles(dir, 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.Store.search.replaceDirectory(nil)
		_ = e.rankedFiles("", true)

		// Remove the very last file (past v2MaxFiles, so selectView skips stat'ing it) and
		// restore its parent dir mtime to simulate concurrent removal after walk enumeration.
		target := filepath.Join(dir, fmt.Sprintf("docs/d-%05d.md", totalDocs-1))
		parent := filepath.Dir(target)
		parentInfo, err := os.Stat(parent)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(parent, parentInfo.ModTime(), parentInfo.ModTime()); err != nil {
			t.Fatal(err)
		}

		text, total, hitCount, ids, truncated, alias, partial, reason, _, err := e.SearchCoverageContextOutcome(
			context.Background(), "量子网关 灰度发布", "", true, 20, nil)
		if !errors.Is(err, ErrSearchIncomplete) || reason != kbwire.SearchStopIncomplete || text != "" || total != 0 || hitCount != 0 || len(ids) != 0 || truncated || alias || partial {
			t.Fatalf("missing unstat'd overflow non-day file did not interrupt search: text=%q total=%d hits=%d reason=%s err=%v",
				text, total, hitCount, reason, err)
		}
	})

	// Regression test for PR #52613 review finding: when an older overflow chat day was skipped
	// by selectView stat batching (olderDays=true) AND subsequently pruned by dayCanRank/skipDate
	// because an earlier overflow day already filled the chat bucket (limit=1, no coverage),
	// a concurrent deletion hidden behind the cached directory listing must still trigger
	// ErrSearchIncomplete — while a hidden (skipPath-denied) deleted day must NOT interrupt.
	t.Run("missing_pruned_overflow_day_under_full_bucket", func(t *testing.T) {
		e, dir, _ := buildHybridOverflowFixture(t, 275, 40)

		// Add a newer overflow chat day that strictly matches the query so limit=1 saturates
		// the chat bucket before older overflow days are reached (making dayCanRank return false).
		baseDay := time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC)
		pad := strings.Repeat("ordinary baseline archive filler line without target terms\n", 280)
		winnerDay := baseDay.AddDate(0, 0, -276).Format(time.DateOnly)
		winnerRel := fmt.Sprintf("chats/fill-000/messages/%s.md", winnerDay)
		tierWrite(t, dir, winnerRel, "最新溢出命中: 量子网关 灰度发布\n"+pad)

		// Add two much older overflow days (guaranteed past olderDays and rejected by dayCanRank/skipDate).
		prunedVisibleRel := "chats/fill-001/messages/2018-01-01.md"
		prunedHiddenRel := "chats/fill-002/messages/2018-01-01.md"
		tierWrite(t, dir, prunedVisibleRel, "普通历史记录无命中词\n")
		tierWrite(t, dir, prunedHiddenRel, "隐藏历史记录无命中词\n")
		if err := ageFiles(dir, 2*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.Store.search.replaceDirectory(nil)

		// Warm cached ranked order and verify prunedVisibleRel is NOT in the resident v2 snapshot.
		if _, _, _, err := e.SearchTieredResultsContextOutcome(context.Background(), "量子网关 灰度发布", KindChat, true, 1, nil); err != nil {
			t.Fatal(err)
		}
		if snap := e.Store.search.hybrid.slots[0]; snap != nil {
			for _, f := range snap.files {
				if f.rel == prunedVisibleRel || f.rel == prunedHiddenRel {
					t.Fatalf("fixture error: %s admitted to resident view", f.rel)
				}
			}
		}

		// Delete prunedHiddenRel while preserving parent dir mtime -> must NOT fail when skipPath denies it.
		hideRemoved := func(rel string) {
			t.Helper()
			target := filepath.Join(dir, rel)
			parent := filepath.Dir(target)
			info, err := os.Stat(parent)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(parent, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		hideRemoved(prunedHiddenRel)
		denyHidden := func(rel string) bool { return rel == prunedHiddenRel }
		res, reason, _, err := e.SearchTieredResultsContextOutcome(context.Background(), "量子网关 灰度发布", KindChat, true, 1, denyHidden)
		if err != nil || (reason != kbwire.SearchStopComplete && reason != kbwire.SearchStopResultLimit) || len(res) == 0 {
			t.Fatalf("missing hidden pruned day must not interrupt: res=%+v reason=%s err=%v", res, reason, err)
		}

		// Now delete prunedVisibleRel (same date, hits dayCanRank/skipDate) while preserving parent dir mtime -> MUST interrupt.
		hideRemoved(prunedVisibleRel)
		res, reason, _, err = e.SearchTieredResultsContextOutcome(context.Background(), "量子网关 灰度发布", KindChat, true, 1, denyHidden)
		if !errors.Is(err, ErrSearchIncomplete) || reason != kbwire.SearchStopIncomplete || res != nil {
			t.Fatalf("missing visible pruned overflow day did not interrupt: res=%+v reason=%s err=%v", res, reason, err)
		}
	})
}

// TestSearchPlanFilterTighteningRapid compares tiered search with the exact multi-stage index
// filter (and dynamic stage tightening) against exhaustiveReference across randomized corpora,
// queries (ASCII, CJK, mixed-script, multi-word, single-char, code IDs), dirty edits, and skipPath.
func TestSearchPlanFilterTighteningRapid(t *testing.T) {
	vocab := []string{
		"harbor", "beacon", "quartz", "ledger", "v2_gateway", "api/v2/auth",
		"量子", "网关", "灰度", "发布", "巡检", "复盘", "周报", "进展", "的",
		"iOS卡顿", "CamelToken", "alpha", "beta", "gamma",
	}

	rapid.Check(t, func(rt *rapid.T) {
		e, dir := boundEngine(t)
		nDocs := rapid.IntRange(4, 14).Draw(rt, "nDocs")
		nChats := rapid.IntRange(2, 6).Draw(rt, "nChats")
		nProjects := rapid.IntRange(1, 3).Draw(rt, "nProjects")

		makeLines := func(label string) string {
			nLines := rapid.IntRange(1, 5).Draw(rt, label+"_lines")
			var sb strings.Builder
			for l := range nLines {
				nWords := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("%s_w_%d", label, l))
				for w := range nWords {
					if w > 0 {
						sb.WriteByte(' ')
					}
					sb.WriteString(rapid.SampledFrom(vocab).Draw(rt, fmt.Sprintf("%s_t_%d_%d", label, l, w)))
				}
				sb.WriteByte('\n')
			}
			return sb.String()
		}

		baseTime := boundNow.Add(-24 * time.Hour)
		var allRels []string
		for i := range nProjects {
			rel := fmt.Sprintf("projects/p-%d/summary.md", i)
			writeStamped(t, dir, rel, makeLines(fmt.Sprintf("proj_%d", i)), baseTime.Add(-time.Duration(i)*time.Hour))
			allRels = append(allRels, rel)
		}
		for i := range nDocs {
			rel := fmt.Sprintf("docs/doc-%02d.md", i)
			writeStamped(t, dir, rel, makeLines(fmt.Sprintf("doc_%d", i)), baseTime.Add(-time.Duration(i+1)*time.Hour))
			allRels = append(allRels, rel)
		}
		for i := range nChats {
			day := boundNow.AddDate(0, 0, -(i + 1)).Format(time.DateOnly)
			rel := fmt.Sprintf("chats/c-%d/messages/%s.md", i%3, day)
			writeStamped(t, dir, rel, makeLines(fmt.Sprintf("chat_%d", i)), baseTime.Add(-time.Duration(i+2)*time.Hour))
			allRels = append(allRels, rel)
		}

		// Index the corpus, then optionally dirty one file without re-indexing.
		if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
			t.Fatal(err)
		}
		if rapid.Bool().Draw(rt, "dirtyEdit") && len(allRels) > 0 {
			dirtyRel := rapid.SampledFrom(allRels).Draw(rt, "dirtyRel")
			writeStamped(t, dir, dirtyRel, makeLines("dirty_body"), baseTime.Add(30*time.Minute))
		}
		if rapid.Bool().Draw(rt, "dropWatch") {
			e.Store.search.replaceDirectory(nil)
		}

		// Optional visibility filter.
		var deny func(string) bool
		if rapid.Bool().Draw(rt, "useSkipPath") && len(allRels) > 0 {
			blocked := rapid.SampledFrom(allRels).Draw(rt, "blockedRel")
			deny = func(rel string) bool { return rel == blocked }
		}

		// Build a query of 1 to 3 terms drawn from vocab (covering ASCII, CJK, mixed, code ID, single-char).
		qTerms := rapid.IntRange(1, 3).Draw(rt, "qTerms")
		parts := make([]string, qTerms)
		for i := range qTerms {
			parts[i] = rapid.SampledFrom(vocab).Draw(rt, fmt.Sprintf("q_%d", i))
		}
		query := strings.Join(parts, " ")
		limit := rapid.SampledFrom([]int{1, 5, 20}).Draw(rt, "limit")
		scope := boundScope{name: "rapid", deny: deny}

		// 1. Streaming multi-stage path (skipExtraDirs=true forces streaming path in searchTieredOnce).
		covRef := &searchCoverage{maxCount: 200, ids: []string{}}
		covGot := &searchCoverage{maxCount: 200, ids: []string{}}
		want := exhaustiveReference(e, query, limit, covRef, scope)
		got := e.searchTieredCoveredWithScrub(context.Background(), covGot, query, "", true, limit, deny, nil, true)
		if !reflect.DeepEqual(want, got) {
			rt.Fatalf("streaming parity mismatch for query=%q limit=%d:\nwant=%+v\ngot =%+v", query, limit, want, got)
		}
		if covRef.total != covGot.total || !slices.Equal(covRef.ids, covGot.ids) {
			rt.Fatalf("streaming coverage mismatch for query=%q: want=(%d,%v) got=(%d,%v)",
				query, covRef.total, covRef.ids, covGot.total, covGot.ids)
		}

		// 2. Hybrid path parity: compare indexed searchHybrid (with tightened scanOverflow filter +
		//    batched selectView) against unindexed searchHybrid on the exact same corpus & query.
		//    Using an unindexed read-only engine over the same dir verifies the index filter and
		//    selectView batching produce identical hits, ordering, fallback mode, and coverage.
		if deny != nil {
			for _, h := range got.Hits {
				if deny(h.Path) {
					rt.Fatalf("visibility leak in streaming hits: %s", h.Path)
				}
			}
		}

		eNoIndex := &Engine{Store: &Store{Dir: dir}}
		eNoIndex.SetClock(func() time.Time { return boundNow })
		// Spoil index on eNoIndex so it runs searchHybrid without any .search/ pruning.
		eNoIndex.Store.search.broken.Store(true)

		covHybridRef := &searchCoverage{maxCount: 200, ids: []string{}}
		covHybridGot := &searchCoverage{maxCount: 200, ids: []string{}}
		wantHybrid := eNoIndex.searchTieredCovered(context.Background(), covHybridRef, query, "", true, limit, deny)
		gotHybrid := e.searchTieredCovered(context.Background(), covHybridGot, query, "", true, limit, deny)
		if !reflect.DeepEqual(wantHybrid, gotHybrid) {
			rt.Fatalf("hybrid indexed vs unindexed mismatch for query=%q limit=%d:\nwant=%+v\ngot =%+v", query, limit, wantHybrid, gotHybrid)
		}
		if covHybridRef.total != covHybridGot.total || !slices.Equal(covHybridRef.ids, covHybridGot.ids) {
			rt.Fatalf("hybrid coverage mismatch for query=%q: want=(%d,%v) got=(%d,%v)",
				query, covHybridRef.total, covHybridRef.ids, covHybridGot.total, covHybridGot.ids)
		}
		if deny != nil {
			for _, h := range gotHybrid.Hits {
				if deny(h.Path) {
					rt.Fatalf("visibility leak in hybrid hits: %s", h.Path)
				}
			}
		}
	})
}

// TestSearchHybridOverflowRapidParity specifically forces v2 overflow (>v2MaxBytes) under rapid
// fuzzing so selectView batching, overflowStats reuse, and scanOverflow stage filtering are
// tested against an unindexed hybrid reference across randomized CJK/ASCII/mixed queries.
func TestSearchHybridOverflowRapidParity(t *testing.T) {
	// Build a shared base archive exceeding v2MaxBytes once, then fuzz queries, dirty edits,
	// visibility filters, and limits on top of it.
	e, dir, _ := buildHybridOverflowFixture(t, 270, 60)
	// Add a few diverse overflow files exercising proximity, relaxed OR, and mixed-script.
	tierWrite(t, dir, "chats/fill-001/messages/2021-02-01.md", "量子网关 架构讨论\n隔行提及 灰度发布\n")
	tierWrite(t, dir, "docs/overflow-mixed.md", "iOS卡顿 排查记录 api/v2/auth\n")
	tierWrite(t, dir, "docs/overflow-cjk.md", "复盘会议 讨论 系统稳定性 与 监控告警\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Store.search.replaceDirectory(nil)

	eNoIndex := &Engine{Store: &Store{Dir: dir}}
	eNoIndex.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
	eNoIndex.Store.search.broken.Store(true)

	queries := []string{
		"量子网关 灰度发布",
		"量子网关 隔行提及",
		"灰度发布 不存在词",
		"iOS卡顿 api/v2/auth",
		"系统稳定性 监控告警",
		"日常发布通知",
		"常规发布 不存在",
		"发",
		"v2_missing_strict 灰度发布",
	}

	rapid.Check(t, func(rt *rapid.T) {
		query := rapid.SampledFrom(queries).Draw(rt, "query")
		limit := rapid.SampledFrom([]int{1, 5, 20}).Draw(rt, "limit")
		messages := rapid.Bool().Draw(rt, "messages")
		var deny func(string) bool
		if rapid.Bool().Draw(rt, "hideSome") {
			deny = func(rel string) bool {
				return strings.Contains(rel, "noise-000") || rel == "projects/alpha/summary.md"
			}
		}

		covRef := &searchCoverage{maxCount: 200, ids: []string{}}
		covGot := &searchCoverage{maxCount: 200, ids: []string{}}
		want := eNoIndex.searchTieredCovered(context.Background(), covRef, query, "", messages, limit, deny)
		got := e.searchTieredCovered(context.Background(), covGot, query, "", messages, limit, deny)
		if !reflect.DeepEqual(want, got) {
			rt.Fatalf("overflow hybrid parity mismatch query=%q limit=%d messages=%v:\nwant=%+v\ngot =%+v",
				query, limit, messages, want, got)
		}
		if covRef.total != covGot.total || !slices.Equal(covRef.ids, covGot.ids) {
			rt.Fatalf("overflow hybrid coverage mismatch query=%q: want=(%d,%v) got=(%d,%v)",
				query, covRef.total, covRef.ids, covGot.total, covGot.ids)
		}
	})
}

// TestSearchPlanFilterMultiWordAliasAndIndexLog verifies that:
//  1. Multi-word lexicon aliases (containing whitespace) are split into word clauses so
//     aliasGroups filtering in both segment bitsets and incremental snap.log never falsely excludes matches.
//  2. Multi-stage filter skip and tighten work identically on snap.log entries (unmerged incremental updates).
func TestSearchPlanFilterMultiWordAliasAndIndexLog(t *testing.T) {
	e, dir := tierTestEngine(t)
	_ = os.Remove(filepath.Join(dir, "README.md"))
	e.SetClock(func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) })
	e.AliasExpand = true
	writeTestLexicon(t, e, `{"version":1,"equivalents":[["k8s","kube cluster"],["deploy","rollout"]]}`)

	// Lower logFiles threshold locally so the first pass builds a segment and the small second
	// pass stays in snap.log, exercising both segment bitset and snap.log multi-stage paths.
	oldSizes := indexSizes
	indexSizes.logFiles = 8
	t.Cleanup(func() { indexSizes = oldSizes })

	for i := range 12 {
		tierWrite(t, dir, fmt.Sprintf("docs/seg-fill-%03d.md", i), fmt.Sprintf("ordinary baseline note %03d\n", i))
	}
	tierWrite(t, dir, "docs/seg-match.md", "kube cluster rollout succeeded\n")
	tierWrite(t, dir, "docs/seg-noise.md", "ordinary release notes without match\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Incremental additions (2 files < logFiles=8) -> indexed into snap.log (unmerged).
	// Age only the newly written files (leaving already-indexed segment files' mtimes untouched)
	// so UpdateSearchIndex appends just these two files to snap.log without triggering a full merge.
	oldTime := time.Now().Add(-2 * time.Hour)
	for rel, body := range map[string]string{
		"docs/log-match.md": "kube cluster deploy pipeline ready\n",
		"docs/log-noise.md": "unrelated daily log entry\n",
	} {
		tierWrite(t, dir, rel, body)
		if err := os.Chtimes(filepath.Join(dir, rel), oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap := e.Store.search.current()
	if snap == nil || len(snap.segs) == 0 || snap.log["docs/log-match.md"] == nil {
		t.Fatalf("expected both segment and snap.log entries, got segs=%d log=%v", len(snap.segs), snap.log)
	}

	// Compare indexed search against exhaustiveReference across single- and multi-word alias queries.
	for _, query := range []string{"k8s deploy", "k8s", "k8s nonexistent"} {
		covRef := &searchCoverage{maxCount: 100, ids: []string{}}
		covGot := &searchCoverage{maxCount: 100, ids: []string{}}
		want := exhaustiveReference(e, query, 20, covRef, boundScope{name: "alias"})
		got := e.searchTieredCoveredWithScrub(context.Background(), covGot, query, "", true, 20, nil, nil, true)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("alias parity mismatch for %q:\nwant=%+v\ngot =%+v", query, want, got)
		}
		if covRef.total != covGot.total || !slices.Equal(covRef.ids, covGot.ids) {
			t.Fatalf("alias coverage mismatch for %q: want=(%d,%v) got=(%d,%v)", query, covRef.total, covRef.ids, covGot.total, covGot.ids)
		}
		if query == "k8s deploy" && len(got.Hits) != 2 {
			t.Fatalf("expected both segment and log multi-word alias matches for %q, got %+v", query, got.Hits)
		}
	}

	// Direct check of searchFilter.tighten on snap.log entries.
	base := tieredScan{engine: e, ctx: context.Background(), now: e.now(), zone: e.Store.Zone(), limit: 10}
	plan := base.plan(searchReport{Query: "量子网关 灰度发布", Words: words("量子网关 灰度发布")}, nil)
	for rel, body := range map[string]string{
		"docs/log-relaxed-only.md": "今天只有常规发布记录\n",
		"docs/log-strict.md":       "量子网关 灰度发布 记录\n",
	} {
		tierWrite(t, dir, rel, body)
		if err := os.Chtimes(filepath.Join(dir, rel), oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	snap = e.Store.search.current()
	if snap == nil || snap.log["docs/log-relaxed-only.md"] == nil || snap.log["docs/log-strict.md"] == nil {
		t.Fatalf("expected tighten test files in snap.log, got log=%v", snap.log)
	}
	f := e.searchFilterPlanContext(context.Background(), plan.stages)
	if f == nil || len(f.stages) < 2 {
		t.Fatalf("expected multi-stage filter, got %+v", f)
	}
	stRelaxed := statFile(filepath.Join(dir, "docs/log-relaxed-only.md"))
	stStrict := statFile(filepath.Join(dir, "docs/log-strict.md"))
	if f.skip("docs/log-relaxed-only.md", stRelaxed) {
		t.Fatal("before tighten, relaxed-only log file should not be skipped")
	}
	f.tighten(1)
	if !f.skip("docs/log-relaxed-only.md", stRelaxed) {
		t.Fatal("after tighten(1), relaxed-only log file must be skipped")
	}
	if f.skip("docs/log-strict.md", stStrict) {
		t.Fatal("after tighten(1), strict-matching log file must not be skipped")
	}
}

// TestSearchHybridOverflowHandoffAndConcurrentRace exercises:
//  1. Plain streaming query promotion through searchHandoff.remember() with overflow > v2MaxBytes
//     and a skipPath predicate (verifying hidden overflow files never leak into h.disk or results).
//  2. Concurrent readers sharing the same Engine and v2Snapshot under -race while overflow scans
//     and dynamic filter tightening run concurrently.
func TestSearchHybridOverflowHandoffAndConcurrentRace(t *testing.T) {
	e, dir, _ := buildHybridOverflowFixture(t, 275, 40)
	// Add a plain single-word alias declaration in resident summary and a target in overflow.
	tierWrite(t, dir, "projects/beta/summary.md", "Helios aka Solis\n")
	hiddenOverflow := "chats/fill-000/messages/2019-06-01.md"
	visibleOverflow := "chats/fill-001/messages/2019-06-02.md"
	tierWrite(t, dir, hiddenOverflow, "Solis secret overflow note\n")
	tierWrite(t, dir, visibleOverflow, "Solis public overflow note\n")
	if err := ageFiles(dir, 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Store.search.replaceDirectory(nil)

	deny := func(rel string) bool { return rel == hiddenOverflow }
	rep := e.searchTiered("Helios", true, 10, deny)
	for _, h := range rep.Hits {
		if h.Path == hiddenOverflow {
			t.Fatalf("handoff promotion leaked hidden overflow path: %+v", h)
		}
	}

	// Concurrent multi-query race stress over the shared v2Snapshot and multi-stage filters.
	queries := []string{"量子网关 灰度发布", "日常发布通知 灰度发布", "Helios", "星云探针 版本发布"}
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Go(func() {
			q := queries[g%len(queries)]
			for range 4 {
				_, _, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), q, "", true, 10, deny)
				if err != nil || (reason != kbwire.SearchStopComplete && reason != kbwire.SearchStopResultLimit) {
					t.Errorf("concurrent search %q failed: reason=%s err=%v", q, reason, err)
				}
			}
		})
	}
	wg.Wait()
}
