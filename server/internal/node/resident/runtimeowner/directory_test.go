package runtimeowner

import (
	"errors"
	"math"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestBindAttestedWorkerEvictsStaleProcIdentityOnPIDReuse verifies that when an
// OS PID is reused by a new worker process, binding the live worker evicts any
// stale attested owner whose stored ProcIdentity no longer matches the live
// process.
func TestBindAttestedWorkerEvictsStaleProcIdentityOnPIDReuse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process identity test")
	}
	dir := New()
	h := dir.Open(NewOpenConn(nil).WithPID(os.Getpid()).WithSameUser(true).WithProcID(osproc.Identify(os.Getpid())))
	hello := runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, Instance: "inst-reuse"}
	hello.Caps.Assistant = true
	hello.Caps.InboxPolicy = true
	if _, _, err := dir.RegisterHello(h, hello, nil, &HelloClaim{builtin: true}); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	livePID := cmd.Process.Pid
	liveProcID := osproc.Identify(livePID)
	if liveProcID.Start == "" {
		t.Skip("platform does not expose process start identity")
	}
	staleProcID := liveProcID
	staleProcID.Start += "0"

	h.mu.Lock()
	if h.attestedPIDs == nil {
		h.attestedPIDs = map[string]attestedWorker{}
	}
	if h.assistantPIDs == nil {
		h.assistantPIDs = map[string]int{}
	}
	h.attestedPIDs["agy-stale-owner"] = attestedWorker{pid: livePID, procID: staleProcID}
	h.assistantPIDs["agy-stale-owner"] = livePID
	h.mu.Unlock()

	const liveSID = "agy-live-owner"
	if err := dir.BindAttestedAssistantWorker(h, liveSID, livePID, false); err != nil {
		t.Fatalf("BindAttestedAssistantWorker failed on dead ProcIdentity PID reuse: %v", err)
	}
	h.mu.Lock()
	_, staleStillPresent := h.attestedPIDs["agy-stale-owner"]
	nAtt := len(h.attestedPIDs)
	h.mu.Unlock()
	if staleStillPresent || nAtt != 1 {
		t.Fatalf("stale PID owner was not evicted: staleStillPresent=%v len=%d", staleStillPresent, nAtt)
	}
	dir.ClearAttestedWorker(h, liveSID)
	if workers := dir.AssistantWorkers(); slices.ContainsFunc(workers, func(w AssistantWorker) bool { return w.Session() == liveSID && w.PID() == livePID }) {
		t.Fatalf("ClearAttestedWorker did not remove worker: %+v", workers)
	}
}

// TestBeginReadonlyStartWithoutLauncherFallsBackToConnectionCapability covers
// an enforced read-only start where neither the request nor the runtime hello
// names a default launcher: admission must fall back to the connection's own
// negotiated enforced-readonly capability, distinguishing unanswered handshakes
// from handshakes that explicitly offered readonly=false.
func TestBeginReadonlyStartWithoutLauncherFallsBackToConnectionCapability(t *testing.T) {
	openExternal := func(enforceCap bool, replyMode string) (*Directory, *Conn) {
		t.Helper()
		dir := New()
		h := dir.Open(OpenConn{})
		hello := runtimewire.Hello{
			Runtime:   "opencode",
			Agent:     "opencode",
			Launchers: []runtimewire.Launcher{{Name: "other", Agent: "claude"}},
		}
		hello.Caps.Start = true
		hello.Caps.Assistant = true
		hello.Caps.EnforceReadonly = enforceCap
		if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		switch replyMode {
		case "offered_true":
			h.Offered(true, false)
		case "offered_false":
			h.Offered(false, false)
		case "unanswered":
			// Deliberately do not call Offered.
		}
		return dir, h
	}

	records := new(record.Store)

	// Supported + negotiated true -> allowed.
	dir, h := openExternal(true, "offered_true")
	start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(h.CurrentProfileGen(), h.CurrentCapGen()).
		WithIDs([]string{"ro-1"}).WithPredicted([]string{"ro-1"}), records)
	if !ok {
		t.Fatal("BeginReadonlyStart refused empty-launcher start on negotiated enforce_readonly connection")
	}
	dir.FinishReadonlyStart(start, false, "ro-1")

	// Handshake answered with enforce_readonly=false -> refused.
	dirFalse, hFalse := openExternal(true, "offered_false")
	if _, ok := dirFalse.BeginReadonlyStart(hFalse, NewReadonlyAsk(hFalse.CurrentProfileGen(), hFalse.CurrentCapGen()), records); ok {
		t.Fatal("BeginReadonlyStart admitted empty-launcher start when hello reply offered enforce_readonly=false")
	}

	// Handshake not yet answered (Offered never called) falls back to hello.Caps.EnforceReadonly -> allowed.
	dirUnans, hUnans := openExternal(true, "unanswered")
	startUnans, ok := dirUnans.BeginReadonlyStart(hUnans, NewReadonlyAsk(hUnans.CurrentProfileGen(), hUnans.CurrentCapGen()).
		WithIDs([]string{"ro-unans"}), records)
	if !ok {
		t.Fatal("BeginReadonlyStart refused empty-launcher start before hello reply answered despite caps.enforce_readonly")
	}
	dirUnans.FinishReadonlyStart(startUnans, false, "ro-unans")

	// Capability absent even if replied -> refused.
	dirNoCap, hNoCap := openExternal(false, "offered_true")
	if _, ok := dirNoCap.BeginReadonlyStart(hNoCap, NewReadonlyAsk(hNoCap.CurrentProfileGen(), hNoCap.CurrentCapGen()).
		WithIDs([]string{"ro-3"}), records); ok {
		t.Fatal("BeginReadonlyStart admitted empty-launcher start without enforce_readonly capability")
	}
}

