package codexdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexChecklistRolloutReconciliation(t *testing.T) {
	var live Checklist
	if !live.Update(json.RawMessage(`{"plan":[{"step":"Inspect parser","status":"inProgress"}]}`)) {
		t.Fatal("valid live checklist rejected")
	}
	newer := time.Now().Add(time.Second)
	row := proto.Session{}
	live.Apply(&row, newer)
	if row.Plan != nil {
		t.Fatal("older live notification resurrected a rollout clear")
	}
	if !live.Update(json.RawMessage(`{"plan":[]}`)) {
		t.Fatal("valid live clear rejected")
	}
	older := time.Now().Add(-time.Second)
	row.Plan = &proto.PlanInfo{Total: 1, Current: "Inspect parser", At: older}
	live.Apply(&row, older)
	if row.Plan != nil {
		t.Fatal("older rollout resurrected a live clear")
	}
}

func TestCodexInterruptFindsTurnAlreadyRunningAtJoin(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.Active = true
	f.Response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/read" && p["includeTurns"] == true {
			return map[string]any{"thread": map[string]any{
				"id": remoteRaw, "status": map[string]any{"type": "active", "activeFlags": []string{}},
				"turns": []map[string]any{{"id": "turn-before-join", "status": "inProgress"}},
			}}, true
		}
		return nil, false
	}
	id := n.Register(home, remoteRaw, "")
	if err := n.InterruptSession(context.Background(), id); err != nil {
		t.Fatalf("Stop must interrupt the turn that began before the join: %v", err)
	}
	if got := f.Count("turn/interrupt"); got != 1 {
		t.Fatalf("turn/interrupt calls = %d, want 1", got)
	}
	for _, m := range f.Got {
		if m.Method != "turn/interrupt" {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(m.Params, &p)
		if p["turnId"] != "turn-before-join" {
			t.Fatalf("interrupted %v, want the pre-existing turn", p)
		}
	}
}

func TestCodexInterruptStillRefusesWhenNoTurnRuns(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.Active = true
	f.Response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/read" && p["includeTurns"] == true {
			return map[string]any{"thread": map[string]any{"id": remoteRaw, "status": map[string]any{"type": "active", "activeFlags": []string{}}, "turns": []map[string]any{}}}, true
		}
		return nil, false
	}
	id := n.Register(home, remoteRaw, "")
	if err := n.InterruptSession(context.Background(), id); err == nil {
		t.Fatal("a thread with no running turn must not be interrupted")
	}
	if got := f.Count("turn/interrupt"); got != 0 {
		t.Fatalf("turn/interrupt calls = %d, want 0", got)
	}
}

func TestCodexRemoteRequestIDsAndRestartGeneration(t *testing.T) {
	a := InteractionID("machine", "one", "generation1", remoteRaw, json.RawMessage(`7`))
	for _, b := range []string{InteractionID("machine", "two", "generation1", remoteRaw, json.RawMessage(`7`)), InteractionID("machine", "one", "generation2", remoteRaw, json.RawMessage(`7`)), InteractionID("machine", "one", "generation1", remoteRaw, json.RawMessage(`"7"`))} {
		if a == b {
			t.Fatal("request identities collide")
		}
	}
}

// An ephemeral thread is Codex's own background job, not a conversation: it never becomes a session, even though the
// app-server keeps it loaded and active.
func TestCodexRemoteSkipsEphemeralThreads(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.Mu.Lock()
	f.Threads, f.Ephemeral = []string{remoteRaw, remoteOther}, remoteOther
	f.Mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteOther]
	c.mu.Unlock()
	if kept {
		t.Fatal("an ephemeral thread was kept as a loaded thread")
	}
	var ids []string
	for _, s := range fixtureRows(n) {
		ids = append(ids, s.SourceThreadID)
	}
	if len(ids) != 1 || ids[0] != remoteRaw {
		t.Fatalf("sessions = %v, want only %s", ids, remoteRaw)
	}
}

// A thread/read that fails for a loaded thread keeps the thread: it is still the app-server's, and its session stays
// sendable until a read says it is gone.
func TestCodexRemoteFailedReadKeepsThread(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.Register(home, remoteRaw, "")
	waitFor(t, "thread listed", func() bool { _, _, err := n.Owner(id); return err == nil })

	f.Mu.Lock()
	f.Reject = "thread/read"
	f.Mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	c.mu.Unlock()
	if !kept {
		t.Fatal("a failed thread/read dropped a loaded thread")
	}
	if _, _, err := n.Owner(id); err != nil {
		t.Fatalf("session no longer owned after a failed read: %v", err)
	}

	// Gone from the loaded list: dropped as before.
	f.Mu.Lock()
	f.Reject, f.Threads = "", nil
	f.Mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept = c.threads[remoteRaw]
	c.mu.Unlock()
	if kept {
		t.Fatal("an unloaded thread was kept")
	}
}

