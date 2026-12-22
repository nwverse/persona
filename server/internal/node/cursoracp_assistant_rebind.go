package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// Cursor ACP assistant binding recovery across node restarts and in-place exec handovers.
//
// Design conclusion — "Must every old Cursor Main Chat session start fresh after a deploy/restart?":
//   NO. Most deploys and node restarts do NOT require opening a new Cursor assistant session:
//     1. Clean restart / idle reclaim (old worker exited, store.db unlocked): Node restores
//        authoritative RuntimeAssistant state from the hub's Postgres (state.load). Both
//        history reads (session.items) and follow-up turns (assistant.send) bind the session
//        as assistant before spawning a new cursor-agent acp worker and replaying history via
//        ACP session/load — preserving the exact cursor-cli-<uuid> conversation.
//     2. In-place exec handover (same node PID, old cursor-agent acp worker still alive):
//        Because ACP runs over private stdio pipes (O_CLOEXEC), the new node process cannot
//        send JSON-RPC frames over the old worker's pipe. Instead, we combine:
//          - Plan A (persisted binding under <node-dir>/run/cursor-assistant-roots.json, 0600,
//            never trusted on its own): re-verified against OS process facts (live PID,
//            canonical procinfo.StartMark, current-node process-tree lineage) AND authoritative
//            Node sessionState.RuntimeAssistant.
//          - Plan B (controlled reclaim + ACP session/load cold recovery): when all checks pass,
//            short-lived MCP attribution is restored for the verified root and the next turn
//            safely terminates that exact OS-pinned worker instance (osproc.ProcIdentity.KillIfStill)
//            before cold-reloading the same session via ACP session/load.
//     3. Fail-closed boundary (only case requiring user action — close+reload or new chat):
//        If ANY check fails (PID reuse / StartMark mismatch, worker outside current node's
//        process tree such as reparented to init after a non-exec restart while still holding
//        store.db, tampered/incomplete file, or a live ordinary Cursor worker), we fail closed:
//        never escalate a live ordinary session, never trust disk self-claims, and never kill
//        an unverified PID. The session is gracefully marked for recovery so the user can
//        safely close the stale worker for cold reload or start a new conversation.

const (
	cursorAssistantRootsVersion = 1
	cursorAssistantRootsFile    = "cursor-assistant-roots.json"
	cursorAssistantRootsMaxSize = 256 << 10
	cursorAssistantReclaimWait  = 2 * time.Second
)

func (n *Node) cursorAssistantSelfPID() int {
	if n != nil && n.cursor.assistantSelfPID != nil {
		return n.cursor.assistantSelfPID()
	}
	return os.Getpid()
}

func (n *Node) cursorAssistantParentPIDFn() func(int) (int, error) {
	if n != nil && n.cursor.assistantParentPID != nil {
		return n.cursor.assistantParentPID
	}
	return parentPID
}

func (n *Node) cursorAssistantTerminatePID(pid int, canonicalStart string) error {
	if n != nil && n.cursor.assistantTerminatePID != nil {
		return n.cursor.assistantTerminatePID(pid, canonicalStart)
	}
	return terminateCursorAssistantWorkerPID(pid, canonicalStart)
}

// cursorAssistantRootRecord is persisted under <node-dir>/run/cursor-assistant-roots.json.
// Disk records are treated strictly as untrusted hints until re-verified against OS facts
// and Node's authoritative sessionState.
type cursorAssistantRootRecord struct {
	SessionID          string `json:"session_id"`
	AssistantSessionID string `json:"assistant_session_id"`
	PID                int    `json:"pid"`
	StartMark          string `json:"start_mark"`
	NodePID            int    `json:"node_pid"`
	Cwd                string `json:"cwd"`
	UpdatedAt          string `json:"updated_at"`
}

type cursorAssistantRootsSnapshot struct {
	Version int                         `json:"version"`
	Roots   []cursorAssistantRootRecord `json:"roots"`
}

type cursorAssistantRecoveryState = cursor.AssistantRecoveryState

func (n *Node) cursorAssistantRootsPath() string {
	if n == nil || strings.TrimSpace(n.dir) == "" {
		return ""
	}
	return filepath.Join(n.dir, "run", cursorAssistantRootsFile)
}