// TestSnapshotIsolation verifies that mutating slices, maps, or nested pointers
// returned by snapshot accessors never mutates internal Directory or Conn state.
func TestSnapshotIsolation(t *testing.T) {
	dir := New()
	h := dir.Open(NewOpenConn(nil))
	hello := runtimewire.Hello{
		Runtime:  agyRuntimeID,
		Agent:    agyAgent,
		Name:     "Agy",
		Instance: "inst-snap",
		DataDir:  "/tmp/agy-snap",
		Launchers: []runtimewire.Launcher{{Name: "agy", Agent: agyAgent, Models: []proto.AgentModel{{
			ID: "m1", Efforts: []string{"high"}, Aliases: []string{"alias"},
			EffortModels: map[string]string{"high": "m-high"}, EffortOptions: []proto.ModelEffortOption{{ID: "high", Model: "m-high"}},
			Price:        &proto.ModelPrice{Input: 1, CacheRead: new(2.0), CacheWrite: new(3.0), CacheWrite1h: new(4.0)},
			Orchestrator: &proto.OrchestratorSpec{DefaultPlanner: "plan"},
		}}}},
		HostPIDs:      []int{101, 202},
		Package:       &runtimewire.HelloPackage{Name: "pkg-a", Hash: "h1"},
		CodexClaims:   []runtimewire.CodexClaim{{Home: "/h1", Endpoint: "ws://1"}},
		Launcher:      "agy",
		LauncherModel: "m1",
	}
	hello.Caps.Workspaces = true
	if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	forkTrue := true
	row := proto.Session{
		SessionID:    "agy-snap-1",
		Agent:        agyAgent,
		Status:       proto.StatusWorking,
		Capabilities: &proto.SessionCapabilities{Fork: true, Rewind: &forkTrue},
	}
	_, ok := dir.TakeSessionList(h, NewListPush([]proto.Session{row}).
		WithExtras(&runtimewire.RowExtras{
			Resume:           map[string][]string{"agy-snap-1": {"agy", "--resume", "1"}},
			Earlier:          map[string][]string{"agy-snap-1": {"old-tr-1"}},
			Held:             map[string][]string{"agy-snap-1": {"task-1"}},
			Threads:          map[string]string{"agy-snap-1": "thr-1"},
			AgyConversations: map[string]string{"agy-snap-1": "conv-1"},
		}).
		WithAgy(runtimewire.AgyRowExtras{
			Background: map[string][]proto.BackgroundTask{"agy-snap-1": {{ID: "bg-1", Description: "keep", ExitCode: new(7)}}},
			Native:     map[string]bool{"agy-snap-1": true},
			ACPActive:  map[string]bool{"agy-snap-1": true},
			ACPPIDs:    map[string]int{"agy-snap-1": 777},
		}), nil)
	if !ok {
		t.Fatal("TakeSessionList failed")
	}

	for _, read := range []func() []runtimewire.Launcher{h.LauncherList, func() []runtimewire.Launcher { return h.Facts().Hello().Launchers }} {
		m := read()[0].Models[0]
		m.Aliases[0], m.EffortOptions[0].Model, m.EffortModels["high"] = "bad", "bad", "bad"
		m.Price.Input, *m.Price.CacheRead, *m.Price.CacheWrite, *m.Price.CacheWrite1h = 0, 0, 0, 0
		m.Orchestrator.DefaultPlanner = "bad"
		got := read()[0].Models[0]
		if got.Aliases[0] != "alias" || got.EffortOptions[0].Model != "m-high" || got.EffortModels["high"] != "m-high" ||
			got.Price.Input != 1 || *got.Price.CacheRead != 2 || *got.Price.CacheWrite != 3 || *got.Price.CacheWrite1h != 4 ||
			got.Orchestrator.DefaultPlanner != "plan" {
			t.Fatalf("launcher mutation leaked: %+v", got)
		}
	}

	// Mutate Rows() output.
	rows := h.Rows()
	rows[0].SessionID = "mutated"
	rows[0].Capabilities.Fork = false
	*rows[0].Capabilities.Rewind = false
	if got := h.Rows(); got[0].SessionID != "agy-snap-1" || !got[0].Capabilities.Fork || !*got[0].Capabilities.Rewind {
		t.Fatalf("Rows() mutation leaked into internal state: %+v", got[0])
	}

	// Mutate Reached() output.
	_, rRows, rThreads := h.Reached()
	rRows[0].Status = proto.StatusOffline
	rThreads["agy-snap-1"] = "mutated-thread"
	rThreads["injected"] = "bad"
	_, rRows2, rThreads2 := h.Reached()
	if rRows2[0].Status != proto.StatusWorking || rThreads2["agy-snap-1"] != "thr-1" || rThreads2["injected"] != "" {
		t.Fatalf("Reached() mutation leaked: rows=%+v threads=%+v", rRows2, rThreads2)
	}

	// Mutate Facts().Hello() output.
	fh := h.Facts().Hello()
	fh.Launchers[0].Name = "bad"
	fh.Launchers[0].Models[0].ID = "bad"
	fh.Launchers[0].Models[0].Efforts[0] = "bad"
	fh.HostPIDs[0] = 999
	fh.Package.Name = "bad"
	fh.CodexClaims[0].Home = "/bad"
	fh2 := h.Facts().Hello()
	if fh2.Launchers[0].Name != "agy" || fh2.Launchers[0].Models[0].ID != "m1" ||
		fh2.Launchers[0].Models[0].Efforts[0] != "high" || fh2.HostPIDs[0] != 101 || fh2.Package.Name != "pkg-a" || fh2.CodexClaims[0].Home != "/h1" {
		t.Fatalf("Facts().Hello() mutation leaked: %+v", fh2)
	}

	// Mutate LauncherList(), EarlierOf(), BackgroundHeldOf(), ResumeArgv(), AgyCompanionRows().
	ll := h.LauncherList()
	ll[0].Name = "bad"
	if got := h.LauncherList(); got[0].Name != "agy" {
		t.Fatalf("LauncherList() mutation leaked: %+v", got)
	}
	earlier := dir.EarlierOf("agy-snap-1")
	earlier[0] = "bad"
	if got := dir.EarlierOf("agy-snap-1"); !slices.Equal(got, []string{"old-tr-1"}) {
		t.Fatalf("EarlierOf() mutation leaked: %+v", got)
	}
	held, _ := dir.BackgroundHeldOf("agy-snap-1")
	held[0] = "bad"
	if got, _ := dir.BackgroundHeldOf("agy-snap-1"); !slices.Equal(got, []string{"task-1"}) {
		t.Fatalf("BackgroundHeldOf() mutation leaked: %+v", got)
	}
	argv := h.ResumeArgv("agy-snap-1")
	argv[0] = "bad"
	if got := h.ResumeArgv("agy-snap-1"); !slices.Equal(got, []string{"agy", "--resume", "1"}) {
		t.Fatalf("ResumeArgv() mutation leaked: %+v", got)
	}
	comp := dir.AgyCompanionRows()
	cRow := comp["agy-snap-1"]
	cRow.PaneBackground[0].Description = "bad"
	*cRow.PaneBackground[0].ExitCode = 0
	comp["agy-snap-1"] = cRow
	comp["injected"] = runtimewire.AgyCompanionRow{Native: true}
	comp2 := dir.AgyCompanionRows()
	if comp2["agy-snap-1"].PaneBackground[0].Description != "keep" || *comp2["agy-snap-1"].PaneBackground[0].ExitCode != 7 || len(comp2) != 1 {
		t.Fatalf("AgyCompanionRows() mutation leaked: %+v", comp2)
	}
}

// TestAtomicSessionIDsAcrossMigration verifies that Directory.SessionIDs captures
// all connections' session IDs under a single directory lock hold so a session
// migrating (added to new conn before removed from old conn) is never dropped.
func TestAtomicSessionIDsAcrossMigration(t *testing.T) {
	dir := New()
	h1 := dir.Open(NewOpenConn(nil))
	h2 := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(h1, runtimewire.Hello{Runtime: "rt-1"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := dir.RegisterHello(h2, runtimewire.Hello{Runtime: "rt-2"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	dir.TakeSessionList(h1, NewListPush([]proto.Session{{SessionID: "s-keep"}, {SessionID: "s-only-1"}}), nil)
	dir.TakeSessionList(h2, NewListPush([]proto.Session{{SessionID: "s-only-2"}}), nil)

	// Overlapping migration under concurrent readers must never lose s-keep.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	dropped := false
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				ids := dir.SessionIDs()
				if !slices.Contains(ids, "s-keep") {
					dropped = true
					return
				}
			}
		}
	})
	for range 50 {
		dir.TakeSessionList(h2, NewListPush([]proto.Session{{SessionID: "s-only-2"}, {SessionID: "s-keep"}}), nil)
		dir.TakeSessionList(h1, NewListPush([]proto.Session{{SessionID: "s-only-1"}}), nil)
		dir.TakeSessionList(h1, NewListPush([]proto.Session{{SessionID: "s-only-1"}, {SessionID: "s-keep"}}), nil)
		dir.TakeSessionList(h2, NewListPush([]proto.Session{{SessionID: "s-only-2"}}), nil)
	}
	close(stop)
	wg.Wait()
	if dropped {
		t.Fatal("SessionIDs() missed continuously present s-keep during handoff")
	}
}

