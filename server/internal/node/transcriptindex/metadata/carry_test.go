package metadata

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
)

// carryTranscript is a transcript of about 8 KiB (twice HeadLen) whose background command started at; tag makes its
// first line differ from another one's of the same length.
func carryTranscript(at time.Time, tag byte) []byte {
	ts := at.UTC().Format(time.RFC3339)
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"type":"user","uuid":"u0","timestamp":%q,"cwd":"/work/carry","message":{"role":"user","content":"start %c"}}`+"\n", ts, tag)
	fmt.Fprintf(&b, `{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 600","run_in_background":true}}]}}`+"\n", ts)
	fmt.Fprintf(&b, `{"type":"user","uuid":"u1","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command running in background with ID: b1. Output is being written to: /tmp/tasks/b1.output"}]}}`+"\n", ts)
	for i := 0; b.Len() < 2*HeadLen; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"p%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"waiting %d"}]}}`+"\n", i, ts, i)
	}
	return b.Bytes()
}

// A scan carried to the next connection's Node resumes only while the path holds the same file and head bytes.
func TestCarriedScanRevalidated(t *testing.T) {
	now := time.Now()
	src := carryTranscript(now, 'a')
	background := `{"type":"assistant","uuid":"a2","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"sleep 700","run_in_background":true}}]}}` + "\n" +
		`{"type":"user","uuid":"u2","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu2","content":"Command running in background with ID: b2. Output is being written to: /tmp/tasks/b2.output"}]}}` + "\n"
	more := fmt.Sprintf(background, now.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	replace := func(t *testing.T, path string, b []byte) { // another file (inode) at the path
		t.Helper()
		writeFile(t, path+".new", string(b))
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, path string)
		kept   bool
	}{
		{"appended", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(more); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"renamed, another file at the path", func(t *testing.T, path string) {
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, string(append(carryTranscript(now, 'b'), more...)))
		}, false},
		{"truncated", func(t *testing.T, path string) {
			if err := os.Truncate(path, int64(len(src)/2)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"rewritten in place, same size", func(t *testing.T, path string) { writeFile(t, path, string(carryTranscript(now, 'b'))) }, false},
		{"same bytes, another inode", func(t *testing.T, path string) { replace(t, path, append(bytes.Clone(src), more...)) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeFile(t, path, string(src))
			n1, n2, carry := testReader(), testReader(), &transcriptindex.Carry[Meta, *Scan]{}
			if tasks, _, _, _ := n1.BackgroundTasks(path); len(tasks) != 1 {
				t.Fatalf("first connection: %d background tasks, want 1", len(tasks))
			}
			n1.HandOver(carry)
			c.change(t, path)
			n2.Adopt(carry)
			sc := n2.cache.Scans().Value(path)
			if sc == nil || sc.off != int64(len(src)) {
				t.Fatal("the scan was not carried")
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st, err := f.Stat()
			if err != nil {
				t.Fatal(err)
			}
			sc.mu.Lock()
			sc.checkCarried(f, st)
			kept := sc.off == int64(len(src))
			sc.mu.Unlock()
			f.Close()
			if kept != c.kept {
				t.Fatalf("kept the carried offset: %v, want %v", kept, c.kept)
			}
			got, _, _, _ := n2.BackgroundTasks(path)
			want, _, _, _ := (testReader()).BackgroundTasks(path)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("background tasks after the change\n got %+v\nwant %+v", got, want)
			}
		})
	}
	t.Run("deleted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeFile(t, path, string(src))
		n1, n2, carry := testReader(), testReader(), &transcriptindex.Carry[Meta, *Scan]{}
		n1.Read(path, mustStat(t, path))
		n1.HandOver(carry)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		n2.Adopt(carry)
		n2.PruneGone(nil)
		if n2.cache.Scans().Len() != 0 || n2.cache.Metas().Len() != 0 {
			t.Fatalf("deleted carried entries stay: scans=%d metas=%d", n2.cache.Scans().Len(), n2.cache.Metas().Len())
		}
	})
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Carried quick metas are reused on reconnect when size+mtime match, and zeroed readAt forces a re-read on change.
func TestCarriedQuickMetaReuseAndInvalidation(t *testing.T) {
	path, now := filepath.Join(t.TempDir(), "s.jsonl"), time.Now().Truncate(time.Second)
	writeFile(t, path, string(carryTranscript(now, 'a')))
	st := mustStat(t, path)
	n1, n2, carry := testReader(), testReader(), &transcriptindex.Carry[Meta, *Scan]{}
	if m1 := n1.Quick(path, st); m1.tail.Cwd != "/work/carry" || m1.readAt.IsZero() {
		t.Fatalf("unexpected initial quickMeta: cwd=%q readAt=%v", m1.tail.Cwd, m1.readAt)
	}
	n1.HandOver(carry)
	n2.Adopt(carry)
	if adopted, ok := n2.cache.Metas().Get(path); !ok || !adopted.readAt.IsZero() {
		t.Fatalf("carried quickMeta must be present with zero readAt: ok=%v readAt=%v", ok, adopted.readAt)
	}
	if m2 := n2.Quick(path, st); m2.tail.Cwd != "/work/carry" || !m2.readAt.IsZero() {
		t.Fatalf("unchanged file was re-read instead of reusing carried quickMeta: cwd=%q readAt=%v", m2.tail.Cwd, m2.readAt)
	}
	appended := fmt.Sprintf(`{"type":"assistant","uuid":"a9","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"after reconnect"}]}}`+"\n", now.Add(time.Second).UTC().Format(time.RFC3339))
	writeFile(t, path, string(carryTranscript(now, 'a'))+appended)
	st2 := mustStat(t, path)
	if m3 := n2.Quick(path, st2); m3.tail.LastText != "after reconnect" || m3.tail.Size != st2.Size() || m3.readAt.IsZero() {
		t.Fatalf("changed file reused stale carried quickMeta: lastText=%q size=%d/%d readAt=%v", m3.tail.LastText, m3.tail.Size, st2.Size(), m3.readAt)
	}
}

// A resident node's next connection carries background scans and quick metas across reconnects.