// isAuthoritativeCursorAssistantSession reports whether Node's authoritative hub-backed
// sessionState confirms sessionID is a Cursor ACP Main Chat assistant conversation
// (never ordinary work sessions, terminal panes, inbox, or guest sessions).
func (n *Node) isAuthoritativeCursorAssistantSession(sessionID string) bool {
	if n == nil || !n.cursorACPEnabled() || n.state == nil {
		return false
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.HasPrefix(sessionID, cursorAssistantPendingPrefix) {
		return false
	}
	if _, ok := cursor.ECursorACPUUIDFromID(sessionID); !ok {
		return false
	}
	st, ok := n.state.get(sessionID)
	if !ok || !st.RuntimeAssistant {
		return false
	}
	if st.Launcher != "" && st.Launcher != cursorAgent {
		return false
	}
	if strings.TrimSpace(st.Pane) != "" {
		return false
	}
	if st.Origin == originInbox || len(st.Guest) > 0 || st.GuestKind != "" || st.GuestRoomID != "" {
		return false
	}
	return true
}

func (n *Node) snapshotCursorAssistantRootRecordsLocked() []cursorAssistantRootRecord {
	if len(n.cursor.assistantRoots) == 0 {
		return nil
	}
	selfPID := n.cursorAssistantSelfPID()
	now := time.Now().UTC().Format(time.RFC3339)
	recs := make([]cursorAssistantRootRecord, 0, len(n.cursor.assistantRoots))
	for pid, r := range n.cursor.assistantRoots {
		sid := strings.TrimSpace(r.sessionID)
		if pid <= 1 || sid == "" || strings.HasPrefix(sid, cursorAssistantPendingPrefix) {
			continue
		}
		if _, ok := cursor.ECursorACPUUIDFromID(sid); !ok {
			continue
		}
		start, ok := procinfo.CanonicalStartMark(r.start)
		if !ok {
			continue
		}
		cwd := strings.TrimSpace(r.cwd)
		if cwd == "" || !filepath.IsAbs(cwd) {
			continue
		}
		recs = append(recs, cursorAssistantRootRecord{
			SessionID:          sid,
			AssistantSessionID: sid,
			PID:                pid,
			StartMark:          start,
			NodePID:            selfPID,
			Cwd:                filepath.Clean(cwd),
			UpdatedAt:          now,
		})
	}
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].SessionID != recs[j].SessionID {
			return recs[i].SessionID < recs[j].SessionID
		}
		return recs[i].PID < recs[j].PID
	})
	return recs
}

