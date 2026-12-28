package sessionexec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A search scoped to one session reads only that session, however many newer ones also match.
func TestScanScopedToOneSession(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	src := &rapidSearchSource{
		cands: []SearchCandidate{
			{ID: "newer", Harness: "claude", Mtime: now},
			{ID: "wanted", Harness: "claude", Mtime: now.Add(-time.Hour)},
			{ID: "older", Harness: "codex", Mtime: now.Add(-2 * time.Hour)},
		},
		hitByID: map[string]int{"newer": 10, "wanted": 10, "older": 10},
	}
	p := devicewire.SessionsSearchParams{Query: "w", SessionID: "wanted"}
	reply := Scan(context.Background(), src, []string{"w"}, p, 1)
	if len(reply.Sessions) != 1 || reply.Sessions[0].SessionID != "wanted" {
		t.Fatalf("scoped scan answered %+v, want only the session asked for", reply.Sessions)
	}
	if !reply.Scoped || len(reply.Uncovered) != 0 {
		t.Fatalf("scoped scan: scoped=%v uncovered=%v", reply.Scoped, reply.Uncovered)
	}
	if none := Scan(context.Background(), src, []string{"w"}, devicewire.SessionsSearchParams{Query: "w", SessionID: "absent"}, 5); len(none.Sessions) != 0 || none.Uncovered["session"] != 1 {
		t.Fatalf("a session this node does not have answered %+v", none.Sessions)
	}
}

// bigHitSource answers its one session with hits whose snippets together pass the answer's size cap.
type bigHitSource struct{ rapidSearchSource }

func (s *bigHitSource) Hits(context.Context, SearchCandidate, []string, bool) (devicewire.SearchSession, int, bool, bool) {
	snippet := strings.Repeat("x", searchResultCap/4)
	hits := make([]devicewire.SearchHit, 6)
	for i := range hits {
		hits[i].Snippet = snippet
	}
	return devicewire.SearchSession{SessionID: "wanted", Hits: hits, MoreHits: 1}, len(hits) * len(snippet), false, true
}

// Hits past the size cap are cut from a scoped answer and counted: the session is never dropped whole, which would
// read as "searched, nothing found".
func TestScanScopedKeepsTheHitsThatFit(t *testing.T) {
	src := &bigHitSource{rapidSearchSource{cands: []SearchCandidate{{ID: "wanted", Harness: "claude"}}}}
	reply := Scan(context.Background(), src, []string{"x"}, devicewire.SessionsSearchParams{Query: "x", SessionID: "wanted"}, 1)
	if len(reply.Sessions) != 1 || len(reply.Sessions[0].Hits) != 4 || reply.Sessions[0].MoreHits != 3 {
		t.Fatalf("scoped answer over the cap = %+v", reply)
	}
	if across := Scan(context.Background(), src, []string{"x"}, devicewire.SessionsSearchParams{Query: "x"}, 1); len(across.Sessions) != 0 || !across.More {
		t.Fatalf("cross-session answer over the cap: %d sessions, more=%v", len(across.Sessions), across.More)
	}
}

func scopedLine(n int, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u%d","parentUuid":null,"timestamp":"2026-12-25T00:00:00Z","message":{"role":"user","content":%q}}`, n, text)
}

func scopedReader(scoped bool) HitReader {
	return NewHitReader(
		func(ctx context.Context, _ string) bool { return ctx.Err() == nil },
		func(_, path string) (*transcript.File, []proto.Item, error) {
			f := transcript.NewFile(path)
			items, err := f.Refresh()
			return f, items, err
		}, scoped)
}

