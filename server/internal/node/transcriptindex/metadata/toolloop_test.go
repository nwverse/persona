package metadata

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func loopForFile(t *testing.T, n Reader, path string) *proto.ToolLoop {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return n.ToolLoop(path, st)
}

type toolLoopStaleInfo struct {
	os.FileInfo
	size int64
}

func (s toolLoopStaleInfo) Size() int64 { return s.size }

func TestToolLoopRetriesAfterReadFailure(t *testing.T) {
	for _, mode := range []string{"short read", "open failure"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			n := testReader()
			var records [4]string
			for i := range records {
				records[i] = fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_use","id":"%d","name":"Read","input":{}}]}}`+"\n"+`{"type":"user","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_result","tool_use_id":"%d","content":"ok"}]}}`+"\n", i, i, i, i)
			}
			appendFile(t, path, strings.Join(records[:3], ""))
			if got := loopForFile(t, n, path); got != nil {
				t.Fatalf("early candidate: %+v", got)
			}
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate a stale Stat or an open failure without sleeping or a race.
			readPath := path
			if mode == "open failure" {
				readPath += ".missing"
			}
			m := ReadToolLoop(readPath, toolLoopStaleInfo{FileInfo: st, size: st.Size() + 100}, n.cache.Metas().Value(path))
			n.cache.Metas().Put(path, m)
			appendFile(t, path, records[3])
			if got := loopForFile(t, n, path); got == nil || got.Count != 4 {
				t.Fatalf("read failure lost the preceding calls: %+v", got)
			}
		})
	}
}

func TestToolLoopLargeResultsIncremental(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	n := testReader()
	for i := 0; i < 4; i++ {
		at := fmt.Sprintf("2026-01-01T00:00:0%dZ", i)
		call := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","id":%q,"name":"Read","input":{}}]}}`+"\n", at, fmt.Sprint(i))
		result := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}`+"\n", at, fmt.Sprint(i), strings.Repeat("x", QuickTail+1))
		appendFile(t, path, call+result[:len(result)/2])
		if got := loopForFile(t, n, path); got != nil {
			t.Fatalf("incomplete result counted: %+v", got)
		}
		appendFile(t, path, result[len(result)/2:])
		got := loopForFile(t, n, path)
		if i == 3 && (got == nil || got.Count != 4) {
			t.Fatalf("large results missed: %+v", got)
		}
	}
}

func TestToolLoopLargeTailAndRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	var records strings.Builder
	for i := 0; i < 4; i++ {
		fmt.Fprintf(&records, `{"type":"assistant","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_use","id":"%d","name":"Read","input":{}}]}}`+"\n"+`{"type":"user","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_result","tool_use_id":"%d","content":%q}]}}`+"\n", i, i, i, i, strings.Repeat("x", QuickTail+1))
	}
	body := records.String()
	// The bounded tail starts in an unrelated long line, before the four pairs.
	original := strings.Repeat("z", ToolLoopReadLimit) + "\n" + body
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	n := testReader()
	if got := loopForFile(t, n, path); got == nil || got.Count != 4 {
		t.Fatalf("tail missed large results: %+v", got)
	}
	changed := strings.Replace(original, `"content":"xxx`, `"content":"yxx`, 1)
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(time.Second)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if got := loopForFile(t, n, path); got != nil {
		t.Fatalf("same-size rewrite retained candidate: %+v", got)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if got := loopForFile(t, n, path); got == nil || got.Count != 4 {
		t.Fatalf("truncation did not rebuild candidate: %+v", got)
	}
}

func TestToolLoopSkipsOverlongPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", ToolLoopReadLimit+1)), 0600); err != nil {
		t.Fatal(err)
	}
	n := testReader()
	if got := loopForFile(t, n, path); got != nil {
		t.Fatalf("unexpected candidate: %+v", got)
	}
	// This apparent call is still part of the skipped line and must not count.
	appendFile(t, path, `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_use","id":"0","name":"Read","input":{}}]}}`+"\n")
	loopForFile(t, n, path)
	var body strings.Builder
	for i := 0; i < 4; i++ {
		fmt.Fprintf(&body, `{"type":"user","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_result","tool_use_id":"%d","content":"ok"}]}}`+"\n", i, i)
		if i < 3 {
			fmt.Fprintf(&body, `{"type":"assistant","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_use","id":"%d","name":"Read","input":{}}]}}`+"\n", i+1, i+1)
		}
	}
	appendFile(t, path, body.String())
	if got := loopForFile(t, n, path); got != nil {
		t.Fatalf("partial line counted as a call: %+v", got)
	}
	appendFile(t, path, `{"type":"assistant","timestamp":"2026-01-01T00:00:04Z","message":{"content":[{"type":"tool_use","id":"4","name":"Read","input":{}}]}}`+"\n"+`{"type":"user","timestamp":"2026-01-01T00:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"4","content":"ok"}]}}`+"\n")
	if got := loopForFile(t, n, path); got == nil || got.Count != 4 {
		t.Fatalf("did not recover after overlong line: %+v", got)
	}
}

func TestToolLoopLargeGapDoesNotReuseOldCandidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	n := testReader()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		fmt.Fprintf(f, `{"type":"assistant","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_use","id":"%d","name":"Read","input":{}}]}}`+"\n"+`{"type":"user","timestamp":"2026-01-01T00:00:0%dZ","message":{"content":[{"type":"tool_result","tool_use_id":"%d","content":"ok"}]}}`+"\n", i, i, i, i)
	}
	if got := loopForFile(t, n, path); got == nil {
		t.Fatal("candidate missing")
	}
	fmt.Fprintln(f, strings.Repeat("x", ToolLoopReadLimit+1))
	f.Close()
	if got := loopForFile(t, n, path); got != nil {
		t.Fatalf("old candidate after large gap: %+v", got)
	}
}