// TestRetireRevokesOwnershipAndRejectsInFlightWrites verifies RO-RETIRE, P1-9,
// and NB-14: Retire immediately revokes ownership and selection visibility,
// rejects every in-flight write, and keeps Remove able to clean up per-conn state.
func TestRetireRevokesOwnershipAndRejectsInFlightWrites(t *testing.T) {
	dir := New()
	h := dir.Open(NewOpenConn(nil))
	hello := runtimewire.Hello{
		Runtime:   opencodeRuntimeID,
		Agent:     opencodeAgent,
		Instance:  "inst-retire",
		Launchers: []runtimewire.Launcher{{Name: "opencode", Agent: opencodeAgent}},
	}
	hello.Caps.Start = true
	hello.Caps.Assistant = true
	hello.Caps.Workspaces = true
	hello.Caps.EnforceReadonly = true
	if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.Offered(true, false)
	if _, ok := dir.TakeSessionList(h, NewListPush([]proto.Session{{SessionID: "s1", Agent: opencodeAgent, Status: proto.StatusWorking}}).
		WithExtras(&runtimewire.RowExtras{
			Threads:          map[string]string{"s1": "thr-1"},
			AgyConversations: map[string]string{"s1": "conv-1"},
		}), nil); !ok {
		t.Fatal("initial TakeSessionList failed")
	}
	records := new(record.Store)
	roStart, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(h.CurrentProfileGen(), h.CurrentCapGen()).
		WithIDs([]string{"ro-inflight"}).WithPredicted([]string{"ro-inflight"}), records)
	if !ok {
		t.Fatal("BeginReadonlyStart before retire failed")
	}
	plainStart, ok := dir.BeginPlainStart(h, "plain-inflight", NewPlainAsk(h.CurrentProfileGen(), h.CurrentCapGen()).WithIDs([]string{"plain-inflight"}), records)
	if !ok {
		t.Fatal("BeginPlainStart before retire failed")
	}

	if _, allowed := dir.HostStatus(h); !allowed {
		t.Fatal("active assistant lost its tool authority")
	}
	dir.Claim(h, "before")
	if got, _, known := dir.Belongs("before"); !known || got != h || dir.OwnerOf("before") != nil {
		t.Fatal("active connection could not claim history independently of a list")
	}
	origStart := dir.BeginOriginStart(h, "tok-retire", "origin-1", "", "", "")
	guestStart := dir.BeginGuestStart(h, "guest-retire", "meeting", nil, "", "", "", "")
	if origStart == nil || guestStart == nil {
		t.Fatal("live registrations rejected")
	}

	peers := dir.Candidates()
	if len(peers) != 1 || !dir.RetireOutdated(peers[0]) {
		t.Fatal("Retire failed on active peer")
	}
	if dir.RetireOutdated(peers[0]) {
		t.Fatal("second Retire unexpectedly succeeded")
	}

	if _, allowed := dir.HostStatus(h); allowed {
		t.Fatal("retired assistant kept its tool authority")
	}
	// Selection & ownership views must immediately exclude the retired conn.
	if len(dir.Candidates()) != 0 || len(dir.Ready()) != 0 || dir.Runtime(opencodeRuntimeID) != nil {
		t.Fatalf("retired conn remained visible: peers=%d ready=%d rt=%v", len(dir.Candidates()), len(dir.Ready()), dir.Runtime(opencodeRuntimeID))
	}
	if dir.OwnerOf("s1") != nil || len(dir.RowsOfAgent(opencodeAgent)) != 0 || len(dir.CodexThreads()) != 0 || len(dir.AgyConversations()) != 0 {
		t.Fatal("retired conn retained session/thread/conversation ownership")
	}
	if dir.LauncherRuntime("opencode") != nil {
		t.Fatal("retired conn remained selectable via LauncherRuntime")
	}
	if dir.SupportsEnforcedReadonly(opencodeRuntimeID) || dir.HoldsNativeThread("s1", "thr-1") {
		t.Fatal("retired conn remained visible to capability/thread queries")
	}

	// Every in-flight write entry point must reject the retired conn.
	if _, ok := dir.TakeSessionList(h, NewListPush([]proto.Session{{SessionID: "s2"}}), nil); ok {
		t.Fatal("TakeSessionList accepted retired conn")
	}
	if _, _, ok := dir.AcceptStart(h, NewStartReply(roStart, proto.Session{SessionID: "ro-inflight"}).WithGens(h.CurrentProfileGen(), h.CurrentCapGen()), records, nil, nil); ok {
		t.Fatal("AcceptStart(ro) accepted retired conn")
	}
	if _, _, ok := dir.AcceptStart(h, NewStartReply(plainStart, proto.Session{SessionID: "plain-inflight"}).WithGens(h.CurrentProfileGen(), h.CurrentCapGen()), records, nil, nil); ok {
		t.Fatal("AcceptStart(plain) accepted retired conn")
	}
	if _, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(h.CurrentProfileGen(), h.CurrentCapGen()).WithIDs([]string{"ro-2"}), records); ok {
		t.Fatal("BeginReadonlyStart accepted retired conn")
	}
	if _, ok := dir.BeginPlainStart(h, "plain-2", NewPlainAsk(h.CurrentProfileGen(), h.CurrentCapGen()).WithIDs([]string{"plain-2"}), records); ok {
		t.Fatal("BeginPlainStart accepted retired conn")
	}
	if _, _, err := dir.RegisterHello(h, hello, nil, nil); err == nil {
		t.Fatal("RegisterHello accepted retired conn")
	}
	if dir.GrantUpdateOnly(h, runtimewire.Hello{Runtime: agyRuntimeID, Package: &runtimewire.HelloPackage{Name: "pkg"}}) {
		t.Fatal("GrantUpdateOnly accepted retired conn")
	}
	if dir.SetLaunchers(h, hello.Launchers) || dir.SetWorkspaces(h, []Workspace{NewWorkspace("w1", "/tmp", WorkspaceFolder)}) ||
		dir.SetPools(h, []runtimereg.PoolReport{{Name: "p", Limit: 1}}) || dir.SetHostPIDs(h, []int{123}) ||
		dir.SetSessionPIDs(h, map[string]int{"s1": 123}) || dir.SetAssistantPIDs(h, map[string]int{"s1": 123}, func(string) bool { return true }) ||
		dir.CompactionCheckpoint(h, "s1", "") {
		t.Fatal("metadata/compaction write accepted retired conn")
	}
	dir.Claim(h, "s-claimed")
	if got, _, known := dir.Belongs("s-claimed"); known || got != nil || dir.OwnerOf("s-claimed") != nil {
		t.Fatal("Claim accepted retired conn")
	}

	// Remove must still clean up per-conn tracking (conns entry, origin/guest starts, watches)
	// when the retired connection closes.
	if dir.BeginOriginStart(h, "late", "origin-1", "", "", "") != nil ||
		dir.BeginOriginStartTransition(h, "later", "origin-1", "", "", "") != nil ||
		dir.BeginGuestStart(h, "late", "meeting", nil, "", "", "", "") != nil {
		t.Fatal("retired connection registered another start")
	}
	dir.mu.Lock()
	_, inConnsBefore := dir.conns[h.serial]
	dir.mu.Unlock()
	if !inConnsBefore || dir.originStarts["tok-retire"] != origStart || dir.guestStarts["guest-retire"] != guestStart {
		t.Fatal("expected retired conn to remain in conns until Remove")
	}
	dir.Remove(h)
	dir.FinishReadonlyStart(roStart, false, "ro-inflight")
	dir.mu.Lock()
	_, inConnsAfter := dir.conns[h.serial]
	_, origStillTracked := dir.originStarts["tok-retire"]
	_, guestStillTracked := dir.guestStarts["guest-retire"]
	dir.mu.Unlock()
	if inConnsAfter || origStillTracked || guestStillTracked {
		t.Fatalf("Remove did not clean up retired conn state: inConns=%v origTracked=%v", inConnsAfter, origStillTracked)
	}
}