func writeLines(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Opening a large transcript parses only its end: a scoped search pages back to its first line, or says it did not.
func TestScopedSearchReadsALargeFileToItsStart(t *testing.T) {
	lines := []string{scopedLine(1, "HarborNote at the start")}
	padding := strings.Repeat("padding ", 8<<10)
	for n := 2; n < 300; n++ { // about 19 MiB: past the size a cold open reads whole
		lines = append(lines, scopedLine(n, padding))
	}
	c := SearchCandidate{ID: "s", Harness: "claude", Path: writeLines(t, lines)}
	words := []string{"harbornote"}
	if _, _, _, ok := scopedReader(false).Search(context.Background(), c, words, true); ok {
		t.Fatal("a cold open read the whole file: this test no longer covers paging back")
	}
	sess, _, partial, ok := scopedReader(true).Search(context.Background(), c, words, true)
	if !ok || partial || len(sess.Hits) != 1 || sess.Hits[0].Seq != 1 {
		t.Fatalf("scoped search of a large file: ok=%v partial=%v hits=%+v", ok, partial, sess.Hits)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := scopedReader(true)
	open := stopped.open
	stopped.open = func(id, path string) (*transcript.File, []proto.Item, error) {
		defer cancel()
		return open(id, path)
	}
	if _, _, partial, ok := stopped.Search(ctx, c, words, true); ok || !partial {
		t.Fatalf("a search stopped before the start: ok=%v partial=%v, want no hit and partial", ok, partial)
	}
}

// A branch abandoned at a fork in an older page was read first, as if it were the conversation: it gives no hit.
func TestScopedSearchLeavesOutAnAbandonedBranch(t *testing.T) {
	line := func(n, parent int, text string) string {
		return fmt.Sprintf(`{"type":"user","uuid":"u%d","parentUuid":"u%d","timestamp":"2026-12-25T00:00:00Z","message":{"role":"user","content":%q}}`, n, parent, text)
	}
	padding := strings.Repeat("padding ", 8<<10)
	lines := []string{scopedLine(1, "start")}
	lines = append(lines, line(2, 1, padding), line(3, 2, "answered, then gone back over"),
		`{"type":"assistant","uuid":"u4","parentUuid":"u3","timestamp":"2026-12-25T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"a reply"}]}}`)
	for n := 5; n < 300; n++ {
		lines = append(lines, line(n, n-1, padding))
	}
	lines = append(lines, line(300, 299, "HarborNote on the abandoned branch"), line(301, 2, "HarborNote on the branch kept"))
	c := SearchCandidate{ID: "s", Harness: "claude", Path: writeLines(t, lines)}
	if cold, _, _, _ := scopedReader(false).Search(context.Background(), c, []string{"harbornote"}, true); len(cold.Hits) != 2 {
		t.Fatalf("a cold open gave %d hits, want both: the fork is no longer in an older page", len(cold.Hits))
	}
	sess, _, partial, ok := scopedReader(true).Search(context.Background(), c, []string{"harbornote"}, true)
	if !ok || partial || len(sess.Hits) != 1 || !strings.Contains(sess.Hits[0].Snippet, "kept") {
		t.Fatalf("ok=%v partial=%v hits=%+v, want only the kept branch", ok, partial, sess.Hits)
	}
}

// skippedAppSource lists a Codex App chat whose rollout the rollout pass did not list.
type skippedAppSource struct{ rapidSearchSource }

func (s *skippedAppSource) CodexAppFile(context.Context, string) (string, bool, bool) {
	return "", true, false
}

// A session no pass read is uncovered, never searched with no hits.
func TestScanScopedSaysWhenNoPassReadTheSession(t *testing.T) {
	src := &skippedAppSource{rapidSearchSource{cands: []SearchCandidate{{ID: "wanted", Harness: "codex_app"}}}}
	p := devicewire.SessionsSearchParams{Query: "w", SessionID: "wanted"}
	if reply := Scan(context.Background(), src, []string{"w"}, p, 1); reply.Uncovered["session"] != 1 {
		t.Fatalf("a session no pass read answered %+v", reply)
	}
}

// The hit cap ends the list, not the search: hits past it, in older segments too, are counted.
func TestScopedSearchCountsPastTheCap(t *testing.T) {
	var lines []string
	for n := 1; n <= searchMaxHitsScoped; n++ {
		lines = append(lines, scopedLine(n, "HarborNote"))
	}
	c := SearchCandidate{ID: "s", Harness: "claude", Path: writeLines(t, lines), OlderCodexSegments: []string{writeLines(t, lines[:3])}}
	sess, _, partial, ok := scopedReader(true).Search(context.Background(), c, []string{"harbornote"}, true)
	if !ok || partial || len(sess.Hits) != searchMaxHitsScoped || sess.MoreHits != 3 {
		t.Fatalf("ok=%v partial=%v hits=%d more=%d", ok, partial, len(sess.Hits), sess.MoreHits)
	}
	c.OlderCodexSegments = []string{filepath.Join(t.TempDir(), "gone.jsonl")}
	if _, _, partial, _ := scopedReader(true).Search(context.Background(), c, []string{"harbornote"}, true); !partial {
		t.Fatal("a segment that cannot be read left the answer whole")
	}
}
