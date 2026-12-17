package node

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

func startLiveSleepHelper(t *testing.T) (*exec.Cmd, int, string) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep helper: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	pid := cmd.Process.Pid
	mark := procStartMark(pid)
	if mark == "" {
		t.Skip("platform reports no process start mark")
	}
	return cmd, pid, mark
}

func writeFakeCursorACPDiskSession(t *testing.T, cursorHome, uuid, cwd string) string {
	t.Helper()
	dir := filepath.Join(cursorHome, cursorACPSessionsDir, uuid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir acp session dir: %v", err)
	}
	meta, err := json.Marshal(cursorACPMeta{
		SchemaVersion: 1,
		Cwd:           cwd,
		Title:         "Cursor Assistant Rebind Test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	storeDB := filepath.Join(dir, "store.db")
	if err := os.WriteFile(storeDB, []byte("sqlite-placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	return storeDB
}

func writePersistedCursorAssistantRoots(t *testing.T, nodeDir string, snap cursorAssistantRootsSnapshot) string {
	t.Helper()
	path := filepath.Join(nodeDir, "run", cursorAssistantRootsFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCursorAssistantRebindSuccessAfterExecRestart(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "44444444-5555-4666-8777-888888888888"
	const sid = cursor.ECursorIDPrefix + fixedUUID

	n, home, _ := setupCursorAssistantSocketNode(t, func(id string) bool {
		return id == sid || strings.HasPrefix(id, cursorAssistantPendingPrefix)
	})
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	assistantDir := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(assistantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storeDB := writeFakeCursorACPDiskSession(t, cursorHome, fixedUUID, assistantDir)

	// Start a real child process simulating the surviving cursor-agent acp worker
	// after an in-place exec handover (PPID == os.Getpid(), real OS start mark).
	oldCmd, oldPID, oldStart := startLiveSleepHelper(t)

	// Simulate pre-exec node persisting its promoted binding, then resetting in-memory state.
	n.state.put(sid, sessionState{
		Launcher:         cursorAgent,
		Cwd:              assistantDir,
		RuntimeAssistant: true,
		IsMain:           true,
	})
	pendingID := cursorAssistantPendingPrefix + "deadbeef"
	if err := n.registerCursorAssistantRoot(oldPID, pendingID, assistantDir, func() bool { return true }); err != nil {
		t.Fatalf("registerCursorAssistantRoot(pending): %v", err)
	}
	if err := n.promoteCursorAssistantRoot(oldPID, pendingID, sid); err != nil {
		t.Fatalf("promoteCursorAssistantRoot: %v", err)
	}

	// Simulate node memory wipe on in-place exec while the persisted file and child survive.
	n.mu.Lock()
	n.cursorAssistantRoots = make(map[int]cursorAssistantRoot)
	n.mu.Unlock()

	n.restoreCursorAssistantRoots()

	// 1. Short-lived MCP attribution is restored for the verified surviving root.
	gotSID, gotRT, ok := n.mcpAssistantOf(880001, nil, func(pid int) (int, error) {
		if pid == 880001 {
			return oldPID, nil
		}
		return parentPID(pid)
	}, "forged-sid")
	if !ok || gotRT != nil || gotSID != sid {
		t.Fatalf("mcpAssistantOf(rebound adopted root) = (%q, %v, %v), want (%q, nil, true)", gotSID, gotRT, ok, sid)
	}

	// 2. Simulate store.db still held by oldPID until oldPID is safely terminated.
	var oldAlive atomic.Bool
	oldAlive.Store(true)
	prevTerm := cursorAssistantTerminatePID
	cursorAssistantTerminatePID = func(pid int, canonicalStart string) error {
		if pid != oldPID || canonicalStart != oldStart {
			t.Fatalf("unexpected terminate call pid=%d start=%q, want pid=%d start=%q", pid, canonicalStart, oldPID, oldStart)
		}
		err := prevTerm(pid, canonicalStart)
		_ = oldCmd.Wait()
		oldAlive.Store(false)
		return err
	}
	t.Cleanup(func() { cursorAssistantTerminatePID = prevTerm })

	restoreExt := cursor.ESetCursorACPExternalOpen(func(db string, _ int) (int, bool) {
		if filepath.Clean(db) == filepath.Clean(storeDB) && oldAlive.Load() {
			return oldPID, true
		}
		return 0, false
	})
	t.Cleanup(restoreExt)

	traceFile := filepath.Join(home, "rebind-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, fixedUUID, traceFile, "", "", true)

	// 3. Follow-up assistant.send transparently reclaims the verified old worker and cold-reloads via session/load.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": sid,
		"text":       "continue after exec restart",
		"is_main":    true,
	}); err != nil {
		t.Fatalf("assistant.send after exec restart: %v", err)
	}
	if oldAlive.Load() {
		t.Fatal("expected verified old assistant worker to be terminated before session/load")
	}

	waitCursorACPTrace(t, traceFile, "session/load", 1)
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)

	loadEntry := findCursorACPTraceEntries(t, traceFile, "session/load")[0]
	newPID := int(loadEntry["pid"].(float64))
	if newPID <= 1 || newPID == oldPID {
		t.Fatalf("expected fresh worker PID after session/load, got %d (old=%d)", newPID, oldPID)
	}

	// Old PID is revoked; new PID is authoritatively bound.
	if sID, _, authOK := n.mcpAssistantOf(880001, nil, func(pid int) (int, error) {
		if pid == 880001 {
			return oldPID, nil
		}
		return parentPID(pid)
	}, sid); authOK || sID != "" {
		t.Fatalf("reclaimed oldPID remained authorized: (%q, %v)", sID, authOK)
	}
	if sID, _, authOK := n.mcpAssistantOf(880002, nil, func(pid int) (int, error) {
		if pid == 880002 {
			return newPID, nil
		}
		if pid == newPID {
			return os.Getpid(), nil
		}
		return 1, nil
	}, "forged-after-load"); !authOK || sID != sid {
		t.Fatalf("mcpAssistantOf(new worker) = (%q, %v), want (%q, true)", sID, authOK, sid)
	}
}

func TestCursorAssistantPostRestartItemsReadDoesNotCause409(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "55555555-6666-4777-8888-999999999999"
	const sid = cursor.ECursorIDPrefix + fixedUUID

	n, home, _ := setupCursorAssistantSocketNode(t, func(id string) bool {
		return id == sid
	})
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	assistantDir := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(assistantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFakeCursorACPDiskSession(t, cursorHome, fixedUUID, assistantDir)
	n.state.put(sid, sessionState{
		Launcher:         cursorAgent,
		Cwd:              assistantDir,
		RuntimeAssistant: true,
		IsMain:           true,
	})

	traceFile := filepath.Join(home, "items-before-send-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, fixedUUID, traceFile, "", "", false)

	// Client fetches history first after restart (triggers ensureLoaded via session/load).
	if _, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.items after restart: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/load", 1)

	// Follow-up assistant.send MUST succeed without 409 "already running as an ordinary Cursor session".
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": sid,
		"text":       "follow-up after session.items",
		"is_main":    true,
	}); err != nil {
		t.Fatalf("assistant.send after session.items failed (must not 409): %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)
}

func TestCursorAssistantRebindRejectsPIDReuseAndLineageMismatch(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "66666666-7777-4888-8999-aaaaaaaaaaaa"
	const sid = cursor.ECursorIDPrefix + fixedUUID

	t.Run("pid_reuse_start_mark_mismatch", func(t *testing.T) {
		n, home, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == sid })
		assistantDir := n.assistantDirOf(".persona/assistant")
		if err := os.MkdirAll(assistantDir, 0o700); err != nil {
			t.Fatal(err)
		}
		_, pid, realStart := startLiveSleepHelper(t)

		n.state.put(sid, sessionState{
			Launcher:         cursorAgent,
			Cwd:              assistantDir,
			RuntimeAssistant: true,
			IsMain:           true,
		})

		otherStart := "linux:1"
		if realStart == otherStart {
			otherStart = "linux:2"
		}
		writePersistedCursorAssistantRoots(t, n.dir, cursorAssistantRootsSnapshot{
			Version: cursorAssistantRootsVersion,
			Roots: []cursorAssistantRootRecord{{
				SessionID:          sid,
				AssistantSessionID: sid,
				PID:                pid,
				StartMark:          otherStart,
				NodePID:            os.Getpid(),
				Cwd:                assistantDir,
			}},
		})

		n.restoreCursorAssistantRoots()

		// Must NOT be registered in cursorAssistantRoots or authorized by mcpAssistantOf.
		if sID, _, ok := n.mcpAssistantOf(880011, nil, func(p int) (int, error) {
			if p == 880011 {
				return pid, nil
			}
			return parentPID(p)
		}, sid); ok || sID != "" {
			t.Fatalf("PID-reused worker was authorized: (%q, %v)", sID, ok)
		}

		rec, marked := n.cursorAssistantRecoveryOf(sid)
		if !marked || rec.Reason != "start_mark_mismatch" {
			t.Fatalf("cursorAssistantRecoveryOf(%s) = (%+v, %v), want reason=start_mark_mismatch", sid, rec, marked)
		}

		// Follow-up assistant.send must fail closed with recovery code.
		cursorHome := filepath.Join(home, ".cursor")
		if err := os.MkdirAll(cursorHome, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
		writeFakeCursorACPDiskSession(t, cursorHome, fixedUUID, assistantDir)
		_, err := nodeCall(t, n, "assistant.send", map[string]any{
			"session_id": sid,
			"text":       "should fail closed",
			"is_main":    true,
		})
		if err == nil || !strings.Contains(err.Error(), "start-mark") {
			t.Fatalf("assistant.send with start_mark_mismatch err = %v, want fail-closed recovery error", err)
		}
	})

	t.Run("lineage_outside_current_node_tree", func(t *testing.T) {
		n, _, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == sid })
		assistantDir := n.assistantDirOf(".persona/assistant")
		if err := os.MkdirAll(assistantDir, 0o700); err != nil {
			t.Fatal(err)
		}
		_, pid, realStart := startLiveSleepHelper(t)

		n.state.put(sid, sessionState{
			Launcher:         cursorAgent,
			Cwd:              assistantDir,
			RuntimeAssistant: true,
			IsMain:           true,
		})

		prevParent := cursorAssistantParentPID
		cursorAssistantParentPID = func(p int) (int, error) {
			if p == pid {
				return 1, nil // reparented to init, outside current node tree
			}
			return prevParent(p)
		}
		t.Cleanup(func() { cursorAssistantParentPID = prevParent })

		var killed atomic.Bool
		prevTerm := cursorAssistantTerminatePID
		cursorAssistantTerminatePID = func(int, string) error {
			killed.Store(true)
			return nil
		}
		t.Cleanup(func() { cursorAssistantTerminatePID = prevTerm })

		writePersistedCursorAssistantRoots(t, n.dir, cursorAssistantRootsSnapshot{
			Version: cursorAssistantRootsVersion,
			Roots: []cursorAssistantRootRecord{{
				SessionID:          sid,
				AssistantSessionID: sid,
				PID:                pid,
				StartMark:          realStart,
				NodePID:            os.Getpid(),
				Cwd:                assistantDir,
			}},
		})

		n.restoreCursorAssistantRoots()

		rec, marked := n.cursorAssistantRecoveryOf(sid)
		if !marked || rec.Reason != "lineage_mismatch" {
			t.Fatalf("cursorAssistantRecoveryOf(%s) = (%+v, %v), want reason=lineage_mismatch", sid, rec, marked)
		}
		if reclaimed, _ := n.reclaimAdoptedCursorAssistantWorker(sid, pid); reclaimed {
			t.Fatal("reclaimAdoptedCursorAssistantWorker reclaimed worker outside node lineage")
		}
		if killed.Load() {
			t.Fatal("must never terminate a process that failed lineage verification")
		}
	})
}

func TestCursorAssistantOrdinarySessionNeverHotUpgraded(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const ordinaryUUID = "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	const ordinarySID = cursor.ECursorIDPrefix + ordinaryUUID

	n, home, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == ordinarySID })
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	workDir := filepath.Join(home, "ordinary-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(home, "ordinary-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, ordinaryUUID, traceFile, "", "", false)

	// Start a normal (non-assistant) Cursor ACP session.
	h := n.cursorACPRuntime()
	if h == nil {
		t.Fatal("cursor-acp runtime not connected")
	}
	s, err := n.runtimeStartWith(t.Context(), h, map[string]any{"cwd": workDir})
	if err != nil {
		t.Fatalf("start ordinary cursor session: %v", err)
	}
	if s.SessionID != ordinarySID {
		t.Fatalf("session id = %q, want %q", s.SessionID, ordinarySID)
	}
	waitCursorACPTrace(t, traceFile, "session/new", 1)
	newEntry := findCursorACPTraceEntries(t, traceFile, "session/new")[0]
	ordinaryPID := int(newEntry["pid"].(float64))

	// 1. Live ordinary session MUST refuse hot-upgrade via session.send(assistant_session_id).
	var res map[string]any
	err = h.peer.Call(t.Context(), "session.send", map[string]any{
		"session_id":           ordinarySID,
		"text":                 "attempt hot upgrade",
		"assistant_session_id": ordinarySID,
	}, &res)
	if err == nil || !strings.Contains(err.Error(), "already running as an ordinary Cursor session") {
		t.Fatalf("hot-upgrade ordinary session err = %v, want 'already running as an ordinary Cursor session'", err)
	}

	// 2. Forging a persisted cursor-assistant-roots.json pointing at the live ordinary worker PID
	// MUST fail closed because Node's authoritative state does not mark ordinarySID as RuntimeAssistant.
	realMark := procStartMark(ordinaryPID)
	if realMark == "" {
		t.Skip("platform reports no start mark")
	}
	writePersistedCursorAssistantRoots(t, n.dir, cursorAssistantRootsSnapshot{
		Version: cursorAssistantRootsVersion,
		Roots: []cursorAssistantRootRecord{{
			SessionID:          ordinarySID,
			AssistantSessionID: ordinarySID,
			PID:                ordinaryPID,
			StartMark:          realMark,
			NodePID:            os.Getpid(),
			Cwd:                workDir,
		}},
	})
	n.restoreCursorAssistantRoots()

	if gotSID, _, ok := n.mcpAssistantOf(880021, nil, func(p int) (int, error) {
		if p == 880021 {
			return ordinaryPID, nil
		}
		return parentPID(p)
	}, ordinarySID); ok || gotSID != "" {
		t.Fatalf("forged persistence escalated ordinary Cursor session: (%q, %v)", gotSID, ok)
	}
	if _, marked := n.cursorAssistantRecoveryOf(ordinarySID); marked {
		t.Fatal("ordinary Cursor session must not be marked with assistant recovery state")
	}
}

func TestCursorAssistantRebindFailureDegradeAndCloseCleanup(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "88888888-9999-4aaa-8bbb-cccccccccccc"
	const sid = cursor.ECursorIDPrefix + fixedUUID

	n, home, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == sid })
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)

	assistantDir := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(assistantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFakeCursorACPDiskSession(t, cursorHome, fixedUUID, assistantDir)
	n.state.put(sid, sessionState{
		Launcher:         cursorAgent,
		Cwd:              assistantDir,
		RuntimeAssistant: true,
		IsMain:           true,
	})

	// Write a tampered record (cwd mismatch) so restoreCursorAssistantRoots marks it degraded.
	_, pid, realStart := startLiveSleepHelper(t)
	writePersistedCursorAssistantRoots(t, n.dir, cursorAssistantRootsSnapshot{
		Version: cursorAssistantRootsVersion,
		Roots: []cursorAssistantRootRecord{{
			SessionID:          sid,
			AssistantSessionID: sid,
			PID:                pid,
			StartMark:          realStart,
			NodePID:            os.Getpid(),
			Cwd:                filepath.Join(home, "wrong-cwd"),
		}},
	})
	n.restoreCursorAssistantRoots()

	rec, marked := n.cursorAssistantRecoveryOf(sid)
	if !marked || rec.Reason != "cwd_mismatch" || !rec.CanCloseReload {
		t.Fatalf("recovery state = (%+v, %v), want reason=cwd_mismatch can_close_reload=true", rec, marked)
	}

	// Verify rowMap exposes assistant_recovery and allows close for cold reload.
	s := cursor.NewSessionForTest(sid, "", proto.StatusIdle, false, nil)
	s.SetCwdForTest(assistantDir)
	s.SetAssistantRecoveryForTest(rec)
	row := s.RowMapForTest()
	if _, ok := row["assistant_recovery"].(map[string]any); !ok {
		t.Fatalf("rowMap missing assistant_recovery: %+v", row)
	}
	caps, _ := row["capabilities"].(map[string]any)
	if caps["send"] != false || caps["close"] != true {
		t.Fatalf("degraded row capabilities = %+v, want send=false close=true", caps)
	}

	// While degraded, assistant.send refuses fail-closed.
	traceFile := filepath.Join(home, "degrade-cleanup-trace.jsonl")
	useFakeCursorAssistant(t, cursorHome, fixedUUID, traceFile, "", "", false)
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": sid,
		"text":       "blocked while degraded",
		"is_main":    true,
	}); err == nil {
		t.Fatal("assistant.send succeeded while degraded, want fail-closed refusal")
	}

	// One-click session.close clears the degraded marker so cold session/load recovery succeeds.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close(%s): %v", sid, err)
	}
	if _, stillMarked := n.cursorAssistantRecoveryOf(sid); stillMarked {
		t.Fatal("session.close did not clear cursorAssistantRecovery")
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": sid,
		"text":       "cold recovery after close",
		"is_main":    true,
	}); err != nil {
		t.Fatalf("assistant.send after close cleanup failed: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/load", 1)
	waitCursorACPTrace(t, traceFile, "session/prompt", 1)
}