// TestLateRegisterHelloRejectedAndEmptyInstanceAllowed verifies RO-HELLO:
// superseded or removed connections cannot re-register and replace a successor,
// while initial hellos and legacy empty-instance hellos continue to work.
func TestLateRegisterHelloRejectedAndEmptyInstanceAllowed(t *testing.T) {
	dir := New()
	h1 := dir.Open(NewOpenConn(nil))
	h2 := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(h1, runtimewire.Hello{Runtime: "rt", Instance: "i1"}, nil, nil); err != nil {
		t.Fatalf("first hello failed: %v", err)
	}
	// Replace h1 with h2.
	stale, _, err := dir.RegisterHello(h2, runtimewire.Hello{Runtime: "rt", Instance: "i2"}, nil, &HelloClaim{replacements: dir.Candidates()})
	if err != nil || len(stale) != 1 || stale[0] != h1 {
		t.Fatalf("replacement failed: stale=%v err=%v", stale, err)
	}
	// Late hello on superseded h1 must fail and leave h2 in charge.
	if _, _, err := dir.RegisterHello(h1, runtimewire.Hello{Runtime: "rt", Instance: "i1"}, nil, &HelloClaim{replacements: dir.Candidates()}); err == nil {
		t.Fatal("late RegisterHello on superseded connection succeeded")
	}
	if dir.Runtime("rt") != h2 {
		t.Fatal("late RegisterHello replaced active successor")
	}

	// Removed connection cannot register hello.
	gone := dir.Open(NewOpenConn(nil))
	dir.Remove(gone)
	if _, _, err := dir.RegisterHello(gone, runtimewire.Hello{Runtime: "other"}, nil, nil); err == nil {
		t.Fatal("RegisterHello succeeded on removed connection")
	}

	// Legacy SDK empty-instance hello: initial hello and second connection both succeed without conflict.
	legacy1 := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(legacy1, runtimewire.Hello{Runtime: "legacy"}, nil, nil); err != nil {
		t.Fatalf("empty-instance first hello failed: %v", err)
	}
	legacy2 := dir.Open(NewOpenConn(nil))
	stale, _, err = dir.RegisterHello(legacy2, runtimewire.Hello{Runtime: "legacy"}, nil, nil)
	if err != nil || len(stale) != 0 || dir.Runtime("legacy") != legacy2 {
		t.Fatalf("empty-instance reconnect failed: stale=%v err=%v active=%v", stale, err, dir.Runtime("legacy"))
	}
}

// TestDisconnectOrderSupersededNeverSavesStaleAwayOrUnlisted verifies RO-LEAVE
// in both disconnect orders: when the successor disconnects first and the
// superseded old connection disconnects second, stale away rows, unlisted
// transcripts, and Codex claims are never written.
func TestDisconnectOrderSupersededNeverSavesStaleAwayOrUnlisted(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, order := range []string{"old_then_next", "next_then_old"} {
		t.Run(order, func(t *testing.T) {
			dir := NewWith(nil, nil, NewTiming().WithNow(func() time.Time { return now }))
			old := dir.Open(NewOpenConn(nil))
			if _, _, err := dir.RegisterHello(old, runtimewire.Hello{Runtime: "rt", Instance: "i1"}, nil, nil); err != nil {
				t.Fatal(err)
			}
			dir.SetCodexClaims(old, []codexclaims.Claim{{Home: "/old"}})
			dir.TakeSessionList(old, NewListPush([]proto.Session{{SessionID: "s-old", Agent: "claude", Status: proto.StatusDone}}).
				WithExtras(&runtimewire.RowExtras{
					Transcripts:  map[string]string{"s-old": "tr-old"},
					Unlisted:     map[string]bool{"u-old": true},
					UnlistedSaid: true,
				}), nil)

			next := dir.Open(NewOpenConn(nil))
			if _, _, err := dir.RegisterHello(next, runtimewire.Hello{Runtime: "rt", Instance: "i2"}, nil, &HelloClaim{replacements: dir.Candidates()}); err != nil {
				t.Fatal(err)
			}
			dir.SetCodexClaims(next, []codexclaims.Claim{{Home: "/next"}})
			dir.TakeSessionList(next, NewListPush([]proto.Session{{SessionID: "s-next", Agent: "claude", Status: proto.StatusDone}}).
				WithExtras(&runtimewire.RowExtras{
					Transcripts:  map[string]string{"s-next": "tr-next"},
					Unlisted:     map[string]bool{"u-next": true},
					UnlistedSaid: true,
				}), nil)

			if order == "old_then_next" {
				dir.Remove(old)
				if dir.OwnerOf("s-next") != next {
					t.Fatal("removing old disturbed next's ownership")
				}
				dir.Remove(next)
			} else {
				dir.Remove(next)
				dir.Remove(old)
			}

			// Only next's offline state may remain; old's stale state must never overwrite it.
			unlisted := dir.UnlistedTranscripts()
			if !unlisted["u-next"] || unlisted["u-old"] {
				t.Fatalf("UnlistedTranscripts = %v, want only u-next", unlisted)
			}
			claims := dir.HeldCodexClaims()
			if len(claims) != 1 || claims[0].Home() != "/next" {
				t.Fatalf("HeldCodexClaims = %+v, want only /next", claims)
			}
			// Check away rows directly: s-old must not appear, s-next must remain.
			dir.mu.Lock()
			awayRows := slices.Clone(dir.away["rt"].Rows)
			dir.mu.Unlock()
			if slices.ContainsFunc(awayRows, func(r proto.Session) bool { return r.SessionID == "s-old" }) {
				t.Fatalf("superseded old connection saved stale away row for s-old: %+v", awayRows)
			}
			if !slices.ContainsFunc(awayRows, func(r proto.Session) bool { return r.SessionID == "s-next" }) {
				t.Fatalf("successor next's away row for s-next was lost: %+v", awayRows)
			}
		})
	}
}