// Threads whose thread/read never answers time out on their own: the other threads are still read and listed, the
// refresh writes one log line, a known thread keeps its last copy, and a timed-out thread is not read again at once.
func TestCodexRemoteSlowReadsTimeOutAlone(t *testing.T) {
	n := remoteTestNode(t)
	logs := &syncBuffer{}
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	n.logger = log.New(logs, "", 0)
	c.mu.Lock()
	c.readWait = time.Second
	c.mu.Unlock()
	const newSlow = "99999999-8888-7777-6666-555555555555"
	fast := []string{remoteOther, "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002", "aaaaaaaa-0000-0000-0000-000000000003", "aaaaaaaa-0000-0000-0000-000000000004"}
	f.Mu.Lock()
	f.Threads = append([]string{remoteRaw, newSlow}, fast...)
	f.SlowRead = map[string]bool{remoteRaw: true, newSlow: true}
	f.Mu.Unlock()

	start := time.Now()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("refresh took %v", took)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	_, listed := c.threads[newSlow]
	var missing []string
	for _, raw := range fast {
		if _, ok := c.threads[raw]; !ok {
			missing = append(missing, raw)
		}
	}
	c.mu.Unlock()
	if !kept || listed || len(missing) > 0 {
		t.Fatalf("known slow kept %v, new slow listed %v, fast threads missing %v", kept, listed, missing)
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("log = %q, want one summary line", logs.String())
	}
	c.mu.Lock()
	at := c.slow[remoteRaw].at
	c.mu.Unlock()
	if at.Sub(start) < time.Second {
		t.Fatalf("backoff counted from %v after the refresh started, want from after the read timed out", at.Sub(start))
	}

	// The next refresh, before the backoff is over: the slow threads are not asked again, the others are.
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if got := f.ReadCount(remoteRaw) + f.ReadCount(newSlow); got != 2+1 { // remoteRaw was read once at connect
		t.Fatalf("slow threads read %d times, want 3", got)
	}
	if f.ReadCount(remoteOther) < 2 {
		t.Fatal("a fast thread was not read again")
	}
	c.mu.Lock()
	_, kept = c.threads[remoteRaw]
	c.mu.Unlock()
	if !kept {
		t.Fatal("a known thread waiting after a timeout was dropped")
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("log = %q, want nothing new while the slow threads wait", logs.String())
	}
}

// A refresh whose own time runs out stops asking: threads not read in time keep their last copy and are not backed off
// as slow, while those whose own read timed out are. Reads go out never read first (readOrder): the nine new threads
// in list order, then the known one, read when the connection came up.
func TestCodexRemoteRefreshBudgetStopsReads(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "one", remoteRaw)
	n.logger = log.New(io.Discard, "", 0)
	c.mu.Lock()
	c.readWait, c.refreshWait = time.Second, 1600*time.Millisecond
	c.mu.Unlock()
	slow := []string{remoteRaw}
	for i := range 9 {
		slow = append(slow, fmt.Sprintf("bbbbbbbb-0000-0000-0000-%012d", i))
	}
	f.Mu.Lock()
	f.Threads = slow
	f.SlowRead = map[string]bool{}
	for _, raw := range slow {
		f.SlowRead[raw] = true
	}
	f.Mu.Unlock()
	order := slices.Concat(slow[1:], slow[:1])

	before := f.ReadCounts()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	after := f.ReadCounts()
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	_, knownBackedOff := c.slow[remoteRaw]
	backedOff := len(c.slow)
	_, first := c.slow[order[0]]
	c.mu.Unlock()
	if !kept || knownBackedOff {
		t.Fatalf("known thread not read in time: kept %v, backed off %v", kept, knownBackedOff)
	}
	if backedOff != codexReadWorkers || !first {
		t.Fatalf("%d threads backed off (first %v), want the %d whose own read timed out", backedOff, first, codexReadWorkers)
	}
	for _, raw := range order[2*codexReadWorkers:] {
		if got := after[raw] - before[raw]; got != 0 {
			t.Fatalf("%s asked %d times after the refresh ran out of time", raw, got)
		}
	}
}
