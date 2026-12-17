package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A rollout with no task_started inside the backtrack floor used to report ok=false from openWindow, after which
// refresh read and parsed the entire file. The degraded tail window starts mid-turn instead.
func TestColdOpenWithoutTurnStartUsesBoundedTail(t *testing.T) {
	old := windowBytes
	windowBytes = 64 << 10
	t.Cleanup(func() { windowBytes = old })

	lines := []string{codexTestSession}
	for i := 0; i < 400; i++ {
		text := fmt.Sprintf("answer %d ", i) + strings.Repeat("p", 24<<10)
		item := fmt.Sprintf(`{"type":"AgentMessage","id":"m%d","phase":"final_answer","content":[{"type":"Text","text":%q}]}`, i, text)
		lines = append(lines, codexTestItem(item))
	}
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T08-00-00-01a1.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if f.win == nil || f.base < len(lines)/2 {
		t.Fatalf("cold open parsed from line %d of %d (window %v); it fell back to the whole file", f.base, len(lines), f.win != nil)
	}
	if !itemsContainText(f.items, "answer 399") {
		t.Fatalf("the latest answer is missing from the tail: %s", codexItemShapes(f.items))
	}
}

// The line holding the window edge can itself be enormous (a tool result). Its beginning may be far before the tail
// window, so the degraded open skips that truncated line rather than allocating and parsing all of it.
func TestColdOpenSkipsOversizedLineAtWindowEdge(t *testing.T) {
	old := windowBytes
	windowBytes = 4 << 10
	t.Cleanup(func() { windowBytes = old })

	huge := strings.Repeat("x", 9<<20)
	lines := []string{
		fmt.Sprintf(`{"type":"user","uuid":"q0","timestamp":"2026-12-17T10:00:00Z","message":{"role":"user","content":%q}}`, huge),
	}
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-17T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"tail answer %d"}]}}`, i))
	}
	path := filepath.Join(t.TempDir(), "large.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	if f.base == 0 {
		t.Fatal("cold open parsed the oversized first line from byte zero instead of the bounded tail")
	}
	if !itemsContainText(f.items, "tail answer 20") {
		t.Fatalf("the latest answer is missing: %+v", f.items)
	}
}

func itemsContainText(items []proto.Item, text string) bool {
	for _, it := range items {
		if strings.Contains(it.Text, text) {
			return true
		}
	}
	return false
}
