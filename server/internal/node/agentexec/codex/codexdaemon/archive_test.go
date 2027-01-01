package codexdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubOpaqueHomes struct {
	budget time.Duration
	index  func(home string, deadline time.Time) bool
}

func (s stubOpaqueHomes) CodexHomeListBudget() time.Duration       { return s.budget }
func (s stubOpaqueHomes) CodexHomeReadable(string, time.Time) bool { return true }
func (s stubOpaqueHomes) IndexCodexHome(home string, deadline time.Time) bool {
	if s.index != nil {
		return s.index(home, deadline)
	}
	return true
}

type stubOpenFilesActivity struct {
	files map[int][]string
	ok    bool
}

func (s stubOpenFilesActivity) CodexHookTurnIn(string) bool { return false }
func (s stubOpenFilesActivity) OpenFiles([]codexdiscovery.Process) (map[int][]string, bool) {
	return s.files, s.ok
}
func (s stubOpenFilesActivity) RecentRollouts(string) ([]string, bool) { return nil, true }
func (s stubOpenFilesActivity) OpenRolloutTurn(string, os.FileInfo) bool {
	return false
}
func (s stubOpenFilesActivity) DaemonCLI() string { return "" }

func writeRealRolloutHeader(t *testing.T, path, threadID, parentID, cwd string) {
	t.Helper()
	var line string
	if parentID != "" {
		line = fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"parent_thread_id":%q,"cwd":%q}}`+"\n", threadID, parentID, cwd)
	} else {
		line = fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}`+"\n", threadID, cwd)
	}
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOpaqueUnheldFailClosedBoundaries(t *testing.T) {
	r := remoteTestNode(t)
	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-ext"), r.home)
	if err := os.MkdirAll(extHome, 0o700); err != nil {
		t.Fatal(err)
	}
	r.Configure(proto.CodexConfig{Homes: []string{extHome}})
	legacy := r.LegacyHome()
	opaqueID := codexhome.SourceID(extHome, remoteRaw, legacy)
	if !codexhome.IsOpaqueSourceID(opaqueID) {
		t.Fatalf("expected valid opaque ID, got %q", opaqueID)
	}

	homeOK := true
	r.homes = stubOpaqueHomes{
		budget: time.Second,
		index:  func(home string, _ time.Time) bool { return homeOK },
	}

	runtimeHeld := false
	lockHeld := func(Source) bool { return false }
	var writersOverride func(Source) (bool, bool)

	check := func() bool {
		return r.OpaqueUnheld(context.Background(), opaqueID, nil,
			func(leg string, homes []string) bool { return runtimeHeld },
			lockHeld, writersOverride)
	}

	// Unhanded hub inventory must fail closed.
	if check() {
		t.Fatal("expected unhanded registry to fail closed")
	}
	r.Handed()
	if !check() {
		t.Fatal("expected clean unregistered opaque ID to confirm unheld")
	}

	// Malformed IDs always fail closed.
	if r.OpaqueUnheld(context.Background(), "c0de-short", nil, nil, lockHeld, nil) {
		t.Fatal("malformed opaque ID must fail closed")
	}

	// Runtime hold fails closed.
	runtimeHeld = true
	if check() {
		t.Fatal("runtime hold must fail closed")
	}
	runtimeHeld = false

	// Unreadable/failing external home index fails closed.
	homeOK = false
	if check() {
		t.Fatal("unreadable external home must fail closed")
	}
	homeOK = true

	// Lock files in <extHome>/thread-writer-locks: unrelated lock passes, matching lock fails closed.
	lockDir := filepath.Join(extHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, remoteOther+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lockHeld = func(src Source) bool { return src.Thread() == remoteRaw }
	if !check() {
		t.Fatal("unrelated writer lock should not block")
	}
	if err := os.WriteFile(filepath.Join(lockDir, remoteRaw+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if check() {
		t.Fatal("matching writer lock must fail closed")
	}
	if err := os.Remove(filepath.Join(lockDir, remoteRaw+".lock")); err != nil {
		t.Fatal(err)
	}
	lockHeld = func(Source) bool { return false }

	// Writers override seam and process scan boundaries.
	writersOverride = func(Source) (bool, bool) { return false, true }
	if check() {
		t.Fatal("active writer override must fail closed")
	}
	writersOverride = nil

	// Incomplete process scan fails closed.
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, false })
	if check() {
		t.Fatal("incomplete process scan must fail closed")
	}
	// Unattributed CLI in external home fails closed.
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 424242, Home: extHome}}, true
	})
	if check() {
		t.Fatal("unattributed external-home CLI process must fail closed")
	}
	// Stdio app-server in external home fails closed.
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 424242, Home: extHome, Endpoint: "stdio://"}}, true
	})
	if check() {
		t.Fatal("stdio app-server in external home must fail closed")
	}
	// Unconnected shared app-server in external home fails closed.
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 424242, Home: extHome, Endpoint: "ws://127.0.0.1:19999"}}, true
	})
	if check() {
		t.Fatal("unconnected shared app-server in external home must fail closed")
	}
	// Unrelated legacy-home CLI does not block external opaque session.
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 424242, Home: legacy}}, true
	})
	if !check() {
		t.Fatal("unrelated legacy-home CLI should not block external opaque session")
	}
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, true })

	// Offline configured remote server fails closed.
	cfg := r.Inventory()
	offline := cfg
	offline.Servers = []proto.CodexServer{{ID: "offline-ext", Home: extHome, Endpoint: "ws://127.0.0.1:1"}}
	r.Configure(offline)
	if check() {
		t.Fatal("offline remote server must fail closed")
	}
	r.mu.Lock()
	r.config.Servers = nil
	r.mu.Unlock()
	if !check() {
		t.Fatal("clearing offline server should recover")
	}

	// Connected remote server on external home: unrelated thread passes (including matching process endpoint),
	// while an unlisted matching thread fails closed.
	srv, remote := connectRemoteFixture(t, r, extHome, "ext-peer", remoteOther)
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 424242, Home: extHome, Endpoint: remote.Spec().Endpoint}}, true
	})
	if !check() {
		t.Fatal("connected external remote with unrelated thread should pass")
	}
	srv.Mu.Lock()
	srv.Threads = append(srv.Threads, remoteRaw)
	srv.Mu.Unlock()
	if check() {
		t.Fatal("unlisted matching thread on connected external remote must fail closed")
	}
	srv.Mu.Lock()
	srv.Threads = []string{remoteOther}
	srv.Mu.Unlock()
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, true })
	if !check() {
		t.Fatal("removing matching thread from remote should pass")
	}

	// Blocked codex directories fail closed for unregistered opaque IDs.
	r.SetBlockedDirs([]string{filepath.Join(t.TempDir(), "blocked")})
	if check() {
		t.Fatal("blocked codex dirs must fail closed for unregistered opaque IDs")
	}
	r.SetBlockedDirs(nil)
	if !check() {
		t.Fatal("clearing blocked dirs should pass")
	}

	// Registered source in registry fails closed on the unregistered opaque path.
	if got := r.Register(extHome, remoteRaw, ""); got != opaqueID {
		t.Fatalf("Register = %q, want %q", got, opaqueID)
	}
	if check() {
		t.Fatal("registered opaque ID must fail closed on unregistered opaque check")
	}
}