// TestProbeStateStaleCommitAndUnclaim verifies P1-10: session probe commits
// (ClaimAtGen / UnclaimPeerAtGen) reject stale generations and never clobber a
// newer owner.
func TestProbeStateStaleCommitAndUnclaim(t *testing.T) {
	dir := New()
	h := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(h, runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, DataDir: "/tmp/a"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	gen, listed, ok := dir.ProbeState(h)
	if !ok || listed {
		t.Fatalf("ProbeState = (gen=%d, listed=%v, ok=%v), want ok=true listed=false", gen, listed, ok)
	}
	// Matching gen commits claim; negative probe on an already-claimed session cannot clobber it,
	// while negative probe on an unknown session records unclaimed.
	if _, err := dir.ClaimAtGen(h, "agy-probe-1", false, gen); err != nil {
		t.Fatalf("ClaimAtGen at matching gen failed: %v", err)
	}
	if owner, _, known := dir.Belongs("agy-probe-1"); !known || owner != h {
		t.Fatalf("ClaimAtGen did not claim session: owner=%v known=%v", owner, known)
	}
	if dir.UnclaimPeerAtGen(h, "agy-probe-1", gen, false, errors.New("not found")) {
		t.Fatal("UnclaimPeerAtGen unexpectedly clobbered an already-claimed session")
	}
	if !dir.UnclaimPeerAtGen(h, "agy-probe-missing", gen, false, errors.New("not found")) {
		t.Fatal("UnclaimPeerAtGen at matching gen returned false for unknown session")
	}
	dir.mu.Lock()
	u, unclaimed := dir.unclaimed["agy-probe-missing"]
	dir.mu.Unlock()
	if !unclaimed || u.gone == nil {
		t.Fatalf("unclaimed[agy-probe-missing] = (%+v, %v), want error and true", u, unclaimed)
	}

	// Bump profileGen via InvalidateDataDir -> stale gen must fail for both claim and unclaim.
	if !dir.InvalidateDataDir(h, "/tmp/b") {
		t.Fatal("InvalidateDataDir returned false")
	}
	if _, err := dir.ClaimAtGen(h, "agy-probe-3", false, gen); err == nil {
		t.Fatal("ClaimAtGen accepted stale gen after InvalidateDataDir")
	}
	if dir.UnclaimPeerAtGen(h, "agy-probe-stale-missing", gen, false, errors.New("not found")) {
		t.Fatal("UnclaimPeerAtGen accepted stale gen after InvalidateDataDir")
	}
}

// TestAtomicLocalAgyPrefixesAndAgyPaneRenameConn verifies P1-11: LocalAgyPrefixes
// snapshots local non-daemon, non-remote Agy runtimes atomically, and
// AgyPaneRenameConn returns the matched profileGen from the same lock hold.
func TestAtomicLocalAgyPrefixesAndAgyPaneRenameConn(t *testing.T) {
	dir := New()
	local := dir.Open(NewOpenConn(nil))
	localHello := runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, DataDir: "/tmp/agy-local"}
	localHello.Caps.Rename = true
	if _, _, err := dir.RegisterHello(local, localHello, nil, nil); err != nil {
		t.Fatal(err)
	}
	dir.TakeSessionList(local, NewListPush([]proto.Session{{SessionID: "agy-1111"}}), nil)

	daemon := dir.Open(NewOpenConn(nil).WithDaemon("remote-d"))
	daemonHello := runtimewire.Hello{Runtime: "remote-d", Agent: agyAgent, DataDir: "/tmp/agy-local"}
	daemonHello.Caps.Rename = true
	if _, _, err := dir.RegisterHello(daemon, daemonHello, nil, nil); err != nil {
		t.Fatal(err)
	}

	prefixes := dir.LocalAgyPrefixes()
	if len(prefixes) != 1 || prefixes[0].Runtime() != agyRuntimeID || prefixes[0].DataDir() != "/tmp/agy-local" || prefixes[0].FirstSessionID() != "agy-1111" {
		t.Fatalf("LocalAgyPrefixes = %+v", prefixes)
	}
	gotConn, gotGen := dir.AgyPaneRenameConn("2222", "/tmp/agy-local", "/tmp/agy-local")
	if gotConn != local || gotGen != local.CurrentProfileGen() {
		t.Fatalf("AgyPaneRenameConn = (%v, %d), want (%v, %d)", gotConn, gotGen, local, local.CurrentProfileGen())
	}
}

// TestAcceptStartBindsReadonlyUnderDirectoryLock verifies RO-LOCK: AcceptStart
// invokes onReadonlyBound under Directory's internal roModeMu after releasing b.mu.
func TestAcceptStartBindsReadonlyUnderDirectoryLock(t *testing.T) {
	dir := New()
	h := dir.Open(NewOpenConn(nil))
	hello := runtimewire.Hello{Runtime: opencodeRuntimeID, Agent: opencodeAgent}
	hello.Caps.Start = true
	hello.Caps.Assistant = true
	hello.Caps.EnforceReadonly = true
	if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.Offered(true, false)
	records := new(record.Store)
	pg, cg := h.CurrentProfileGen(), h.CurrentCapGen()
	start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg).WithIDs([]string{"ro-s1"}).WithPredicted([]string{"ro-s1"}), records)
	if !ok {
		t.Fatal("BeginReadonlyStart failed")
	}
	var boundID string
	row, _, ok := dir.AcceptStart(h, NewStartReply(start, proto.Session{SessionID: "ro-s1", Status: proto.StatusWorking}).
		WithGens(pg, cg).WithCheckIDs([]string{"ro-s1"}), records, nil, func(id string) {
		boundID = id
		// Calling a Directory read inside onReadonlyBound proves b.mu was already released.
		if dir.OwnerOf(id) != h {
			t.Errorf("OwnerOf(%q) inside onReadonlyBound != h", id)
		}
	})
	dir.FinishReadonlyStart(start, ok, "ro-s1")
	if !ok || row.SessionID != "ro-s1" || boundID != "ro-s1" {
		t.Fatalf("AcceptStart = (row=%+v, ok=%v, boundID=%q)", row, ok, boundID)
	}
}

