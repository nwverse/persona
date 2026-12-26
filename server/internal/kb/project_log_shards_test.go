package kb

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

func newProjectWithLogLayout(t *testing.T, slug string, shards map[string]string, active *string) *Engine {
	t.Helper()
	e := testEngine(t, nil)
	if err := e.Store.PutProject(&Project{
		Slug:    slug,
		Name:    "Project " + slug,
		Status:  "active",
		Created: projectEvidenceTime,
		Updated: projectEvidenceTime,
	}); err != nil {
		t.Fatal(err)
	}
	for name, content := range shards {
		if err := writeFile(e.Store.Path(KindProject, slug, "logs", name), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if active != nil {
		if err := writeFile(e.Store.Path(KindProject, slug, "log.md"), []byte(*active)); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestProjectLogSingleFileBaseline(t *testing.T) {
	active := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · alpha one\n- 2026-01-02 10:00 · lark · alpha two\n"
	e := newProjectWithLogLayout(t, "single", nil, &active)

	want := []string{
		"- 2026-01-01 09:00 · lark · alpha one",
		"- 2026-01-02 10:00 · lark · alpha two",
	}
	if got := e.Store.Log("single", 10); !reflect.DeepEqual(got, want) {
		t.Fatalf("Log(10) = %q, want %q", got, want)
	}
	if got := e.Store.Log("single", 1); !reflect.DeepEqual(got, want[1:]) {
		t.Fatalf("Log(1) = %q, want %q", got, want[1:])
	}
	if got := e.Store.Log("single", 0); got == nil || len(got) != 0 {
		t.Fatalf("Log(0) = %#v, want non-nil empty slice", got)
	}
	p, ok := e.Store.Project("single")
	if !ok {
		t.Fatal("missing project")
	}
	tl := e.Store.projectTimeline(p, true)
	if !tl.ok || tl.count != 2 || !reflect.DeepEqual(tl.lines, want) || tl.end != int64(len(active)) {
		t.Fatalf("unexpected timeline: %+v", tl)
	}

	emptyEngine := newProjectWithLogLayout(t, "empty", nil, nil)
	if got := emptyEngine.Store.Log("empty", 10); got != nil {
		t.Fatalf("missing log returned %#v, want nil", got)
	}
	emptyProj, _ := emptyEngine.Store.Project("empty")
	emptyTL := emptyEngine.Store.projectTimeline(emptyProj, true)
	if !emptyTL.ok || emptyTL.count != 0 || emptyTL.end != 0 || len(emptyTL.lines) != 0 {
		t.Fatalf("unexpected empty timeline: %+v", emptyTL)
	}
}

func TestProjectLogArchiveShardsOrderAndCrossBoundaryTail(t *testing.T) {
	shard1 := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · s1 line1\n- 2026-01-15 09:00 · lark · s1 line2\n"
	shard2 := "- 2026-02-01 09:00 · lark · s2 line1\n- 2026-02-15 09:00 · lark · s2 line2\n"
	active := "- 2026-03-01 09:00 · lark · active line1\n"

	sharded := newProjectWithLogLayout(t, "multi", map[string]string{
		"2026-02.md": shard2,
		"2026-01.md": shard1,
	}, &active)
	monolithicText := shard1 + shard2 + active
	monolithic := newProjectWithLogLayout(t, "multi", nil, &monolithicText)

	for _, n := range []int{-1, 0, 1, 2, 3, 4, 5, 10, math.MaxInt} {
		got := sharded.Store.Log("multi", n)
		want := monolithic.Store.Log("multi", n)
		if !reflect.DeepEqual(got, want) || (got == nil) != (want == nil) {
			t.Fatalf("Log(n=%d) = %#v, want %#v", n, got, want)
		}
	}

	pSharded, _ := sharded.Store.Project("multi")
	pMono, _ := monolithic.Store.Project("multi")
	gotTL := sharded.Store.projectTimeline(pSharded, true)
	wantTL := monolithic.Store.projectTimeline(pMono, true)
	if !reflect.DeepEqual(gotTL, wantTL) {
		t.Fatalf("projectTimeline mismatch:\n got=%+v\nwant=%+v", gotTL, wantTL)
	}

	// Archive-only project without an active log.md file.
	archiveOnly := newProjectWithLogLayout(t, "archive-only", map[string]string{
		"2026-01.md": shard1,
		"2026-02.md": shard2,
	}, nil)
	wantArchive := []string{
		"- 2026-01-01 09:00 · lark · s1 line1",
		"- 2026-01-15 09:00 · lark · s1 line2",
		"- 2026-02-01 09:00 · lark · s2 line1",
		"- 2026-02-15 09:00 · lark · s2 line2",
	}
	if got := archiveOnly.Store.Log("archive-only", 10); !reflect.DeepEqual(got, wantArchive) {
		t.Fatalf("archive-only Log(10) = %q, want %q", got, wantArchive)
	}
	if got := archiveOnly.Store.Log("archive-only", 0); got == nil || len(got) != 0 {
		t.Fatalf("archive-only Log(0) = %#v, want non-nil empty slice", got)
	}
	pArchive, _ := archiveOnly.Store.Project("archive-only")
	archiveTL := archiveOnly.Store.projectTimeline(pArchive, true)
	if !archiveTL.ok || archiveTL.count != 4 || !reflect.DeepEqual(archiveTL.lines, wantArchive) {
		t.Fatalf("archive-only projectTimeline = %+v", archiveTL)
	}

	// Coverage cutoff spanning an archive boundary counts newly appended active lines accurately.
	pSharded.FieldCoverage = map[string]projectFieldRecord{
		"summary": {
			Writer:       "persona",
			Source:       "kb.project",
			ValueHash:    evidenceHash([]byte("")),
			Cutoff:       &kbwire.ProjectCutoff{TimelineFrom: int64(len("# Timeline · UTC\n\n")), TimelineThrough: int64(len(shard1 + shard2))},
			TimelineHash: evidenceHash([]byte(shard1[len("# Timeline · UTC\n\n"):] + shard2)),
		},
	}
	tlWithCutoff := sharded.Store.projectTimeline(pSharded, true)
	if !tlWithCutoff.ok || !tlWithCutoff.valid["summary"] || tlWithCutoff.newer["summary"] != 1 {
		t.Fatalf("cutoff across archive boundary: %+v", tlWithCutoff)
	}
}

func TestProjectLogArchiveShardsMultiChunkBoundary(t *testing.T) {
	// Exceed logChunk (64 KiB) across multiple shards and active tail so ReadAt crosses both chunk and shard boundaries.
	payload := strings.Repeat("segment-data-", 16)
	var b1, b2, b3 strings.Builder
	b1.WriteString("# Timeline · UTC\n\n")
	for i := range 350 {
		fmt.Fprintf(&b1, "- 2026-01-01 %02d:%02d · lark · s1-%04d %s\n", (i/60)%24, i%60, i, payload)
	}
	for i := range 350 {
		fmt.Fprintf(&b2, "- 2026-02-01 %02d:%02d · lark · s2-%04d %s\n", (i/60)%24, i%60, i, payload)
	}
	for i := range 15 {
		fmt.Fprintf(&b3, "- 2026-03-01 09:%02d · lark · active-%04d %s\n", i, i, payload)
	}
	s1, s2, act := b1.String(), b2.String(), b3.String()
	if len(s1) <= logChunk || len(s2) <= logChunk {
		t.Fatalf("expected shards larger than logChunk (%d): %d, %d", logChunk, len(s1), len(s2))
	}

	sharded := newProjectWithLogLayout(t, "large", map[string]string{
		"2026-01.md": s1,
		"2026-02.md": s2,
	}, &act)
	combined := s1 + s2 + act
	mono := newProjectWithLogLayout(t, "large", nil, &combined)

	for _, n := range []int{1, 15, 25, 40, 100, 715} {
		if got, want := sharded.Store.Log("large", n), mono.Store.Log("large", n); !reflect.DeepEqual(got, want) {
			t.Fatalf("large Log(n=%d) mismatch: len=%d vs %d", n, len(got), len(want))
		}
	}
	pSharded, _ := sharded.Store.Project("large")
	pMono, _ := mono.Store.Project("large")
	if got, want := sharded.Store.projectTimeline(pSharded, true), mono.Store.projectTimeline(pMono, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("large projectTimeline mismatch:\n got=%+v\nwant=%+v", got, want)
	}
}

func TestProjectLogArchiveShardsEmptyAndMalformed(t *testing.T) {
	// Shard 1 omits its trailing newline; shard 2 is empty; shard 3 holds non-entry noise; active tail has valid entry.
	shard1 := "- 2026-01-01 09:00 · lark · no newline end"
	shard3 := "corrupt header\nnot a timeline line\n\x00\xff garbage\n"
	active := "- 2026-03-01 09:00 · lark · active entry\n"

	e := newProjectWithLogLayout(t, "edge", map[string]string{
		"2026-01.md": shard1,
		"2026-02.md": "",
		"2026-03.md": shard3,
	}, &active)
	// Add ignored files inside logs/: dotfile, non-markdown, and subdirectory.
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", ".hidden.md"), []byte("- 2026-01-02 09:00 · lark · hidden\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", "notes.txt"), []byte("- 2026-01-03 09:00 · lark · txt\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", "nested", "2026-00.md"), []byte("- 2026-01-04 09:00 · lark · nested\n")); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"- 2026-01-01 09:00 · lark · no newline end",
		"- 2026-03-01 09:00 · lark · active entry",
	}
	if got := e.Store.Log("edge", 10); !reflect.DeepEqual(got, want) {
		t.Fatalf("Log(10) = %q, want %q", got, want)
	}
	p, _ := e.Store.Project("edge")
	tl := e.Store.projectTimeline(p, true)
	if !tl.ok || tl.count != 2 || !reflect.DeepEqual(tl.lines, want) {
		t.Fatalf("projectTimeline = %+v, want lines %q", tl, want)
	}
}

func TestProjectLogArchiveShardsRejectSymlinksAndTraversal(t *testing.T) {
	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "secret.md")
	const secretToken = "SECRET_SYMLINK_PAYLOAD_40041"
	if err := os.WriteFile(secretPath, []byte("- 2026-02-01 09:00 · lark · "+secretToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case 1: symlinked shard file inside regular logs/ directory.
	shard1 := "- 2026-01-01 09:00 · lark · safe archive line\n"
	active := "- 2026-03-01 09:00 · lark · safe active line\n"
	e := newProjectWithLogLayout(t, "symfile", map[string]string{
		"2026-01.md": shard1,
	}, &active)
	if err := os.Symlink(secretPath, e.Store.Path(KindProject, "symfile", "logs", "2026-02.md")); err != nil {
		t.Fatal(err)
	}

	wantSafe := []string{
		"- 2026-01-01 09:00 · lark · safe archive line",
		"- 2026-03-01 09:00 · lark · safe active line",
	}
	if got := e.Store.Log("symfile", 10); !reflect.DeepEqual(got, wantSafe) {
		t.Fatalf("symlink shard leaked or broke Log: %q", got)
	}
	p, _ := e.Store.Project("symfile")
	tl := e.Store.projectTimeline(p, true)
	for _, line := range tl.lines {
		if strings.Contains(line, secretToken) {
			t.Fatalf("projectTimeline leaked symlink shard: %q", line)
		}
	}
	if !reflect.DeepEqual(tl.lines, wantSafe) {
		t.Fatalf("projectTimeline lines = %q, want %q", tl.lines, wantSafe)
	}
	if matches := e.Matches(KindProject, "symfile", secretToken, 10); len(matches) != 0 {
		t.Fatalf("Matches leaked symlink shard: %+v", matches)
	}
	if found := e.Find(secretToken, 10); len(found) != 0 {
		t.Fatalf("Find leaked symlink shard: %+v", found)
	}
	if hits := e.Search(secretToken, false, 10); len(hits) != 0 {
		t.Fatalf("Search leaked symlink shard: %+v", hits)
	}
	if report := e.SearchTieredText(secretToken, false, 10, nil); strings.Contains(report, secretToken) {
		t.Fatalf("SearchTieredText leaked symlink shard: %s", report)
	}

	// Case 2: symlinked logs/ directory pointing outside the store.
	eDir := newProjectWithLogLayout(t, "symdir", nil, &active)
	if err := os.Symlink(outsideDir, eDir.Store.Path(KindProject, "symdir", "logs")); err != nil {
		t.Fatal(err)
	}
	if got := eDir.Store.Log("symdir", 10); !reflect.DeepEqual(got, []string{"- 2026-03-01 09:00 · lark · safe active line"}) {
		t.Fatalf("symlinked logs dir leaked into Log: %q", got)
	}
	pDir, _ := eDir.Store.Project("symdir")
	tlDir := eDir.Store.projectTimeline(pDir, true)
	if tlDir.ok {
		t.Fatalf("expected fail-closed timeline on symlinked logs dir, got %+v", tlDir)
	}
	for _, line := range tlDir.lines {
		if strings.Contains(line, secretToken) {
			t.Fatalf("projectTimeline leaked symlinked logs dir: %q", line)
		}
	}
	if hits := eDir.Search(secretToken, false, 10); len(hits) != 0 {
		t.Fatalf("Search leaked symlinked logs dir: %+v", hits)
	}
	if report := eDir.SearchTieredText(secretToken, false, 10, nil); strings.Contains(report, secretToken) {
		t.Fatalf("SearchTieredText leaked symlinked logs dir: %s", report)
	}

	// Case 3: symlinked active log.md.
	eActive := newProjectWithLogLayout(t, "symactive", map[string]string{"2026-01.md": shard1}, nil)
	if err := os.Symlink(secretPath, eActive.Store.Path(KindProject, "symactive", "log.md")); err != nil {
		t.Fatal(err)
	}
	if got := eActive.Store.Log("symactive", 10); !reflect.DeepEqual(got, []string{"- 2026-01-01 09:00 · lark · safe archive line"}) {
		t.Fatalf("symlinked log.md leaked into Log: %q", got)
	}
	pActive, _ := eActive.Store.Project("symactive")
	if tlActive := eActive.Store.projectTimeline(pActive, true); tlActive.ok {
		t.Fatalf("expected fail-closed timeline on symlinked log.md, got %+v", tlActive)
	}

	// Case 4: path traversal names and slugs are rejected.
	for _, bad := range []string{"", ".", "..", "../escape.md", "sub/2026-01.md", "a..b.md", ".dot.md", ".md", "2026-01.txt"} {
		if validProjectLogShardName(bad) {
			t.Fatalf("validProjectLogShardName(%q) = true, want false", bad)
		}
	}
	if got := e.Store.Log("../symfile", 10); got != nil {
		t.Fatalf("traversal slug returned %q, want nil", got)
	}
}

func TestProjectLogArchiveShardsSearchAndIndex(t *testing.T) {
	const archiveNeedle = "QUARTZ_ARCHIVE_NEEDLE_40041"
	const activeNeedle = "BASALT_ACTIVE_NEEDLE_40041"
	shard1 := fmt.Sprintf("# Timeline · UTC\n\n- 2026-01-05 11:00 · lark · %s%s%s -->\n- 2026-01-06 11:00 · Moments · secret moment %s\n",
		archiveNeedle, replayLogMarker, opIDReceiptSum("op-1"), archiveNeedle)
	active := fmt.Sprintf("- 2026-03-05 11:00 · lark · %s\n", activeNeedle)
	e := newProjectWithLogLayout(t, "atlas", map[string]string{
		"2026-01.md": shard1,
	}, &active)

	// Entry listing picks up archive shard freshness and invalidates when a newer shard appears.
	rowBefore, detailBefore := projectViews(t, e, "atlas")
	if detailBefore.Freshness == nil || detailBefore.Freshness.TimelineEnd == 0 || len(detailBefore.Log) != 3 {
		t.Fatalf("initial detail did not span archive shard: %+v / %q", detailBefore.Freshness, detailBefore.Log)
	}
	if rowBefore.Freshness == nil || rowBefore.Freshness.TimelineEnd != detailBefore.Freshness.TimelineEnd {
		t.Fatalf("list freshness mismatch: %+v vs %+v", rowBefore.Freshness, detailBefore.Freshness)
	}

	// Matches finds archived shard line and strips replay marker.
	matches := e.Matches(KindProject, "atlas", archiveNeedle, 10)
	if len(matches) == 0 || matches[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Matches(%q) = %+v, want hit in projects/atlas/logs/2026-01.md", archiveNeedle, matches)
	}
	if strings.Contains(matches[0].Line, replayLogMarker) {
		t.Fatalf("Matches kept replay marker: %q", matches[0].Line)
	}

	// Find discovers the project from the archive shard.
	found := e.Find(archiveNeedle, 10)
	if len(found) != 1 || found[0].Entry.ID != "atlas" || len(found[0].Hits) == 0 || found[0].Hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Find(%q) = %+v", archiveNeedle, found)
	}

	// Search, SearchRanked, and SearchKindFiltered discover the archive shard.
	if hits := e.Search(archiveNeedle, false, 10); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Search(%q) = %+v", archiveNeedle, hits)
	}
	if hits := e.SearchRanked(archiveNeedle, false, 10); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("SearchRanked(%q) = %+v", archiveNeedle, hits)
	}
	if hits := e.SearchKindFiltered(archiveNeedle, KindProject, false, 10, nil); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("SearchKindFiltered(%q) = %+v", archiveNeedle, hits)
	}

	// Tiered search (and derived layer classification) works before and after building the disk search index.
	if report := e.SearchTieredText(archiveNeedle, false, 10, nil); !strings.Contains(report, "projects/atlas/logs/2026-01.md") || !strings.Contains(report, "[derived]") {
		t.Fatalf("SearchTieredText before index missing archive shard hit:\n%s", report)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatalf("UpdateSearchIndex: %v", err)
	}
	if report := e.SearchTieredText(archiveNeedle, false, 10, nil); !strings.Contains(report, "projects/atlas/logs/2026-01.md") {
		t.Fatalf("SearchTieredText after index missing archive shard hit:\n%s", report)
	}
	if foundAfter := e.Find(archiveNeedle, 10); len(foundAfter) != 1 || foundAfter[0].Entry.ID != "atlas" {
		t.Fatalf("Find after index = %+v", foundAfter)
	}

	// Guest scope scrubbing strips sources and Moments lines from archive shards too.
	scrubbed := ScrubSearchText("projects/atlas/logs/2026-01.md", shard1, func(kind, id string) bool { return kind == KindProject && id == "atlas" })
	if strings.Contains(scrubbed, "lark") || strings.Contains(scrubbed, "Moments") || !strings.Contains(scrubbed, archiveNeedle) {
		t.Fatalf("ScrubSearchText did not scrub archive shard cleanly: %q", scrubbed)
	}
	detailCopy := *detailBefore
	ScrubDetailForScope(&detailCopy, func(kind, id string) bool { return kind == KindProject && id == "atlas" })
	if len(detailCopy.Log) != 2 || strings.Contains(strings.Join(detailCopy.Log, "\n"), "Moments") || !strings.Contains(detailCopy.Log[0], archiveNeedle) {
		t.Fatalf("ScrubDetailForScope log = %q", detailCopy.Log)
	}

	// Adding a second archive shard invalidates the project entry index cache.
	shard2 := "- 2026-02-05 11:00 · lark · MID_SHARD_ADDED_40041\n"
	if err := writeFile(e.Store.Path(KindProject, "atlas", "logs", "2026-02.md"), []byte(shard2)); err != nil {
		t.Fatal(err)
	}
	// Advance mtime on logs dir so entry index stamp detects the new shard immediately.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(e.Store.Path(KindProject, "atlas", "logs"), future, future)
	rowAfter, detailAfter := projectViews(t, e, "atlas")
	if len(detailAfter.Log) != 4 || rowAfter.Freshness.TimelineEnd <= rowBefore.Freshness.TimelineEnd {
		t.Fatalf("project entry index did not refresh after adding shard: before=%+v after=%+v log=%q",
			rowBefore.Freshness, rowAfter.Freshness, detailAfter.Log)
	}
}

func TestProjectLogShardedMatchesSingleFileProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		lineCount := rapid.IntRange(0, 60).Draw(rt, "line_count")
		lines := make([]string, 0, lineCount)
		for i := range lineCount {
			kind := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("kind_%d", i))
			switch kind {
			case 0:
				lines = append(lines, "# Timeline · UTC\n")
			case 1:
				lines = append(lines, "\n")
			case 2:
				lines = append(lines, "  continuation detail\n")
			default:
				msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,40}`).Draw(rt, fmt.Sprintf("msg_%d", i))
				lines = append(lines, fmt.Sprintf("- 2026-01-%02d %02d:%02d · lark · %s\n", (i%28)+1, i%24, i%60, msg))
			}
		}

		// Partition lines across 0..5 archive shards (allowing empty shards) plus optional active log.md.
		shardCount := rapid.IntRange(0, 5).Draw(rt, "shard_count")
		hasActive := rapid.Bool().Draw(rt, "has_active")
		buckets := shardCount
		if hasActive {
			buckets++
		}
		if buckets == 0 {
			hasActive = true
			buckets = 1
		}

		cuts := make([]int, buckets+1)
		cuts[0] = 0
		cuts[buckets] = len(lines)
		for i := 1; i < buckets; i++ {
			cuts[i] = rapid.IntRange(cuts[i-1], len(lines)).Draw(rt, fmt.Sprintf("cut_%d", i))
		}

		monoDir := t.TempDir()
		shardDir := t.TempDir()
		monoStore, err := NewStore(monoDir)
		if err != nil {
			rt.Fatal(err)
		}
		shardStore, err := NewStore(shardDir)
		if err != nil {
			rt.Fatal(err)
		}

		fullText := strings.Join(lines, "")
		if len(fullText) > 0 {
			if err := writeFile(monoStore.Path(KindProject, "p", "log.md"), []byte(fullText)); err != nil {
				rt.Fatal(err)
			}
		}
		for i := range shardCount {
			part := strings.Join(lines[cuts[i]:cuts[i+1]], "")
			name := fmt.Sprintf("%04d.md", i)
			if err := writeFile(shardStore.Path(KindProject, "p", "logs", name), []byte(part)); err != nil {
				rt.Fatal(err)
			}
		}
		if hasActive {
			tail := strings.Join(lines[cuts[shardCount]:cuts[shardCount+1]], "")
			if len(tail) > 0 || shardCount == 0 && len(fullText) == 0 {
				if err := writeFile(shardStore.Path(KindProject, "p", "log.md"), []byte(tail)); err != nil {
					rt.Fatal(err)
				}
			}
		}

		for _, n := range []int{-1, 0, 1, 2, 7, 40, lineCount, lineCount + 5, math.MaxInt} {
			got := shardStore.Log("p", n)
			want := monoStore.Log("p", n)
			if !reflect.DeepEqual(got, want) || (got == nil) != (want == nil) {
				rt.Fatalf("Log(n=%d) mismatch:\n got=%#v\nwant=%#v", n, got, want)
			}
		}

		pMono := &Project{Slug: "p"}
		pShard := &Project{Slug: "p"}
		gotTL := shardStore.projectTimeline(pShard, true)
		wantTL := monoStore.projectTimeline(pMono, true)
		if !reflect.DeepEqual(gotTL, wantTL) {
			rt.Fatalf("projectTimeline mismatch:\n got=%+v\nwant=%+v", gotTL, wantTL)
		}

		// If the timeline has entries, verify cutoff validation and newer counts after appending more active entries.
		if wantTL.end > 0 {
			coverage := projectFieldRecord{
				Writer:       "persona",
				Source:       "kb.project",
				Cutoff:       &kbwire.ProjectCutoff{TimelineFrom: wantTL.from, TimelineThrough: wantTL.end},
				TimelineHash: wantTL.hash,
			}
			extra := rapid.IntRange(0, 4).Draw(rt, "extra_lines")
			var suffix strings.Builder
			for i := range extra {
				fmt.Fprintf(&suffix, "- 2026-06-01 12:%02d · lark · appended %d\n", i, i)
			}
			if extra > 0 {
				if err := appendFile(monoStore.Path(KindProject, "p", "log.md"), "", suffix.String()); err != nil {
					rt.Fatal(err)
				}
				if err := appendFile(shardStore.Path(KindProject, "p", "log.md"), "", suffix.String()); err != nil {
					rt.Fatal(err)
				}
			}
			pMonoAfter := &Project{Slug: "p", FieldCoverage: map[string]projectFieldRecord{"summary": coverage}}
			pShardAfter := &Project{Slug: "p", FieldCoverage: map[string]projectFieldRecord{"summary": coverage}}
			gotAfter := shardStore.projectTimeline(pShardAfter, true)
			wantAfter := monoStore.projectTimeline(pMonoAfter, true)
			if !reflect.DeepEqual(gotAfter, wantAfter) {
				rt.Fatalf("projectTimeline after append mismatch:\n got=%+v\nwant=%+v", gotAfter, wantAfter)
			}
			if !gotAfter.valid["summary"] || gotAfter.newer["summary"] != extra {
				rt.Fatalf("cutoff validation after append: valid=%v newer=%d want=%d", gotAfter.valid["summary"], gotAfter.newer["summary"], extra)
			}
		}
	})
}