// P0 #1: Pruning an auto-discovered external home must not erase the identity mapping needed
// to match a retained away-runtime raw thread ID against the opaque c0de- ID.
func TestOpaqueUnheldPrunedHomeRetainsRuntimeHold(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	r.homes = stubOpaqueHomes{budget: time.Second}

	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-auto"), r.home)
	if err := os.MkdirAll(extHome, 0o700); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.config.Homes = append(r.config.Homes, extHome)
	r.autoHomes[extHome] = true
	r.mu.Unlock()

	opaqueID := r.Register(extHome, remoteRaw, "")
	if !codexhome.IsOpaqueSourceID(opaqueID) {
		t.Fatalf("Register = %q, want opaque c0de- ID", opaqueID)
	}

	// Delete extHome and retire it via pruneStaleCodexHomes while a disconnected runtime still holds remoteRaw.
	if err := os.RemoveAll(extHome); err != nil {
		t.Fatal(err)
	}
	if !r.pruneStaleCodexHomes(time.Now().Add(2*time.Hour), true, nil) {
		t.Fatal("expected pruneStaleCodexHomes to retire vanished auto-discovered home")
	}
	if _, stillRegistered := r.Source(opaqueID); stillRegistered {
		t.Fatal("expected pruned home thread to be unregistered")
	}

	awayHeld := true
	runtimeHeld := func(legacy string, homes []string) bool {
		if !awayHeld {
			return false
		}
		return codexhome.OpaqueThreadMatcher(opaqueID, legacy, homes)(remoteRaw)
	}
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, runtimeHeld, func(Source) bool { return false }, nil) {
		t.Fatal("pruned external home must still match retained away-runtime raw thread and fail closed")
	}
	awayHeld = false
	if !r.OpaqueUnheld(context.Background(), opaqueID, nil, runtimeHeld, func(Source) bool { return false }, nil) {
		t.Fatal("expected stop proof to pass once runtime hold clears")
	}
}

