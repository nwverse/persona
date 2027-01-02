package resident

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResidentNewSharesDirectory(t *testing.T) {
	r := New("")
	if r == nil || r.Directory() == nil {
		t.Fatal("New must build a resident with a directory")
	}
	if r.Directory() != r.Directory() {
		t.Fatal("Directory must be the stable process-long instance")
	}
	var nilR *Resident
	if nilR.Directory() == nil {
		t.Fatal("nil Resident accessor must still yield a usable directory")
	}
}

func TestRecordStoreDedupeAndForget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.json")
	rs := NewRecordStore()

	// First write persists.
	if err := rs.Write("c1", path, []byte("one"), nil); err != nil {
		t.Fatal(err)
	}
	// The extracted helper writes the same bytes atomically.
	if err := WritePrivateFile(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	// Identical bytes are suppressed by the store (no error).
	if err := rs.Write("c1", path, []byte("one"), nil); err != nil {
		t.Fatal(err)
	}
	// Changed bytes persist.
	if err := rs.Write("c1", path, []byte("two"), nil); err != nil {
		t.Fatal(err)
	}
	// Forget allows the same bytes to be written again.
	rs.Forget("c1")
	if err := rs.Write("c1", path, []byte("two"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestRecordStoreStillFalseSkipsWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.json")
	rs := NewRecordStore()
	// still()==false must return nil and must not create the file or remember.
	if err := rs.Write("c", path, []byte("x"), func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still=false must not write, stat err=%v", err)
	}
}

func TestRecordStoreClearResetsThrottle(t *testing.T) {
	dir := t.TempDir()
	rs := NewRecordStore()
	path := filepath.Join(dir, "a", "rec.json")
	if err := rs.Write("c", path, []byte("x"), nil); err != nil {
		t.Fatal(err)
	}
	rs.Clear()
	if got := rs.written["c"]; got != nil {
		t.Fatal("Clear must drop remembered bytes")
	}
}

func TestRecordStoreConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	rs := NewRecordStore()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 500 {
				key := string(rune('a' + g%26))
				path := filepath.Join(dir, key+".json")
				_ = rs.Write(key, path, []byte{byte(i)}, nil)
			}
		}(g)
	}
	wg.Wait()
}

func TestRecordStoreRetireDropsKeysAndRunsRemove(t *testing.T) {
	rs := NewRecordStore()
	rs.written["c"] = []byte("x")
	rs.written["companion:c"] = []byte("y")
	removed := 0
	rs.Retire([]string{"c", "companion:c"}, func() {
		removed += 1
		// The callback runs under the same lock, so the entries are already gone.
		if len(rs.written) != 0 {
			t.Fatalf("Retire must delete before remove, got %d", len(rs.written))
		}
	})
	if removed != 1 {
		t.Fatalf("remove callback ran %d times, want 1", removed)
	}
	if len(rs.written) != 0 {
		t.Fatalf("Retire must drop all keys, got %d", len(rs.written))
	}
}

// The answers that Codex has not confirmed yet are one table for every Node of the process; without a kernel there is still one.
func TestKeptAnswersOutliveANode(t *testing.T) {
	kernel := New("")
	if kernel.KeptAnswers() != kernel.KeptAnswers() || (*Resident)(nil).KeptAnswers() == nil {
		t.Fatal("two Nodes of one process would keep different answers")
	}
}

// A new connection can confirm a previously published question's archive, but must
// neither inherit an earlier connection's observation nor report unrelated threads.
func TestQuestionArchivesAcrossConnections(t *testing.T) {
	kernel := New("")
	now := time.Now()
	ix := proto.Interaction{Agent: "codex", Kind: proto.IxQuestion, ToolName: "request_user_input_async",
		SessionID: "chat", ToolUseID: "ask", NativeQuestionIndices: []int{0},
		Questions: []proto.Question{{Question: "Which color?"}}, ExpiresAt: now.Add(time.Hour)}
	kernel.QuestionArchives().Published([]proto.Interaction{ix})
	first := kernel.QuestionArchives().Begin(now, nil)
	first.Confirm("chat", now)
	next := kernel.QuestionArchives().Begin(now, nil)
	next.Confirm("other", now)
	if ids, _ := next.Confirmed(); len(ids) != 0 {
		t.Fatalf("reported an archive without fresh evidence for a published question: %v", ids)
	}
	next.Confirm("chat", now)
	if ids, _ := next.Confirmed(); len(ids) != 1 || ids[0] != "chat" {
		t.Fatalf("lost question across reconnect: %v", ids)
	}
	expired := kernel.QuestionArchives().Begin(ix.ExpiresAt, nil)
	expired.Confirm("chat", now)
	if ids, _ := expired.Confirmed(); len(ids) != 0 {
		t.Fatalf("reported an archive past the question deadline: %v", ids)
	}
}

// Resident.New derives <runDir>/model-relay.json beside manager-epochs.json and perm-occurrences.json so
// ModelRelayProxy preserves its loopback port and per-provider /mr/<token> URL across resident restarts (#53041).
// Passing "" keeps the proxy strictly in-memory without touching disk, and unused residents stay lazy.
func TestResidentModelRelayStablePortAndTokenAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	permPath := filepath.Join(dir, "run", "perm-occurrences.json")
	relayState := filepath.Join(dir, "run", netdiag.ModelRelayStateFile)

	// Unused resident must stay lazy and never create model-relay.json.
	rIdle := New(permPath)
	if addr := rIdle.ModelRelay().Addr(); addr != "" {
		rIdle.Close()
		t.Fatalf("idle resident bound model relay at %q, want empty", addr)
	}
	rIdle.Close()
	if _, err := os.Stat(relayState); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("idle resident created %s (err=%v), want ErrNotExist", relayState, err)
	}

	// Resident 1 allocates a relayed provider route, persists model-relay.json (0600), then closes (as before exec).
	r1 := New(permPath)
	url1 := r1.ModelRelay().RouteURL("claude_relayed")
	addr1 := r1.ModelRelay().Addr()
	if url1 == "" || addr1 == "" {
		r1.Close()
		t.Fatalf("r1 RouteURL=%q Addr=%q", url1, addr1)
	}
	info, err := os.Stat(relayState)
	if err != nil {
		r1.Close()
		t.Fatalf("stat %s: %v", relayState, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		r1.Close()
		t.Fatalf("%s mode = %o, want 0600", relayState, info.Mode().Perm())
	}
	r1.Close()

	// Resident 2 starts from the same permOccurrencesPath: listener is restored eagerly on the exact same port,
	// and RouteURL returns the exact same URL without drifting.
	r2 := New(permPath)
	defer r2.Close()
	if gotAddr := r2.ModelRelay().Addr(); gotAddr != addr1 {
		t.Fatalf("restarted resident ModelRelay.Addr() = %q, want %q", gotAddr, addr1)
	}
	if gotURL := r2.ModelRelay().RouteURL("claude_relayed"); gotURL != url1 {
		t.Fatalf("restarted resident RouteURL = %q, want %q", gotURL, url1)
	}

	// Empty permOccurrencesPath stays purely in memory and never creates files.
	rMem := New("")
	defer rMem.Close()
	if u := rMem.ModelRelay().RouteURL("mem_provider"); u == "" {
		t.Fatal("in-memory resident RouteURL returned empty")
	}
}