func TestSnapshotNestedRowsAndCompaction(t *testing.T) {
	b := New()
	h := b.Add(nil)
	if _, err := b.Hello(h, runtimewire.Hello{Runtime: "rt"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const id = "rt-nested"
	row := proto.Session{SessionID: id, Status: proto.StatusIdle, ToolLoop: &proto.ToolLoop{Tool: "read"},
		Capabilities:   &proto.SessionCapabilities{Model: new(true), IdleCompactIfFull: true},
		SessionPending: &proto.SessionPending{PendingPermissionMode: new("plan"), PendingSwitch: &proto.PendingSwitch{Launcher: "old"}, PendingModel: &proto.QueuedModel{Model: "m"}},
		Background:     []proto.BackgroundTask{{ExpiresAt: &now, EndedAt: &now, ExitCode: new(1)}},
		Hierarchy: &proto.SessionHierarchy{Aliases: []string{"alias"}, ReportedModels: map[string]string{"x": "m"},
			BackgroundEnded: []proto.BackgroundTask{{ExitCode: new(2)}}, Children: &proto.SessionChildren{Total: 3}},
	}
	b.SetSessions(h, []proto.Session{row})
	for _, read := range []func() proto.Session{
		func() proto.Session { rows, _ := b.AppendSessionsWithState(nil); return rows[0] },
		func() proto.Session {
			s, found, listed, closed, _, _ := h.StopFacts(id)
			if !found || !listed || closed {
				t.Fatal("missing active row in stop facts")
			}
			return s
		},
		func() proto.Session {
			s, ok := h.Row(id)
			if !ok {
				t.Fatal("missing row")
			}
			return s
		},
		func() proto.Session {
			s, owner, ok := b.RowOf(id)
			if !ok || owner != h {
				t.Fatal("missing owner")
			}
			return s
		},
		func() proto.Session { return h.Rows()[0] },
	} {
		s := read()
		s.ToolLoop.Tool = "bad"
		*s.Capabilities.Model = false
		*s.PendingPermissionMode, s.PendingSwitch.Launcher, s.PendingModel.Model = "bad", "bad", "bad"
		*s.Background[0].ExitCode = 0
		*s.Background[0].ExpiresAt, *s.Background[0].EndedAt = time.Time{}, time.Time{}
		s.Hierarchy.Aliases[0], s.Hierarchy.ReportedModels["x"] = "bad", "bad"
		*s.Hierarchy.BackgroundEnded[0].ExitCode = 0
		s.Hierarchy.Children.Total = 0
		g := read()
		if g.ToolLoop.Tool != "read" || !*g.Capabilities.Model || *g.PendingPermissionMode != "plan" || g.PendingSwitch.Launcher != "old" ||
			g.PendingModel.Model != "m" || *g.Background[0].ExitCode != 1 || g.Background[0].ExpiresAt.IsZero() || g.Background[0].EndedAt.IsZero() ||
			g.Hierarchy.Aliases[0] != "alias" || g.Hierarchy.ReportedModels["x"] != "m" || *g.Hierarchy.BackgroundEnded[0].ExitCode != 2 ||
			g.Hierarchy.Children.Total != 3 {
			t.Fatal("nested row mutation escaped snapshot")
		}
	}
	c, sent, err := b.BeginCompaction(t.Context(), h, id, true, true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	sent(nil)
	row = b.AppendSessions(nil)[0]
	row.Compaction.State = proto.CompactionFailed
	if !b.Compacting(id) || !b.AppendSessions(nil)[0].Compaction.Running() {
		t.Fatal("snapshot changed active compaction")
	}
	for _, view := range []Compaction{c, b.ActiveCompaction(id)} {
		if _, exposed := view.(interface {
			AwaitSettlement(<-chan struct{}, i18n.Lang) error
		}); exposed {
			t.Fatal("the caller can consume the directory's settlement proof")
		}
	}
	if b.SettleGeneration(h, id, "", "", false) || b.SettleGeneration(h, id, "", "wrong", true) || b.CompactionCheckpoint(h, id, "wrong") {
		t.Fatal("accepted a stale compaction result")
	}
	if !b.SettleGeneration(h, id, "", c.Generation(), true) {
		t.Fatal("matching result rejected")
	}
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	*b.AppendSessions(nil)[0].Compaction.FinishedAt = time.Time{}
	if b.AppendSessions(nil)[0].Compaction.FinishedAt.IsZero() {
		t.Fatal("snapshot changed completion time")
	}
}

func TestRetireLeaseCleanup(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		b := New()
		h := b.Add(nil)
		hello := runtimewire.Hello{Runtime: "rt", Instance: "one"}
		if _, err := b.Hello(h, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		// A starting row has a live owner but no started-session history.
		// The history-only claim exercises the last-connection cleanup separately.
		b.SetSessions(h, []proto.Session{{SessionID: "listed", Starting: true}})
		b.Claim(h, "history")
		if b.OwnerOf("listed") != h || b.OwnerOf("history") != nil {
			t.Fatal("expected one listed session and one historical claim")
		}
		if !b.RetireOutdated(b.Candidates()[0]) || b.OwnerOf("listed") != nil {
			t.Fatal("retirement did not revoke owner")
		}
		if _, _, known := b.Belongs("listed"); known {
			t.Fatal("started-session history would mask a missing retirement candidate")
		}
		want := []string{"history", "listed"}
		if takeover {
			next := b.Add(nil)
			if _, err := b.Hello(next, hello, nil, nil); err != nil {
				t.Fatal(err)
			}
			b.SetSessions(next, []proto.Session{{SessionID: "listed", Status: proto.StatusWorking}})
			b.Claim(next, "history")
			want = nil
		}
		got := b.Remove(h)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("takeover=%v released %v, want %v", takeover, got, want)
		}
		if got := b.Remove(h); len(got) != 0 {
			t.Fatalf("duplicate lease release: %v", got)
		}
	}
}

func TestOwnershipRequiresLiveReadyMember(t *testing.T) {
	b := New()
	h := b.Add(nil)
	for _, c := range []*Conn{{}, h, New().Add(nil)} {
		if _, ok := b.OwnsGen(c, "missing"); ok {
			t.Fatal("missing history granted ownership")
		}
		if _, err := b.ClaimAtGen(c, "missing", false, 0); err == nil {
			t.Fatal("unregistered or unready claim")
		}
		if b.BeginOriginStart(c, "o", "inbox", "", "", "") != nil || b.BeginGuestStart(c, "g", "meeting", nil, "", "", "", "") != nil ||
			b.MarkClosedAtGen(c, "missing", 0, true) {
			t.Fatal("unregistered or unready write")
		}
	}
	if _, err := b.Hello(h, runtimewire.Hello{Runtime: "rt"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ClaimAtGen(h, "missing", false, 1); err == nil {
		t.Fatal("wrong generation accepted")
	}
	if _, _, ok := b.Belongs("missing"); ok {
		t.Fatal("rejected claim recorded")
	}
	if _, err := b.ClaimAtGen(h, "present", false, 0); err != nil || !b.OwnsAtGen(h, "present", 0) {
		t.Fatalf("live claim failed: %v", err)
	}
}

func TestClosedHelloCannotReplaceLivePeer(t *testing.T) {
	b := New()
	left, right := net.Pipe()
	defer right.Close()
	peer := rpc.New("rt", left)
	closed := b.Add(peer)
	live := b.Add(nil)
	hello := runtimewire.Hello{Runtime: "rt", Instance: "same"}
	if _, err := b.Hello(live, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	b.SetSessions(live, []proto.Session{{SessionID: "s"}})
	peer.Close(errors.New("closed before remove"))
	if stale, _, err := b.RegisterHello(closed, hello, nil, nil); err == nil || len(stale) != 0 || b.Runtime("rt") != live || b.OwnerOf("s") != live {
		t.Fatal("closed hello displaced a live connection")
	}
	b.Remove(closed)
	if b.OwnerOf("s") != live {
		t.Fatal("late remove cleared live owner")
	}
}

func TestClosedPeerDoesNotConflictWithHello(t *testing.T) {
	b := New()
	left, right := net.Pipe()
	defer right.Close()
	peer := rpc.New("rt", left)
	h := b.Add(peer)
	if _, err := b.Hello(h, runtimewire.Hello{Runtime: "rt", Instance: "old"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	peer.Close(errors.New("closed after hello"))
	next := b.Add(nil)
	if stale, err := b.Hello(next, runtimewire.Hello{Runtime: "rt", Instance: "new"}, nil, nil); err != nil || len(stale) != 0 || b.Runtime("rt") != next {
		t.Fatalf("ended peer blocked hello: %v", err)
	}
	b.Remove(h)
	if b.Runtime("rt") != next {
		t.Fatal("late disconnect removed successor")
	}
}

func TestEngineKindsAreIsolated(t *testing.T) {
	kinds := EngineKinds()
	old := kinds[0]
	kinds[0] = "external"
	if IsEngine("external") || !IsEngine(old) || EngineRuntime(old) != old || EngineKinds()[0] != old {
		t.Fatal("enumeration changed engine policy")
	}
}

func TestSetLaunchersCapGenIdempotenceAndFieldCoverage(t *testing.T) {
	// Guard against newly added fields being forgotten in launchersEqual.
	if got := reflect.TypeFor[runtimewire.Launcher]().NumField(); got != 9 {
		t.Fatalf("runtimewire.Launcher field count = %d, want 9; update launchersEqual and this test", got)
	}
	if got := reflect.TypeFor[proto.AgentModel]().NumField(); got != 19 {
		t.Fatalf("proto.AgentModel field count = %d, want 19; update agentModelEqual and this test", got)
	}
	if got := reflect.TypeFor[proto.ModelPrice]().NumField(); got != 5 {
		t.Fatalf("proto.ModelPrice field count = %d, want 5; update modelPriceEqual and this test", got)
	}
	if got := reflect.TypeFor[proto.OrchestratorSpec]().NumField(); got != 2 {
		t.Fatalf("proto.OrchestratorSpec field count = %d, want 2; update orchestratorSpecEqual and this test", got)
	}
	if got := reflect.TypeFor[proto.ModelEffortOption]().NumField(); got != 2 {
		t.Fatalf("proto.ModelEffortOption field count = %d, want 2; verify equality coverage", got)
	}
	if got := reflect.TypeFor[proto.ServiceTier]().NumField(); got != 3 {
		t.Fatalf("proto.ServiceTier field count = %d, want 3; verify equality coverage", got)
	}

	makeFull := func() []runtimewire.Launcher {
		return []runtimewire.Launcher{{
			Name:            "agy",
			Model:           "m1",
			Agent:           agyAgent,
			PromptOptional:  true,
			AutoAccept:      true,
			DisplayName:     "Antigravity",
			PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan),
			AssistantFor:    "helper",
			Models: []proto.AgentModel{{
				OwnedBy:         "google",
				ID:              "m1",
				Name:            "Model One",
				Description:     "Primary",
				ContextWindow:   256000,
				Resolved:        "m1-resolved",
				ResolvedOffered: true,
				Default:         true,
				Efforts:         []string{"low", "high"},
				DefaultEffort:   "high",
				EffortOptions:   []proto.ModelEffortOption{{ID: "low", Model: "m1-low"}, {ID: "high", Model: "m1-high"}},
				ServiceTiers:    []proto.ServiceTier{{ID: "fast", Name: "Fast", Description: "Low latency"}},
				Custom:          true,
				NoEffort:        true,
				Price: &proto.ModelPrice{
					Input:        1.5,
					Output:       6.0,
					CacheRead:    new(0.25),
					CacheWrite:   new(1.75),
					CacheWrite1h: new(2.5),
				},
				Aliases:      []string{"m1-alias"},
				EffortModels: map[string]string{"high": "m1-high"},
				Orchestrator: &proto.OrchestratorSpec{DefaultPlanner: "planner", DefaultExecutor: "executor"},
				EdgeTier:     proto.EdgeNative,
			}},
		}}
	}

	// Nil receiver / nil conn / unready conn return false.
	var nilDir *Directory
	if nilDir.SetLaunchers(nil, nil) {
		t.Fatal("nil Directory accepted SetLaunchers")
	}
	dir := New()
	if dir.SetLaunchers(nil, nil) {
		t.Fatal("nil Conn accepted SetLaunchers")
	}
	unready := dir.Open(NewOpenConn(nil))
	if dir.SetLaunchers(unready, nil) {
		t.Fatal("unready Conn accepted SetLaunchers")
	}

	// Nil vs empty slice/map normalization must not bump capGen.
	hEmpty := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(hEmpty, runtimewire.Hello{Runtime: "rt-empty"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	gen0 := hEmpty.CurrentCapGen()
	if !dir.SetLaunchers(hEmpty, []runtimewire.Launcher{}) || hEmpty.CurrentCapGen() != gen0 {
		t.Fatalf("empty slice against nil launchers bumped capGen: got %d want %d", hEmpty.CurrentCapGen(), gen0)
	}
	if !dir.SetLaunchers(hEmpty, nil) || hEmpty.CurrentCapGen() != gen0 {
		t.Fatalf("nil slice against nil launchers bumped capGen: got %d want %d", hEmpty.CurrentCapGen(), gen0)
	}
	nilNested := []runtimewire.Launcher{{Name: "a", Models: []proto.AgentModel{{ID: "m"}}}}
	emptyNested := []runtimewire.Launcher{{Name: "a", Models: []proto.AgentModel{{
		ID:            "m",
		Efforts:       []string{},
		EffortOptions: []proto.ModelEffortOption{},
		ServiceTiers:  []proto.ServiceTier{},
		Aliases:       []string{},
		EffortModels:  map[string]string{},
	}}}}
	if !dir.SetLaunchers(hEmpty, nilNested) || hEmpty.CurrentCapGen() != gen0+1 {
		t.Fatalf("initial non-empty launchers did not bump capGen: got %d want %d", hEmpty.CurrentCapGen(), gen0+1)
	}
	if !dir.SetLaunchers(hEmpty, emptyNested) || hEmpty.CurrentCapGen() != gen0+1 {
		t.Fatalf("empty nested slices/maps against nil bumped capGen: got %d want %d", hEmpty.CurrentCapGen(), gen0+1)
	}

	// Full launcher equality + clone isolation + every single field mutation.
	h := dir.Open(NewOpenConn(nil))
	if _, _, err := dir.RegisterHello(h, runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, Launchers: makeFull()}, nil, nil); err != nil {
		t.Fatal(err)
	}
	baseGen := h.CurrentCapGen()
	if !dir.SetLaunchers(h, makeFull()) {
		t.Fatal("SetLaunchers rejected identical active launchers")
	}
	if got := h.CurrentCapGen(); got != baseGen {
		t.Fatalf("identical SetLaunchers bumped capGen from %d to %d", baseGen, got)
	}

	// NaN float prices remain reflexive and do not spuriously bump capGen.
	nanList := makeFull()
	nanList[0].Models[0].Price.Input = math.NaN()
	nanList[0].Models[0].Price.CacheRead = new(math.NaN())
	if !dir.SetLaunchers(h, nanList) || h.CurrentCapGen() != baseGen+1 {
		t.Fatalf("NaN price update did not bump capGen: got %d want %d", h.CurrentCapGen(), baseGen+1)
	}
	nanRepeat := makeFull()
	nanRepeat[0].Models[0].Price.Input = math.NaN()
	nanRepeat[0].Models[0].Price.CacheRead = new(math.NaN())
	if !dir.SetLaunchers(h, nanRepeat) || h.CurrentCapGen() != baseGen+1 {
		t.Fatalf("repeated NaN price bumped capGen: got %d want %d", h.CurrentCapGen(), baseGen+1)
	}

	// Restore baseline before mutating every field individually.
	if !dir.SetLaunchers(h, makeFull()) {
		t.Fatal("failed restoring full launchers")
	}
	mutations := []struct {
		name   string
		mutate func([]runtimewire.Launcher) []runtimewire.Launcher
	}{
		{"Launcher.Name", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Name = "other"; return l }},
		{"Launcher.Model", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Model = "m2"; return l }},
		{"Launcher.Agent", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Agent = "claude"; return l }},
		{"Launcher.PromptOptional", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].PromptOptional = false; return l }},
		{"Launcher.AutoAccept", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].AutoAccept = false; return l }},
		{"Launcher.DisplayName", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].DisplayName = "Other"; return l }},
		{"Launcher.PermissionModes", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault)
			return l
		}},
		{"Launcher.AssistantFor", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].AssistantFor = ""; return l }},
		{"Launcher.Models.len", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models = nil; return l }},
		{"Launcher.order", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			return append(l, runtimewire.Launcher{Name: "second", Agent: agyAgent})
		}},
		{"Model.OwnedBy", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].OwnedBy = "other"; return l }},
		{"Model.ID", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].ID = "m2"; return l }},
		{"Model.Name", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Name = "Model Two"; return l }},
		{"Model.Description", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Description = "Other"; return l }},
		{"Model.ContextWindow", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].ContextWindow = 128000; return l }},
		{"Model.Resolved", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Resolved = "m2-r"; return l }},
		{"Model.ResolvedOffered", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].ResolvedOffered = false
			return l
		}},
		{"Model.Default", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Default = false; return l }},
		{"Model.Efforts.order", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].Efforts = []string{"high", "low"}
			return l
		}},
		{"Model.DefaultEffort", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].DefaultEffort = "low"; return l }},
		{"Model.EffortOptions", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].EffortOptions[0].Model = "changed"
			return l
		}},
		{"Model.ServiceTiers", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].ServiceTiers[0].Description = "Other"
			return l
		}},
		{"Model.Custom", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Custom = false; return l }},
		{"Model.NoEffort", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].NoEffort = false; return l }},
		{"Model.Price.nil", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Price = nil; return l }},
		{"Model.Price.Input", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Price.Input = 2.0; return l }},
		{"Model.Price.Output", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Price.Output = 7.0; return l }},
		{"Model.Price.CacheRead.nil", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Price.CacheRead = nil; return l }},
		{"Model.Price.CacheRead.val", func(l []runtimewire.Launcher) []runtimewire.Launcher { *l[0].Models[0].Price.CacheRead = 0.5; return l }},
		{"Model.Price.CacheWrite.val", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			*l[0].Models[0].Price.CacheWrite = 2.0
			return l
		}},
		{"Model.Price.CacheWrite1h.nil", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].Price.CacheWrite1h = nil
			return l
		}},
		{"Model.Aliases", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].Aliases = []string{"other"}
			return l
		}},
		{"Model.EffortModels", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].EffortModels["high"] = "other"
			return l
		}},
		{"Model.Orchestrator.nil", func(l []runtimewire.Launcher) []runtimewire.Launcher { l[0].Models[0].Orchestrator = nil; return l }},
		{"Model.Orchestrator.Executor", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].Orchestrator.DefaultExecutor = "other"
			return l
		}},
		{"Model.EdgeTier", func(l []runtimewire.Launcher) []runtimewire.Launcher {
			l[0].Models[0].EdgeTier = proto.EdgeBridgedStable
			return l
		}},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			// Reset to canonical baseline first.
			if !dir.SetLaunchers(h, makeFull()) {
				t.Fatal("reset SetLaunchers returned false")
			}
			before := h.CurrentCapGen()
			changed := tc.mutate(makeFull())
			if !dir.SetLaunchers(h, changed) {
				t.Fatal("mutated SetLaunchers returned false")
			}
			after := h.CurrentCapGen()
			if after != before+1 {
				t.Fatalf("mutation %s: capGen=%d, want %d", tc.name, after, before+1)
			}
			// Mutating the caller's slice after SetLaunchers must not alias Conn state.
			if len(changed) > 0 {
				changed[0].Name = "caller-mutated"
			}
			if !dir.SetLaunchers(h, tc.mutate(makeFull())) || h.CurrentCapGen() != after {
				t.Fatalf("repeated identical mutated launchers bumped capGen or caller mutation leaked: got %d want %d", h.CurrentCapGen(), after)
			}
		})
	}
}