// P0 #2: A live CLI process in an uncatalogued external home (not yet in r.config.Homes) with a
// non-empty OpenFiles list for another thread must fail closed (never bypassing writer-lock or
// rollout completeness for that uncatalogued home).
func TestOpaqueUnheldUncataloguedProcessHomeAndNonEmptyOpenFiles(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	r.homes = stubOpaqueHomes{budget: time.Second}

	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-known"), r.home)
	untrackedHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-new"), r.home)
	for _, h := range []string{extHome, untrackedHome} {
		if err := os.MkdirAll(filepath.Join(h, "sessions", "2026", "01", "01"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.Configure(proto.CodexConfig{Homes: []string{extHome}})
	legacy := r.LegacyHome()

	// Case 1: uncatalogued external home has a live CLI holding another thread's rollout AND target's .lock.
	untrackedOpaque := codexhome.SourceID(untrackedHome, remoteRaw, legacy)
	untrackedOtherRollout := filepath.Join(untrackedHome, "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+remoteOther+".jsonl")
	writeRealRolloutHeader(t, untrackedOtherRollout, remoteOther, "", r.home)
	untrackedLockDir := filepath.Join(untrackedHome, "thread-writer-locks")
	if err := os.MkdirAll(untrackedLockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untrackedLockDir, remoteRaw+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 5151, Home: untrackedHome}}, true
	})
	r.activity = stubOpenFilesActivity{files: map[int][]string{5151: {untrackedOtherRollout}}, ok: true}
	if r.OpaqueUnheld(context.Background(), untrackedOpaque, nil, nil, func(src Source) bool { return src.Thread() == remoteRaw }, nil) {
		t.Fatal("live CLI in uncatalogued external home with non-empty OpenFiles must fail closed")
	}

	// Case 2: catalogued external home with live CLI holding another thread's rollout (non-empty OpenFiles):
	// passes when target lock is absent, fails closed when target lock is held or target rollout is open.
	knownOpaque := codexhome.SourceID(extHome, remoteRaw, legacy)
	knownOtherRollout := filepath.Join(extHome, "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+remoteOther+".jsonl")
	writeRealRolloutHeader(t, knownOtherRollout, remoteOther, "", r.home)
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{PID: 6161, Home: extHome}}, true
	})
	r.activity = stubOpenFilesActivity{files: map[int][]string{6161: {knownOtherRollout}}, ok: true}
	if !r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("attributed CLI for unrelated thread in catalogued home with no target lock should pass")
	}

	// Holding target lock in catalogued home fails closed even though OpenFiles only lists the unrelated rollout.
	knownLockDir := filepath.Join(extHome, "thread-writer-locks")
	if err := os.MkdirAll(knownLockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(knownLockDir, remoteRaw+".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(src Source) bool { return src.Thread() == remoteRaw }, nil) {
		t.Fatal("held target lock in catalogued home must fail closed")
	}
	if err := os.Remove(filepath.Join(knownLockDir, remoteRaw+".lock")); err != nil {
		t.Fatal(err)
	}

	// Round 3 P1 #4: Place open rollout files under extHome outside sessions/ and archived_sessions/
	// traversal so opaqueHomesComplete does not short-circuit and failures come strictly from
	// opaqueWritersClear's ResolveRolloutThreadStrict branch.
	openOnlyDir := filepath.Join(extHome, "tmp_open")
	if err := os.MkdirAll(openOnlyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	openUnrelated := filepath.Join(openOnlyDir, "rollout-2026-01-01T00-00-00-"+remoteOther+".jsonl")
	writeRealRolloutHeader(t, openUnrelated, remoteOther, "", r.home)
	r.activity = stubOpenFilesActivity{files: map[int][]string{6161: {openUnrelated}}, ok: true}
	if !r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("precondition failed: open unrelated rollout outside sessions/ should pass")
	}

	openTargetCont := filepath.Join(openOnlyDir, "rollout-2026-01-01T00-00-01-"+remoteOther+"_"+remoteRaw+".jsonl")
	writeRealRolloutHeader(t, openTargetCont, remoteRaw, remoteOther, r.home)
	r.activity = stubOpenFilesActivity{files: map[int][]string{6161: {openTargetCont}}, ok: true}
	if r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("open continuation rollout whose header matches target opaque ID must fail closed in opaqueWritersClear")
	}

	openTruncated := filepath.Join(openOnlyDir, "rollout-2026-01-01T00-00-02-"+remoteOther+".jsonl")
	if err := os.WriteFile(openTruncated, []byte(`{"type":"session_meta"`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.activity = stubOpenFilesActivity{files: map[int][]string{6161: {openTruncated}}, ok: true}
	if r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("open rollout with truncated header must fail closed in opaqueWritersClear")
	}

	openMalformedCwd := filepath.Join(openOnlyDir, "rollout-2026-01-01T00-00-03-"+remoteOther+".jsonl")
	if err := os.WriteFile(openMalformedCwd, []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":123}}`+"\n", remoteRaw)), 0o600); err != nil {
		t.Fatal(err)
	}
	r.activity = stubOpenFilesActivity{files: map[int][]string{6161: {openMalformedCwd}}, ok: true}
	if r.OpaqueUnheld(context.Background(), knownOpaque, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("open rollout with malformed cwd but matching header thread ID must fail closed in opaqueWritersClear")
	}
}