func TestCursorAssistantRebindRejectsTamperedAndMalformedPersistence(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "99999999-aaaa-4bbb-8ccc-dddddddddddd"
	const sid = cursor.ECursorIDPrefix + fixedUUID

	n, _, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == sid })
	assistantDir := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(assistantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, pid, realStart := startLiveSleepHelper(t)
	canonicalStart, ok := procinfo.CanonicalStartMark(realStart)
	if !ok {
		t.Skip("platform reports non-canonical start mark")
	}

	n.state.put(sid, sessionState{
		Launcher:         cursorAgent,
		Cwd:              assistantDir,
		RuntimeAssistant: true,
		IsMain:           true,
	})

	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "invalid_json",
			raw:  "{not-valid-json",
		},
		{
			name: "wrong_version",
			raw:  `{"version":99,"roots":[]}`,
		},
		{
			name: "missing_session_id",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					AssistantSessionID: sid,
					PID:                pid,
					StartMark:          canonicalStart,
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "mismatched_assistant_session_id",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: cursor.ECursorIDPrefix + "11111111-2222-4333-8444-555555555555",
					PID:                pid,
					StartMark:          canonicalStart,
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "pending_session_prefix",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          cursorAssistantPendingPrefix + "abcd1234",
					AssistantSessionID: cursorAssistantPendingPrefix + "abcd1234",
					PID:                pid,
					StartMark:          canonicalStart,
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "missing_start_mark",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: sid,
					PID:                pid,
					StartMark:          "",
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "malformed_start_mark",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: sid,
					PID:                pid,
					StartMark:          "linux:00123",
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "self_pid_rejected",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: sid,
					PID:                os.Getpid(),
					StartMark:          procStartMark(os.Getpid()),
					NodePID:            os.Getpid(),
					Cwd:                assistantDir,
				}},
			}),
		},
		{
			name: "relative_cwd_rejected",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: sid,
					PID:                pid,
					StartMark:          canonicalStart,
					NodePID:            os.Getpid(),
					Cwd:                "relative/path",
				}},
			}),
		},
		{
			name: "wrong_node_pid_rejected",
			raw: mustJSONString(t, cursorAssistantRootsSnapshot{
				Version: cursorAssistantRootsVersion,
				Roots: []cursorAssistantRootRecord{{
					SessionID:          sid,
					AssistantSessionID: sid,
					PID:                pid,
					StartMark:          canonicalStart,
					NodePID:            os.Getpid() + 12345,
					Cwd:                assistantDir,
				}},
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n.mu.Lock()
			n.cursorAssistantRoots = make(map[int]cursorAssistantRoot)
			n.cursorAssistantRecovery = make(map[string]cursorAssistantRecoveryState)
			n.mu.Unlock()

			path := n.cursorAssistantRootsPath()
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}

			n.restoreCursorAssistantRoots()

			n.mu.Lock()
			count := len(n.cursorAssistantRoots)
			n.mu.Unlock()
			if count != 0 {
				t.Fatalf("case %s admitted %d root(s) into cursorAssistantRoots, want 0", tc.name, count)
			}
		})
	}
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCursorAssistantRestoreWaitsForAuthorityReady(t *testing.T) {
	t.Setenv(cursorAssistantEnv, "")
	t.Setenv(cursorAssistantPoCEnv, "")

	const fixedUUID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	const sid = cursorIDPrefix + fixedUUID

	n, _, _ := setupCursorAssistantSocketNode(t, func(id string) bool { return id == sid })
	// Simulate pre-fetchState node: hub session state has not been merged yet.
	n.cursorAssistantAuthorityReady.Store(false)

	assistantDir := n.assistantDirOf(".persona/assistant")
	if err := os.MkdirAll(assistantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, pid, realStart := startLiveSleepHelper(t)

	path := writePersistedCursorAssistantRoots(t, n.dir, cursorAssistantRootsSnapshot{
		Version: cursorAssistantRootsVersion,
		Roots: []cursorAssistantRootRecord{{
			SessionID:          sid,
			AssistantSessionID: sid,
			PID:                pid,
			StartMark:          realStart,
			NodePID:            os.Getpid(),
			Cwd:                assistantDir,
		}},
	})
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read persisted roots file before early restore: %v", err)
	}

	// 1. Early restore before authority is ready (without state.put) MUST be a no-op:
	//    persisted file stays intact, cursorAssistantRoots remains empty, no recovery banner.
	n.restoreCursorAssistantRoots()

	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("early restore deleted or broke persisted roots file: %v", err)
	}
	if string(gotBytes) != string(wantBytes) {
		t.Fatalf("early restore modified persisted roots file:\ngot:  %s\nwant: %s", gotBytes, wantBytes)
	}
	n.mu.Lock()
	rootCount := len(n.cursorAssistantRoots)
	n.mu.Unlock()
	if rootCount != 0 {
		t.Fatalf("early restore admitted %d root(s) before authority ready, want 0", rootCount)
	}
	if _, marked := n.cursorAssistantRecoveryOf(sid); marked {
		t.Fatal("early restore must not mark recovery state before authority ready")
	}

	// 2. Pre-authority register/unregister on another PID must also NOT overwrite/delete the
	//    unrestored persisted file.
	_, otherPID, _ := startLiveSleepHelper(t)
	otherSID := cursorIDPrefix + "12345678-1234-4123-8123-123456789abc"
	if err := n.registerCursorAssistantRoot(otherPID, otherSID, assistantDir, func() bool { return true }); err != nil {
		t.Fatalf("registerCursorAssistantRoot(other): %v", err)
	}
	n.unregisterCursorAssistantRoot(otherPID)
	gotAfterOther, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pre-authority register/unregister deleted persisted roots file: %v", err)
	}
	if string(gotAfterOther) != string(wantBytes) {
		t.Fatalf("pre-authority register/unregister modified persisted roots file:\ngot:  %s\nwant: %s", gotAfterOther, wantBytes)
	}

	// 3. Once hub state is merged and authority is marked ready, restore adopts the valid root.
	n.state.put(sid, sessionState{
		Launcher:         cursorAgent,
		Cwd:              assistantDir,
		RuntimeAssistant: true,
		IsMain:           true,
	})
	n.cursorAssistantAuthorityReady.Store(true)
	n.restoreCursorAssistantRoots()

	n.mu.Lock()
	root, exists := n.cursorAssistantRoots[pid]
	n.mu.Unlock()
	if !exists || !root.adopted || root.sessionID != sid {
		t.Fatalf("post-authority restore root = (%+v, %v), want adopted root for %s", root, exists, sid)
	}
	if gotSID, gotRT, ok := n.mcpAssistantOf(880099, nil, func(p int) (int, error) {
		if p == 880099 {
			return pid, nil
		}
		return parentPID(p)
	}, "forged-sid"); !ok || gotRT != nil || gotSID != sid {
		t.Fatalf("mcpAssistantOf after authority-gated restore = (%q, %v, %v), want (%q, nil, true)", gotSID, gotRT, ok, sid)
	}
}
