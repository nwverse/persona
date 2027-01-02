package agy

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/filelinks"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

func exportLine(index int, typ, status, created, content string) string {
	return fmt.Sprintf(`{"step_index":%d,"type":%q,"status":%q,"created_at":%q,"content":%q}`+"\n", index, typ, status, created, content)
}

// readNow is what l makes of the export under dir as it is now.
func readNow(t *testing.T, l *Local, dir string) agytranscript.AgyHistory {
	t.Helper()
	root, err := agytranscript.Brain(dir, metaTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h, _, err := l.Read(nil, root, filepath.Join(dir, metaTestID), metaTestID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// coldStore is a checkpoint cache with nothing in it that holds the first look up until release is closed.
type coldStore struct{ entered, release chan struct{} }

func (s coldStore) Load(string) ([]byte, diskindex.Meta, bool) {
	close(s.entered)
	<-s.release
	return nil, diskindex.Meta{}, false
}
func (coldStore) Save(string, diskindex.Meta, []byte) error { return nil }
func (coldStore) Delete(string)                             {}

func stripeOf(conversation string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return h.Sum32() % 32
}

// While one conversation's export is read from the disk, another read of it waits, one of a conversation on another
// stripe goes on, and so does everything that only needs the caches.
func TestReadStripeIsolation(t *testing.T) {
	dir := t.TempDir()
	const held = metaTestID
	if stripeOf(held) == 0 {
		t.Fatal("the conversation must not be on the first stripe: a lock that is always the first one would pass")
	}
	other := ""
	for i := 0; other == ""; i++ {
		if id := fmt.Sprintf("22222222-2222-4333-8444-%012d", i); stripeOf(id) != stripeOf(held) && stripeOf(id) != 0 {
			other = id
		}
	}
	for _, id := range []string{held, other} {
		writeExport(t, dir, id, exportLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", id))
	}
	l := &Local{}
	read := func(store agytranscript.CheckpointStore, conversation string) (agytranscript.AgyHistory, error) {
		root, err := agytranscript.Brain(dir, conversation)
		if err != nil {
			return agytranscript.AgyHistory{}, err
		}
		defer root.Close()
		h, _, err := l.Read(store, root, filepath.Join(dir, conversation), conversation, nil)
		return h, err
	}

	store := coldStore{entered: make(chan struct{}), release: make(chan struct{})}
	first := make(chan error, 1)
	go func() {
		h, err := read(store, held)
		if err == nil && (len(h.Items()) != 1 || h.Items()[0].Text != held) {
			err = fmt.Errorf("the held read returned %+v", h.Items())
		}
		first <- err
	}()
	select {
	case <-store.entered:
	case err := <-first:
		t.Fatalf("the cold read did not look for a checkpoint: %v", err)
	}

	stripe := l.reads.For(held)
	if stripe.TryLock() {
		stripe.Unlock()
		t.Error("the conversation's stripe is free while its export is read")
	}
	if !l.mu.TryLock() {
		t.Error("the caches are locked while an export is read")
	} else {
		l.mu.Unlock()
	}
	if free := l.reads.For(other); !free.TryLock() {
		t.Error("another stripe is held by the read")
	} else {
		free.Unlock()
	}
	if !t.Failed() { // with the stripes mixed up this read would wait for the held one
		if h, err := read(nil, other); err != nil || len(h.Items()) != 1 || h.Items()[0].Text != other {
			t.Errorf("another conversation read %+v, error %v", h.Items(), err)
		}
	}

	close(store.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if !stripe.TryLock() {
		t.Fatal("the stripe is still held after the read")
	}
	stripe.Unlock()
}

func TestAgyPerfOptimizationsPreserveSemantics(t *testing.T) {
	const conv = "11111111-7777-4333-8444-555555555555"
	for _, tc := range []struct {
		in   string
		want bool
	}{{"plain text", false}, {"http://example.com", false}, {"[a](file:///tmp/x)", true}, {"[a](FILE:///tmp/x)", true}, {"see FiLe://localhost/tmp/x", true}} {
		if got := filelinks.ContainsFileScheme(tc.in); got != tc.want {
			t.Fatalf("containsFileScheme(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if agytext.TrimJSSpace("\uFEFF\u00A0\u3000 hello \u2003\n") != "hello" || !agytext.IsCompactCommand(" /COMPACT focus ") || !agytext.IsCompactCommand("/compact") || agytext.IsCompactCommand("/compactness") {
		t.Fatal("text helper edge case mismatch")
	}
	raw := []byte(strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T10:00:00Z","content":"Investigate issue"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:00:01Z","model":"gemini-test","input_tokens":4000,"output_tokens":80,"tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test\""}},{"name":"read_file","args":{"Path":"\"a.go\""}}]}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-12-15T10:00:02Z","content":"file contents"}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-15T10:00:02Z","content":"ok"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:00:03Z","model":"gemini-test","input_tokens":5000,"output_tokens":120,"content":"All checks passed cleanly."}`,
		`{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-15T10:01:00Z","content":"/compact"}`,
		`{"step_index":6,"type":"CHECKPOINT","created_at":"2026-12-15T10:01:01Z","content":"summary"}`,
		`{"step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-15T10:01:02Z","tool_calls":[{"name":"read_file","args":{"Path":"\"b.go\""}}]}`,
	}, "\n") + "\n")
	fullSteps, _ := agytranscript.ParseSteps(raw, conv)
	uFull, uMeta := agytranscript.ExtractUsage(fullSteps), agytranscript.ExtractUsage(agytranscript.ParseStepsMeta(raw, conv))
	if len(fullSteps) != len(agytranscript.ParseStepsMeta(raw, conv)) || uFull.Model() != uMeta.Model() || uFull.ContextTokens() != uMeta.ContextTokens() || uFull.OutputTokens() != uMeta.OutputTokens() || uFull.Turns() != uMeta.Turns() || uFull.Compactions() != uMeta.Compactions() || uFull.LastInput() != uMeta.LastInput() || len(uFull.Checkpoints()) != len(uMeta.Checkpoints()) || agytranscript.SummarizeTurn(fullSteps) != agytranscript.SummarizeTurn(agytranscript.ParseStepsMeta(raw, conv)) {
		t.Fatalf("meta/full mismatch: usage=%+v/%+v", uMeta, uFull)
	}
	dir := t.TempDir()
	logPath, recent, key := writeExport(t, dir, conv, string(raw)), time.Now(), filepath.Join(dir, conv)
	_ = os.Chtimes(logPath, recent, recent)
	l := &Local{}
	root, err := agytranscript.Brain(dir, conv)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h1, _, err1 := l.Read(nil, root, key, conv, nil)
	h2, _, err2 := l.Read(nil, root, key, conv, nil)
	if err1 != nil || err2 != nil || h1.Token() != h2.Token() || len(h1.Items()) != len(h2.Items()) {
		t.Fatalf("unsettled unchanged agyRead mismatch: err1=%v err2=%v tok1=%q tok2=%q", err1, err2, h1.Token(), h2.Token())
	}
	if metaSnap, ok := l.ReadMeta(dir, conv, recent.Add(100*time.Millisecond).UTC(), agytranscript.TranscriptPath); !ok || metaSnap.OutputTokens() != 200 || metaSnap.Turn().Activity() == "" {
		t.Fatalf("meta from warm snapshot = (%+v, %v)", metaSnap, ok)
	}
	rewritten := strings.Replace(string(raw), "All checks passed cleanly.", "Different reply text here.", 1)
	if len(rewritten) != len(raw) {
		t.Fatal("test fixture must keep equal length")
	}
	writeTestFile(t, logPath, rewritten)
	_ = os.Chtimes(logPath, recent, recent)
	if metaRewrite, ok := l.ReadMeta(dir, conv, recent.Add(200*time.Millisecond).UTC(), agytranscript.TranscriptPath); !ok || !strings.Contains(metaRewrite.Turn().LastText(), "Different reply text here.") {
		t.Fatalf("same-second rewrite not detected by agyTranscriptMetaIn: (%+v, %v)", metaRewrite, ok)
	}
	if h3, _, err := l.Read(nil, root, key, conv, nil); err != nil || h3.Token() == h1.Token() {
		t.Fatalf("same-second rewrite not detected: err=%v tok1=%q tok3=%q", err, h1.Token(), h3.Token())
	}
	// Unsettled notices/steered/retries sidecars must bypass agyReadSnapshot's secondary fast path.
	settled := time.Now().Add(-time.Minute).Truncate(time.Second)
	for _, sc := range []struct{ name, body string }{{".persona-prompt-notices", `{"version":1,"notices":[]}`}, {".persona-steered-inputs", `[]`}, {".persona-prompt-retries", `{"version":1,"retries":[]}`}} {
		sdir := t.TempDir()
		_ = os.Chtimes(writeExport(t, sdir, conv, string(raw)), settled, settled)
		writeTestFile(t, filepath.Join(sdir, "brain", conv, sc.name), sc.body)
		sRoot, err := agytranscript.Brain(sdir, conv)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sRoot.Close() })
		sl, sKey := &Local{}, filepath.Join(sdir, conv)
		if _, _, err := sl.Read(nil, sRoot, sKey, conv, nil); err != nil {
			t.Fatalf("%s warm-up: %v", sc.name, err)
		}
		snap, _ := sl.snapshotPeek(sKey)
		if snap.Files.SameSettledSidecars(snap.Files, time.Now()) || !snap.Files.SameSettledSidecars(snap.Files, time.Now().Add(time.Minute)) {
			t.Fatalf("%s sameSettledSidecars settle check failed", sc.name)
		}
		snap.History.SetToken("stale-sidecar-cache")
		if h, _, err := sl.Read(nil, sRoot, sKey, conv, nil); err != nil || h.Token() == "stale-sidecar-cache" {
			t.Fatalf("%s unsettled sidecar reused stale secondary fast path: err=%v tok=%q", sc.name, err, h.Token())
		}
	}
}