// Round 3 P0 #1: The second disk/lock verification must run BEFORE the final runtime/peer snapshot,
// so a runtime hold or remote disconnect arriving during the second disk/lock check is caught.
func TestOpaqueUnheldFinalSnapshotCatchesConcurrentHoldDuringSecondDiskCheck(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	r.homes = stubOpaqueHomes{budget: time.Second}

	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-race"), r.home)
	if err := os.MkdirAll(extHome, 0o700); err != nil {
		t.Fatal(err)
	}
	r.Configure(proto.CodexConfig{Homes: []string{extHome}})
	legacy := r.LegacyHome()
	opaqueID := codexhome.SourceID(extHome, remoteRaw, legacy)

	// Subcase 1: runtime hold appears during the second writer-lock check -> final snapshot must catch it.
	runtimeHeld := false
	lockCalls := 0
	if r.OpaqueUnheld(context.Background(), opaqueID, nil,
		func(string, []string) bool { return runtimeHeld },
		func(Source) bool {
			lockCalls++
			if lockCalls == 2 {
				runtimeHeld = true
			}
			return false
		}, nil) {
		t.Fatal("runtime hold arriving during second disk/lock check must be caught by final snapshot")
	}
	if lockCalls != 2 {
		t.Fatalf("expected 2 lock checks before final snapshot, got %d", lockCalls)
	}

	// Subcase 2: remote peer disconnects during the second writer-lock check -> final snapshot must catch it.
	_, remote := connectRemoteFixture(t, r, extHome, "ext-peer", remoteOther)
	lockCalls = 0
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil,
		func(Source) bool {
			lockCalls++
			if lockCalls == 2 {
				r.mu.Lock()
				delete(r.remotes, remote.Spec().ID)
				r.mu.Unlock()
			}
			return false
		}, nil) {
		t.Fatal("remote disconnect during second disk/lock check must be caught by final snapshot")
	}
	if lockCalls != 2 {
		t.Fatalf("expected 2 lock checks before final snapshot, got %d", lockCalls)
	}
}