func TestSetLaunchersReadonlyAcceptStartAndForkWithCapGen(t *testing.T) {
	openRO := func() (*Directory, *Conn, []runtimewire.Launcher) {
		dir := New()
		h := dir.Open(NewOpenConn(nil))
		initial := []runtimewire.Launcher{{
			Name:  opencodeRuntimeID,
			Agent: opencodeAgent,
			Model: "m1",
			Models: []proto.AgentModel{{
				ID:      "m1",
				Name:    "Model 1",
				Default: true,
				Efforts: []string{"low", "high"},
			}},
		}}
		hello := runtimewire.Hello{
			Runtime:   opencodeRuntimeID,
			Agent:     opencodeAgent,
			Launchers: initial,
		}
		hello.Caps.Start = true
		hello.Caps.Assistant = true
		hello.Caps.EnforceReadonly = true
		if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
			t.Fatal(err)
		}
		h.Offered(true, false)
		return dir, h, initial
	}

	t.Run("unchanged SetLaunchers during AcceptStart succeeds", func(t *testing.T) {
		dir, h, initial := openRO()
		records := new(record.Store)
		pg, cg := h.CurrentProfileGen(), h.CurrentCapGen()
		start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg).WithIDs([]string{"ro-1"}).WithPredicted([]string{"ro-1"}), records)
		if !ok {
			t.Fatal("BeginReadonlyStart failed")
		}
		// Identical launchers advertisement arrives while start is in flight.
		if !dir.SetLaunchers(h, initial) {
			t.Fatal("SetLaunchers rejected identical launchers")
		}
		if h.CurrentCapGen() != cg {
			t.Fatalf("capGen changed on identical launchers: got %d want %d", h.CurrentCapGen(), cg)
		}
		row, _, accepted := dir.AcceptStart(h, NewStartReply(start, proto.Session{SessionID: "ro-1", Status: proto.StatusWorking}).
			WithGens(pg, cg).WithCheckIDs([]string{"ro-1"}), records, nil, nil)
		dir.FinishReadonlyStart(start, accepted, "ro-1")
		if !accepted || row.SessionID != "ro-1" {
			t.Fatalf("AcceptStart failed after unchanged SetLaunchers: accepted=%v row=%+v", accepted, row)
		}
	})

	t.Run("changed SetLaunchers during AcceptStart fails closed", func(t *testing.T) {
		dir, h, initial := openRO()
		records := new(record.Store)
		pg, cg := h.CurrentProfileGen(), h.CurrentCapGen()
		start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg).WithIDs([]string{"ro-2"}).WithPredicted([]string{"ro-2"}), records)
		if !ok {
			t.Fatal("BeginReadonlyStart failed")
		}
		changed := []runtimewire.Launcher{initial[0].Clone()}
		changed[0].PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)
		if !dir.SetLaunchers(h, changed) {
			t.Fatal("SetLaunchers rejected changed launchers")
		}
		if h.CurrentCapGen() != cg+1 {
			t.Fatalf("capGen did not increment on changed launchers: got %d want %d", h.CurrentCapGen(), cg+1)
		}
		_, _, accepted := dir.AcceptStart(h, NewStartReply(start, proto.Session{SessionID: "ro-2", Status: proto.StatusWorking}).
			WithGens(pg, cg).WithCheckIDs([]string{"ro-2"}), records, nil, nil)
		dir.FinishReadonlyStart(start, accepted, "ro-2")
		if accepted {
			t.Fatal("AcceptStart unexpectedly succeeded after changed SetLaunchers bumped capGen")
		}
	})

	t.Run("AcceptForkID succeeds on unchanged SetLaunchers and fails closed on changed", func(t *testing.T) {
		dir, h, initial := openRO()
		records := new(record.Store)
		pg, cg := h.CurrentProfileGen(), h.CurrentCapGen()
		start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg).WithIDs([]string{"ro-fork-ok"}).WithPredicted([]string{"ro-fork-ok"}), records)
		if !ok {
			t.Fatal("BeginReadonlyStart failed")
		}
		if !dir.SetLaunchers(h, initial) {
			t.Fatal("SetLaunchers failed")
		}
		err := dir.AcceptForkID(h, "ro-fork-ok", false, pg, cg, start, nil, nil, nil)
		dir.FinishReadonlyStart(start, err == nil, "ro-fork-ok")
		if err != nil {
			t.Fatalf("AcceptForkID failed after unchanged SetLaunchers: %v", err)
		}

		cg2 := h.CurrentCapGen()
		start2, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg2).WithIDs([]string{"ro-fork-fail"}).WithPredicted([]string{"ro-fork-fail"}), records)
		if !ok {
			t.Fatal("second BeginReadonlyStart failed")
		}
		changed := []runtimewire.Launcher{initial[0].Clone()}
		changed[0].Model = "m2"
		if !dir.SetLaunchers(h, changed) {
			t.Fatal("SetLaunchers failed")
		}
		err = dir.AcceptForkID(h, "ro-fork-fail", false, pg, cg2, start2, nil, nil, nil)
		dir.FinishReadonlyStart(start2, err == nil, "ro-fork-fail")
		if err == nil {
			t.Fatal("AcceptForkID unexpectedly succeeded after changed SetLaunchers bumped capGen")
		}
	})
}