func (n *Node) persistCursorAssistantRoots(recs []cursorAssistantRootRecord) {
	if n == nil || !n.cursor.assistantAuthorityReady.Load() {
		return
	}
	path := n.cursorAssistantRootsPath()
	if path == "" {
		return
	}
	n.cursor.assistantPersistMu.Lock()
	defer n.cursor.assistantPersistMu.Unlock()

	if len(recs) == 0 {
		_ = os.Remove(path)
		return
	}
	runDir := filepath.Dir(path)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(cursorAssistantRootsSnapshot{
		Version: cursorAssistantRootsVersion,
		Roots:   recs,
	})
	if err != nil {
		return
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%d", path, n.cursorAssistantSelfPID(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

func (n *Node) setCursorAssistantRecovery(sessionID string, st cursorAssistantRecoveryState) {
	if n == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	n.mu.Lock()
	if n.cursor.assistantRecovery == nil {
		n.cursor.assistantRecovery = make(map[string]cursorAssistantRecoveryState)
	}
	n.cursor.assistantRecovery[sessionID] = st
	n.mu.Unlock()
}

func (n *Node) cursorAssistantRecoveryOf(sessionID string) (cursorAssistantRecoveryState, bool) {
	if n == nil {
		return cursorAssistantRecoveryState{}, false
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return cursorAssistantRecoveryState{}, false
	}
	n.mu.Lock()
	st, ok := n.cursor.assistantRecovery[sessionID]
	n.mu.Unlock()
	return st, ok && st.Active()
}

func (n *Node) clearCursorAssistantRecovery(sessionID string) {
	if n == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	n.mu.Lock()
	delete(n.cursor.assistantRecovery, sessionID)
	n.mu.Unlock()
}

func pidDescendsFrom(pid, ancestorPID int, parentFn func(int) (int, error)) bool {
	if pid <= 1 || ancestorPID <= 1 || pid == ancestorPID || parentFn == nil {
		return false
	}
	seen := make(map[int]struct{}, 8)
	cur := pid
	for step := 0; step < 64 && cur > 1; step++ {
		if _, dup := seen[cur]; dup {
			return false
		}
		seen[cur] = struct{}{}
		ppid, err := parentFn(cur)
		if err != nil || ppid <= 0 || ppid == cur {
			return false
		}
		if ppid == ancestorPID {
			return true
		}
		cur = ppid
	}
	return false
}

// verifyCursorAssistantRootRecord authoritatively verifies one persisted binding record
// against Node state and live OS process facts. Every branch fails closed.
func (n *Node) verifyCursorAssistantRootRecord(
	rec cursorAssistantRootRecord,
	parentFn func(int) (int, error),
	selfPID int,
) (canonicalStart string, reason string, ok bool) {
	if n == nil || !n.cursorACPEnabled() {
		return "", "assistant_disabled", false
	}
	sid := strings.TrimSpace(rec.SessionID)
	asstSID := strings.TrimSpace(rec.AssistantSessionID)
	if sid == "" || asstSID == "" || sid != asstSID || strings.HasPrefix(sid, cursorAssistantPendingPrefix) {
		return "", "record_invalid", false
	}
	if _, validUUID := cursor.ECursorACPUUIDFromID(sid); !validUUID {
		return "", "record_invalid", false
	}
	if rec.PID <= 1 || rec.PID == selfPID || selfPID <= 1 {
		return "", "record_invalid", false
	}
	cwd := strings.TrimSpace(rec.Cwd)
	if cwd == "" || !filepath.IsAbs(cwd) {
		return "", "record_invalid", false
	}
	wantStart, validMark := procinfo.CanonicalStartMark(rec.StartMark)
	if !validMark {
		return "", "record_invalid", false
	}
	if !n.isAuthoritativeCursorAssistantSession(sid) {
		return "", "not_assistant_session", false
	}
	if st, exists := n.state.get(sid); exists && strings.TrimSpace(st.Cwd) != "" {
		if filepath.Clean(st.Cwd) != filepath.Clean(cwd) {
			return "", "cwd_mismatch", false
		}
	}
	liveStart, liveOK := procinfo.CanonicalStartMark(procStartMarkOf(rec.PID))
	if !liveOK {
		return "", "worker_not_alive", false
	}
	if liveStart != wantStart {
		return "", "start_mark_mismatch", false
	}
	if rec.NodePID <= 1 || rec.NodePID != selfPID || !pidDescendsFrom(rec.PID, selfPID, parentFn) {
		return "", "lineage_mismatch", false
	}
	return wantStart, "", true
}

func cursorAssistantRecoveryMessage(reason string, pid int) (msg string, canCloseReload bool) {
	return cursor.AssistantRecoveryMessage(reason, pid)
}

// restoreCursorAssistantRoots loads <node-dir>/run/cursor-assistant-roots.json after restart,
// re-verifies every record against live OS facts + Node sessionState, restores only fully
// verified roots, prunes dead/invalid entries, and marks verification failures gracefully.
// It is a no-op until hub session state has been merged (cursorAssistantAuthorityReady) so
// an early call before state.load never prunes or removes valid persisted bindings.
func (n *Node) restoreCursorAssistantRoots() {
	if n == nil || !n.cursorACPEnabled() || !n.cursor.assistantAuthorityReady.Load() {
		return
	}
	path := n.cursorAssistantRootsPath()
	if path == "" {
		return
	}
	n.cursor.assistantPersistMu.Lock()
	raw, err := os.ReadFile(path)
	n.cursor.assistantPersistMu.Unlock()
	if err != nil {
		// If new roots were registered in memory before authority became ready, flush them now.
		n.mu.Lock()
		inMem := n.snapshotCursorAssistantRootRecordsLocked()
		n.mu.Unlock()
		if len(inMem) > 0 {
			n.persistCursorAssistantRoots(inMem)
		}
		return
	}
	if len(raw) == 0 || len(raw) > cursorAssistantRootsMaxSize {
		n.persistCursorAssistantRoots(nil)
		return
	}
	var snap cursorAssistantRootsSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Version != cursorAssistantRootsVersion {
		n.persistCursorAssistantRoots(nil)
		return
	}

	selfPID := n.cursorAssistantSelfPID()
	parentFn := n.cursorAssistantParentPIDFn()
	changed := false

	for _, rec := range snap.Roots {
		canonicalStart, reason, ok := n.verifyCursorAssistantRootRecord(rec, parentFn, selfPID)
		if !ok {
			changed = true
			sid := strings.TrimSpace(rec.SessionID)
			// Dead workers from a clean restart need no error banner — next turn cold-loads cleanly.
			// Only mark authoritative assistant sessions when a live/tampered verification fails.
			if reason != "worker_not_alive" && reason != "assistant_disabled" && n.isAuthoritativeCursorAssistantSession(sid) {
				msg, canClose := cursorAssistantRecoveryMessage(reason, rec.PID)
				n.setCursorAssistantRecovery(sid, cursorAssistantRecoveryState{
					Reason:         reason,
					Message:        msg,
					StalePID:       rec.PID,
					CanCloseReload: canClose,
				})
			}
			continue
		}

		pid := rec.PID
		wantStart := canonicalStart
		sid := strings.TrimSpace(rec.SessionID)
		cwd := filepath.Clean(strings.TrimSpace(rec.Cwd))

		n.mu.Lock()
		if n.cursor.assistantRoots == nil {
			n.cursor.assistantRoots = make(map[int]cursorAssistantRoot)
		}
		if existing, exists := n.cursor.assistantRoots[pid]; !exists || existing.adopted {
			n.cursor.assistantRoots[pid] = cursorAssistantRoot{
				sessionID: sid,
				cwd:       cwd,
				start:     wantStart,
				alive: func() bool {
					live, ok := procinfo.CanonicalStartMark(procStartMarkOf(pid))
					return ok && live == wantStart
				},
				adopted: true,
			}
		}
		delete(n.cursor.assistantRecovery, sid)
		n.mu.Unlock()
	}

	n.mu.Lock()
	kept := n.snapshotCursorAssistantRootRecordsLocked()
	n.mu.Unlock()
	if changed || len(kept) != len(snap.Roots) {
		n.persistCursorAssistantRoots(kept)
	}
}

// reclaimAdoptedCursorAssistantWorker safely terminates a verified post-exec cursor-agent
// assistant worker holding store.db so cursorACPBridge can cold-reload the same session
// via ACP session/load. Never terminates unverified PIDs.
func (n *Node) reclaimAdoptedCursorAssistantWorker(sessionID string, extPID int) (bool, string) {
	if n == nil || !n.cursorACPEnabled() {
		return false, "assistant_disabled"
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || extPID <= 1 {
		return false, "external_worker_unverified"
	}
	if !n.isAuthoritativeCursorAssistantSession(sessionID) {
		return false, "not_assistant_session"
	}
	n.mu.Lock()
	root, exists := n.cursor.assistantRoots[extPID]
	n.mu.Unlock()
	if !exists || !root.adopted || root.sessionID != sessionID {
		return false, "external_worker_unverified"
	}

	selfPID := n.cursorAssistantSelfPID()
	rec := cursorAssistantRootRecord{
		SessionID:          sessionID,
		AssistantSessionID: sessionID,
		PID:                extPID,
		StartMark:          root.start,
		NodePID:            selfPID,
		Cwd:                root.cwd,
	}
	canonicalStart, reason, ok := n.verifyCursorAssistantRootRecord(rec, n.cursorAssistantParentPIDFn(), selfPID)
	if !ok {
		if reason == "worker_not_alive" {
			n.unregisterCursorAssistantRoot(extPID)
			return true, ""
		}
		n.unregisterCursorAssistantRoot(extPID)
		return false, reason
	}

	if err := n.cursorAssistantTerminatePID(extPID, canonicalStart); err != nil {
		return false, "reclaim_failed"
	}
	n.unregisterCursorAssistantRoot(extPID)
	n.clearCursorAssistantRecovery(sessionID)
	return true, ""
}

// closeAdoptedCursorAssistantWorkers terminates any verified adopted worker roots belonging
// to sessionID when the user explicitly closes the session for cold recovery.
func (n *Node) closeAdoptedCursorAssistantWorkers(sessionID string) {
	if n == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	var pids []int
	n.mu.Lock()
	for pid, r := range n.cursor.assistantRoots {
		if r.adopted && r.sessionID == sessionID {
			pids = append(pids, pid)
		}
	}
	n.mu.Unlock()
	for _, pid := range pids {
		_, _ = n.reclaimAdoptedCursorAssistantWorker(sessionID, pid)
	}
}

func terminateCursorAssistantWorkerPID(pid int, canonicalStart string) error {
	if pid <= 1 {
		return nil
	}
	id := osproc.ProcIdentity{Start: canonicalStart}.Canonical()
	if id.Start == "" {
		return fmt.Errorf("missing canonical start mark for pid %d", pid)
	}
	if !id.StillIs(pid) {
		return nil
	}
	if err := id.KillIfStill(pid); err != nil {
		return err
	}
	deadline := time.Now().Add(cursorAssistantReclaimWait)
	for time.Now().Before(deadline) {
		if !id.StillIs(pid) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if id.StillIs(pid) {
		return fmt.Errorf("cursor assistant worker pid %d did not exit within %s", pid, cursorAssistantReclaimWait)
	}
	return nil
}