// P0 #3: Stop proof must fail closed on unreadable sessions/archived_sessions subdirs and must
// not reuse HomeIndex KnownAbsent (up to 60s) or OpaqueLookup negative caches when a directory
// and rollout reappear before cache expiry.
func TestOpaqueUnheldFreshRolloutAbsenceIgnoresNegativeCachesAndReadErrors(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	r.homes = stubOpaqueHomes{budget: time.Second}

	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-ext"), r.home)
	r.Configure(proto.CodexConfig{Homes: []string{extHome}})
	legacy := r.LegacyHome()
	opaqueID := codexhome.SourceID(extHome, remoteRaw, legacy)

	// Counterexample B: cache extHome as KnownAbsent (60s backoff) and cache a negative OpaqueLookup miss,
	// then restore extHome and a matching rollout BEFORE the negative caches expire.
	ok, absent, _ := r.index.Scan(extHome, time.Now().Add(time.Second), func(_ *codexhome.ScanRun, _ int) (time.Duration, bool, bool) {
		return 60 * time.Second, true, true
	}, nil)
	if !ok || !absent || !r.index.KnownAbsent(extHome) {
		t.Fatalf("expected extHome cached KnownAbsent, got ok=%t absent=%t knownAbsent=%t", ok, absent, r.index.KnownAbsent(extHome))
	}
	lookup := codexhistory.NewOpaqueLookup()
	if got, complete := r.ResolveOpaqueTranscript(opaqueID, lookup, nil, nil); got != "" || !complete {
		t.Fatalf("ordinary history lookup during KnownAbsent = (%q, %t), want (\"\", true)", got, complete)
	}

	// Restore extHome + matching rollout (real session_meta header) while KnownAbsent is still cached.
	dayDir := filepath.Join(extHome, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+remoteRaw+".jsonl")
	writeRealRolloutHeader(t, rollout, remoteRaw, "", r.home)
	if !r.index.KnownAbsent(extHome) {
		t.Fatal("precondition failed: KnownAbsent expired before probe")
	}
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("restored rollout under KnownAbsent-cached home must fail closed")
	}

	// Remove matching rollout: now clean home confirms unheld (and stale KnownAbsent is cleared).
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	if !r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("expected clean restored home without matching rollout to confirm unheld")
	}
	if r.index.KnownAbsent(extHome) {
		t.Fatal("expected stale KnownAbsent to be forgotten after home reappeared")
	}

	// Counterexample A: home root is stat-able, but archived_sessions / sessions cannot be read.
	archivedBad := filepath.Join(extHome, "archived_sessions")
	if err := os.WriteFile(archivedBad, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("unreadable archived_sessions (ENOTDIR) must fail closed")
	}
	if err := os.Remove(archivedBad); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(dayDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dayDir, 0o700) })
		if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
			t.Fatal("chmod 000 sessions subdirectory must fail closed")
		}
		if err := os.Chmod(dayDir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if !r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("restored readable sessions directory should pass")
	}
}

// P1 #4 / P2 #4: ListLoadedThreads must enforce the 1000-page pagination budget matching nodekit.LoadedForUpdate.
func TestListLoadedThreadsEnforces1000PageBudget(t *testing.T) {
	pages := 0
	call := func(_ context.Context, method string, _ any, reply any) error {
		if method != "thread/loaded/list" {
			return fmt.Errorf("unexpected method %s", method)
		}
		pages++
		raw := fmt.Sprintf(`{"data":[],"nextCursor":"cursor-%d"}`, pages)
		return json.Unmarshal([]byte(raw), reply)
	}
	if _, err := ListLoadedThreads(context.Background(), call); err == nil {
		t.Fatal("expected ListLoadedThreads to reject >1000 pages")
	}
	if pages != 1000 {
		t.Fatalf("pages = %d, want 1000", pages)
	}
}