func TestSetLaunchersConcurrentRace(t *testing.T) {
	dir := New()
	h := dir.Open(NewOpenConn(nil))
	base := []runtimewire.Launcher{{
		Name:   opencodeRuntimeID,
		Agent:  opencodeAgent,
		Model:  "m1",
		Models: []proto.AgentModel{{ID: "m1", Name: "M1", Efforts: []string{"low"}}},
	}}
	alt := []runtimewire.Launcher{{
		Name:   opencodeRuntimeID,
		Agent:  opencodeAgent,
		Model:  "m2",
		Models: []proto.AgentModel{{ID: "m2", Name: "M2", Efforts: []string{"high"}}},
	}}
	hello := runtimewire.Hello{Runtime: opencodeRuntimeID, Agent: opencodeAgent, Launchers: base}
	hello.Caps.Start = true
	hello.Caps.Assistant = true
	hello.Caps.EnforceReadonly = true
	if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
		t.Fatal(err)
	}
	h.Offered(true, false)
	records := new(record.Store)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 100 {
				if g%2 == 0 {
					dir.SetLaunchers(h, base)
				} else if i%2 == 0 {
					dir.SetLaunchers(h, alt)
				} else {
					dir.SetLaunchers(h, base)
				}
				_ = h.Facts()
				_ = h.LauncherList()
				pg, cg := h.CurrentProfileGen(), h.CurrentCapGen()
				if start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, cg), records); ok {
					dir.FinishReadonlyStart(start, false, "")
				}
			}
		})
	}
	wg.Wait()
}