// Round 2 P0 #3: An auto-discovered external home retired after 24h idle while its directory,
// rollout, or writer lock still exists on disk must fail closed without re-registering the home.
func TestOpaqueUnheldPrunedIdleHomeStillOnDiskChecksRolloutAndLockReadOnly(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	indexed := map[string]int{}
	r.homes = stubOpaqueHomes{
		budget: time.Second,
		index: func(home string, _ time.Time) bool {
			indexed[home]++
			return true
		},
	}

	extHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-idle"), r.home)
	dayDir := filepath.Join(extHome, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+remoteRaw+".jsonl")
	writeRealRolloutHeader(t, rollout, remoteRaw, "", r.home)
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{rollout, dayDir, filepath.Join(extHome, "sessions", "2026", "01"), filepath.Join(extHome, "sessions", "2026"), filepath.Join(extHome, "sessions"), extHome} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	r.mu.Lock()
	r.config.Homes = append(r.config.Homes, extHome)
	r.autoHomes[extHome] = true
	r.mu.Unlock()

	opaqueID := r.Register(extHome, remoteRaw, rollout)
	if !codexhome.IsOpaqueSourceID(opaqueID) {
		t.Fatalf("Register = %q, want opaque ID", opaqueID)
	}
	if !r.pruneStaleCodexHomes(time.Now().Add(2*time.Hour), true, nil) {
		t.Fatal("expected pruneStaleCodexHomes to retire 24h-idle home still on disk")
	}
	if _, stillReg := r.Source(opaqueID); stillReg {
		t.Fatal("expected thread from retired home to be unregistered")
	}

	// Rollout still on disk under retired home must fail closed without re-registering or indexing.
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("retired home still containing matching rollout on disk must fail closed")
	}
	if indexed[extHome] != 0 {
		t.Fatalf("retired home must be checked read-only without IndexCodexHome, got %d calls", indexed[extHome])
	}
	if slicesContains(r.Inventory().Homes, extHome) {
		t.Fatal("retired home must not be re-registered into config.Homes")
	}
	if _, stillReg := r.Source(opaqueID); stillReg {
		t.Fatal("retired home thread must not be re-registered")
	}

	// Remove rollout, add held writer lock in retired home: must still fail closed.
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(extHome, "thread-writer-locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockFile := filepath.Join(lockDir, remoteRaw+".lock")
	if err := os.WriteFile(lockFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(src Source) bool { return src.Home() == extHome && src.Thread() == remoteRaw }, nil) {
		t.Fatal("retired home with held writer lock on disk must fail closed")
	}
	if err := os.Remove(lockFile); err != nil {
		t.Fatal(err)
	}

	// Once both rollout and writer lock are gone, stop proof confirms unheld.
	if !r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("expected retired home without rollout or held lock to confirm unheld")
	}
}

func TestPruneGonePrunedHomesKeepsExistingDiskHome(t *testing.T) {
	r := remoteTestNode(t)
	r.Handed()
	r.homes = stubOpaqueHomes{budget: time.Second}

	existing := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex-still-here"), r.home)
	dayDir := filepath.Join(existing, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(dayDir, "rollout-2026-01-01T00-00-00-"+remoteRaw+".jsonl")
	writeRealRolloutHeader(t, rollout, remoteRaw, "", r.home)
	opaqueID := codexhome.SourceID(existing, remoteRaw, r.LegacyHome())

	staleAt := time.Now().Add(-10 * 24 * time.Hour)
	gone := filepath.Join(t.TempDir(), "never-existed")
	r.mu.Lock()
	r.rememberPrunedHomeLocked(existing, staleAt)
	r.rememberPrunedHomeLocked(gone, staleAt)
	for i := range 520 {
		r.rememberPrunedHomeLocked(filepath.Join(t.TempDir(), fmt.Sprintf("gone-%d", i)), staleAt)
	}
	r.mu.Unlock()

	r.pruneGonePrunedHomes(time.Now())

	r.mu.Lock()
	_, keptExisting := r.prunedHomes[existing]
	_, keptGone := r.prunedHomes[gone]
	r.mu.Unlock()
	if !keptExisting {
		t.Fatal("retired home still present on disk must not be evicted from prunedHomes")
	}
	if keptGone {
		t.Fatal("confirmed-absent retired home older than 8d above 512 cap should be evicted")
	}
	if r.OpaqueUnheld(context.Background(), opaqueID, nil, nil, func(Source) bool { return false }, nil) {
		t.Fatal("retained existing pruned home with matching rollout must fail closed")
	}
}

func slicesContains(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
