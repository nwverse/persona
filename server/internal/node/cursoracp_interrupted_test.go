//go:build !node_shard || node_cursoracp

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

func setupCursorACPInterruptedTest(t *testing.T, scenario, uuid string, onAsk func(proto.Interaction) proto.Resolution) (*Node, *RuntimeHost, string, string, string, func() []cursorACPTestNotify) {
	t.Helper()
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	useFakeCursorACP(t, cursorHome, scenario, uuid, traceFile)
	n, rh, _, getNotifies, _ := setupCursorACPTestNodeWithEvents(t, home, onAsk)
	return n, rh, home, workDir, traceFile, getNotifies
}

func TestCursorACPMultiTurnConsecutiveInterruptsAndReplayConsistency(t *testing.T) {
	t.Cleanup(cursor.SetACPIdleTimeoutForTest(150 * time.Millisecond))

	uuid := "aaaaaaaa-1111-4222-8333-444444444444"
	n, rh, home, workDir, traceFile, _ := setupCursorACPInterruptedTest(t, "normal", uuid, nil)

	// Start with turn 1 that streams partial text and holds until cancel (uncheckpointed).
	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "UNCHECKPOINTED_STREAM_CANCEL turn1 prompt",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw, &startRes); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	// Give the partial streaming chunk a moment to arrive before interrupting.
	time.Sleep(80 * time.Millisecond)

	intrRaw, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("interrupt 1 failed: %v", err)
	}
	var intrRes struct {
		Settled bool `json:"settled"`
	}
	if err := json.Unmarshal(intrRaw, &intrRes); err != nil || !intrRes.Settled {
		t.Fatalf("interrupt 1 response = %s, want settled=true", string(intrRaw))
	}

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	// Turn 2: also interrupted before checkpoint (consecutive interrupt!).
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "UNCHECKPOINTED_STREAM_CANCEL turn2 prompt",
	}); err != nil {
		t.Fatalf("send turn 2 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	time.Sleep(80 * time.Millisecond)

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("interrupt 2 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	// Verify sidecar file exists with 0600 permissions and holds both interrupted turns.
	sidecarPath := filepath.Join(n.dir, "run", cursor.ECursorACPInterruptedFile)
	st, err := os.Stat(sidecarPath)
	if err != nil {
		t.Fatalf("expected sidecar at %s: %v", sidecarPath, err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("sidecar perm = %o, want 0600", perm)
	}

	// Turn 3: normal completion — must receive BOTH interrupted turns in <persona-acp-interrupted>.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "Continue from breakpoint",
	}); err != nil {
		t.Fatalf("send turn 3 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone
	})

	// Verify trace: turn 3 prompt included <persona-acp-interrupted> with both partials in order.
	trace := readCursorACPTrace(t, traceFile)
	var turn3Prompt string
	for _, ev := range trace {
		if ev["event"] == "session/prompt" {
			txt, _ := ev["text"].(string)
			if strings.Contains(txt, "Continue from breakpoint") {
				turn3Prompt = txt
			}
		}
	}
	if !strings.Contains(turn3Prompt, "<persona-acp-interrupted>") ||
		!strings.Contains(turn3Prompt, "partial-1 breakpoint-end") ||
		!strings.Contains(turn3Prompt, "partial-2 breakpoint-end") {
		t.Fatalf("turn 3 prompt missing expected interrupted context:\n%s", turn3Prompt)
	}
	if strings.Index(turn3Prompt, "partial-1 breakpoint-end") > strings.Index(turn3Prompt, "partial-2 breakpoint-end") {
		t.Fatalf("interrupted turns out of order in prompt:\n%s", turn3Prompt)
	}

	// Sidecar must be cleared after turn 3 consumed the pending interrupted turns.
	if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
		t.Fatalf("expected sidecar to be removed after consumption, stat err=%v", err)
	}

	// Wait for idle reclaim, then force cold session/load replay via session.items.
	sessionDir := filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid)
	waitCursorACPIdleReclaimed(t, sessionDir)

	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close failed: %v", err)
	}
	// Reset bridge session cache to simulate fresh cold load from store.db.
	rh.cursorACP().mu.Lock()
	active := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	active.BridgeMuForTest().Lock()
	delete(active.SessionsForTest(), sid)
	active.BridgeMuForTest().Unlock()

	items := fetchCursorACPSessionItems(t, n, sid)
	var summary []string
	for _, it := range items {
		if strings.Contains(it.Text, "<persona-acp-interrupted>") && it.Role == "user" {
			t.Fatalf("replayed user bubble leaked internal <persona-acp-interrupted> tag: %q", it.Text)
		}
		summary = append(summary, it.Role+":"+it.Kind+":"+it.Text)
	}
	joined := strings.Join(summary, "\n")
	for _, want := range []string{
		"user:text:UNCHECKPOINTED_STREAM_CANCEL turn1 prompt",
		"assistant:text:partial-1 breakpoint-end",
		"user:text:UNCHECKPOINTED_STREAM_CANCEL turn2 prompt",
		"assistant:text:partial-2 breakpoint-end",
		"user:text:Continue from breakpoint",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("replayed items missing %q:\n%s", want, joined)
		}
	}
}

func TestCursorACPPureToolCallInterrupted(t *testing.T) {
	uuid := "bbbbbbbb-1111-4222-8333-444444444444"
	n, _, _, workDir, traceFile, _ := setupCursorACPInterruptedTest(t, "normal", uuid, nil)

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "UNCHECKPOINTED_TOOL_CANCEL run sleep",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		for _, it := range fetchCursorACPSessionItems(t, n, sid) {
			if it.Kind == "tool_use" {
				return true
			}
		}
		return false
	})

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("interrupt failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "try something else",
	}); err != nil {
		t.Fatalf("send turn 2 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone
	})

	trace := readCursorACPTrace(t, traceFile)
	var turn2Prompt string
	for _, ev := range trace {
		if ev["event"] == "session/prompt" {
			txt, _ := ev["text"].(string)
			if strings.Contains(txt, "try something else") {
				turn2Prompt = txt
			}
		}
	}
	if !strings.Contains(turn2Prompt, "<interrupted-tools>") {
		t.Fatalf("expected <interrupted-tools> in turn 2 prompt:\n%s", turn2Prompt)
	}
}

func TestCursorACPImageMessageInterruptedReplayNoDuplicate(t *testing.T) {
	uuid := "cccccccc-1111-4222-8333-444444444444"
	n, rh, _, workDir, traceFile, _ := setupCursorACPInterruptedTest(t, "normal", uuid, nil)
	pngB64 := makeTestPNG(t, 48, 32)

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "UNCHECKPOINTED_STREAM_CANCEL inspect screenshot",
		"images":          []proto.Image{{Mime: "image/png", Data: pngB64}},
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	time.Sleep(80 * time.Millisecond)

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("interrupt failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	// Turn 2 completes; bridge injects turn 1's image into session/prompt blocks.
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "now explain the image",
	}); err != nil {
		t.Fatalf("send turn 2 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone
	})

	// Verify turn 2 session/prompt actually received 1 injected image block.
	trace := readCursorACPTrace(t, traceFile)
	gotTurn2Images := 0
	for _, ev := range trace {
		if ev["event"] == "session/prompt" {
			txt, _ := ev["text"].(string)
			if strings.Contains(txt, "now explain the image") {
				if cnt, ok := ev["images"].(float64); ok {
					gotTurn2Images = int(cnt)
				}
			}
		}
	}
	if gotTurn2Images != 1 {
		t.Fatalf("turn 2 session/prompt images = %d, want 1", gotTurn2Images)
	}

	// Force cold reload from store.db and verify the user image is NOT duplicated.
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close failed: %v", err)
	}
	rh.cursorACP().mu.Lock()
	active := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	active.BridgeMuForTest().Lock()
	delete(active.SessionsForTest(), sid)
	active.BridgeMuForTest().Unlock()

	items := fetchCursorACPSessionItems(t, n, sid)
	userImages := 0
	var imgItem proto.Item
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindImage {
			userImages++
			imgItem = it
		}
	}
	if userImages != 1 {
		t.Fatalf("replayed user image count = %d, want 1 (no duplicates!)", userImages)
	}
	// Verify session.image still resolves full image bytes from .persona-acp-images.
	fullRaw, err := nodeCall(t, n, "session.image", map[string]any{
		"session_id": sid,
		"item_id":    imgItem.ID,
	})
	if err != nil {
		t.Fatalf("session.image after replay failed: %v", err)
	}
	var fullImg proto.Image
	if err := json.Unmarshal(fullRaw, &fullImg); err != nil || fullImg.Data != pngB64 {
		t.Fatalf("session.image mismatch after replay")
	}
}

func TestCursorACPEmptyPartialAndEmptyThinkingInterrupted(t *testing.T) {
	uuid := "dddddddd-1111-4222-8333-444444444444"
	n, _, _, workDir, traceFile, _ := setupCursorACPInterruptedTest(t, "normal", uuid, nil)

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "UNCHECKPOINTED_EMPTY_CANCEL hello",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	time.Sleep(80 * time.Millisecond)

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("interrupt failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "follow up after empty partial",
	}); err != nil {
		t.Fatalf("send turn 2 failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone
	})

	trace := readCursorACPTrace(t, traceFile)
	var turn2Prompt string
	for _, ev := range trace {
		if ev["event"] == "session/prompt" {
			txt, _ := ev["text"].(string)
			if strings.Contains(txt, "follow up after empty partial") {
				turn2Prompt = txt
			}
		}
	}
	if strings.Contains(turn2Prompt, "<assistant") {
		t.Fatalf("empty partial should not emit <assistant> tag:\n%s", turn2Prompt)
	}
}

func TestCursorACPCancelTimeoutReclaimsStuckWorkerAndPreservesQueue(t *testing.T) {
	t.Cleanup(cursor.SetACPCancelSettleTimeoutForTest(150 * time.Millisecond))

	uuid := "eeeeeeee-1111-4222-8333-444444444444"
	n, _, _, workDir, traceFile, _ := setupCursorACPInterruptedTest(t, "normal", uuid, nil)

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "HOLD_IGNORE_CANCEL stuck turn",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	time.Sleep(80 * time.Millisecond)

	// Queue a follow-up message while the stuck worker is busy.
	sendRaw, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "queued after stuck cancel",
	})
	if err != nil {
		t.Fatalf("queue send failed: %v", err)
	}
	var sendRes struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(sendRaw, &sendRes); err != nil || !sendRes.Queued {
		t.Fatalf("expected queued=true, got %s", string(sendRaw))
	}

	// Interrupt must time out at 150ms, reclaim stuck worker without wiping s.queued,
	// return settled=true, and let runTurnLoop respawn a fresh worker to drain the queued message.
	intrRaw, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("session.interrupt failed: %v", err)
	}
	var intrRes struct {
		Settled bool `json:"settled"`
	}
	if err := json.Unmarshal(intrRaw, &intrRes); err != nil || !intrRes.Settled {
		t.Fatalf("interrupt response = %s, want settled=true", string(intrRaw))
	}

	// Wait for queued turn 2 to complete on the respawned worker.
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusDone && len(row.Queued) == 0
	})

	items := fetchCursorACPSessionItems(t, n, sid)
	hasReply := false
	for _, it := range items {
		if it.IsError {
			t.Fatalf("stuck cancel must settle as user stop without error bubble, got error item: %+v", it)
		}
		if it.Role == "assistant" && it.Kind == "text" && strings.Contains(it.Text, "queued after stuck cancel") {
			hasReply = true
		}
	}
	if !hasReply {
		t.Fatalf("queued message was not processed after stuck worker reclaim; items=%+v", items)
	}

	// Confirm two distinct subprocess PIDs were spawned (old stuck worker reclaimed, new worker loaded).
	pids := map[int]bool{}
	for _, ev := range readCursorACPTrace(t, traceFile) {
		if ev["event"] == "spawn" {
			if pid, ok := ev["pid"].(float64); ok && pid > 0 {
				pids[int(pid)] = true
			}
		}
	}
	if len(pids) < 2 {
		t.Fatalf("expected >= 2 distinct worker PIDs after stuck reclaim, got %v", pids)
	}
}

func TestCursorACPInterruptCancelsPendingCard(t *testing.T) {
	uuid := "ffffffff-1111-4222-8333-444444444444"
	cardUnblock := make(chan struct{})
	t.Cleanup(func() { close(cardUnblock) })
	n, _, _, workDir, traceFile, getNotifies := setupCursorACPInterruptedTest(t, "normal", uuid, func(_ proto.Interaction) proto.Resolution {
		<-cardUnblock
		return proto.Resolution{Dismiss: true}
	})

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "HOLD_ASK_CARD_CANCEL ask something",
		"permission_mode": "default",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusBlocked
	})

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.interrupt failed: %v", err)
	}

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	// Verify ACP received cancelled outcome for the pending ask card.
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		for _, ev := range readCursorACPTrace(t, traceFile) {
			if ev["event"] == "ask_card_outcome" {
				res, _ := ev["result"].(string)
				if strings.Contains(res, `"cancelled"`) {
					return true
				}
			}
		}
		return false
	})

	// Verify interaction.cancel notification was emitted to withdraw the card on the hub.
	foundCancelNotify := false
	for _, ev := range getNotifies() {
		if ev.Method == "interaction.cancel" {
			foundCancelNotify = true
			break
		}
	}
	if !foundCancelNotify {
		t.Fatalf("expected interaction.cancel notification to withdraw pending card")
	}
}

func TestCursorACPMissingStoreDBFirstTurnRecoveryAndIdleSuppression(t *testing.T) {
	t.Cleanup(cursor.SetACPIdleTimeoutForTest(120 * time.Millisecond))

	uuid := "12345678-1111-4222-8333-444444444444"
	n, rh, home, workDir, _, _ := setupCursorACPInterruptedTest(t, "no_store_db_until_complete", uuid, nil)

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"prompt":          "UNCHECKPOINTED_STREAM_CANCEL first turn no store",
		"permission_mode": "bypassPermissions",
	})
	if err != nil {
		t.Fatalf("session.start failed: %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &startRes)
	sid := startRes.Session.SessionID

	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusWorking
	})
	time.Sleep(80 * time.Millisecond)

	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("interrupt failed: %v", err)
	}
	waitCursorACPCondition(t, 5*time.Second, func() bool {
		row := findCursorACPSessionRow(t, n, sid)
		return row != nil && row.Status == proto.StatusIdle
	})

	// Confirm store.db does NOT exist yet.
	storeDB := filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid, "store.db")
	if _, err := os.Stat(storeDB); !os.IsNotExist(err) {
		t.Fatalf("expected store.db not to exist yet, stat err=%v", err)
	}

	// Wait > 2.5x idle timeout: worker MUST NOT be idle-reclaimed because no checkpoint exists yet.
	time.Sleep(320 * time.Millisecond)
	rh.cursorACP().mu.Lock()
	active := rh.cursorACP().active
	rh.cursorACP().mu.Unlock()
	active.BridgeMuForTest().Lock()
	s := active.SessionsForTest()[sid]
	active.BridgeMuForTest().Unlock()
	s.MuLockForTest()
	alive := s.ProcForTest() != nil && s.ProcForTest().Alive()
	s.MuUnlockForTest()
	if !alive {
		t.Fatalf("worker was idle-reclaimed despite missing store.db checkpoint and pending interrupted turn")
	}

	// Now simulate cold restart with missing store.db (close worker + clear in-memory session cache).
	if _, err := nodeCall(t, n, "session.close", map[string]any{"session_id": sid}); err != nil {
		t.Fatalf("session.close failed: %v", err)
	}
	active.BridgeMuForTest().Lock()
	delete(active.SessionsForTest(), sid)
	active.BridgeMuForTest().Unlock()

	// View endpoint (session.items) must gracefully restore bubbles from sidecar without failing.
	items := fetchCursorACPSessionItems(t, n, sid)
	hasUser, hasAsst := false, false
	var firstID string
	for _, it := range items {
		if firstID == "" {
			firstID = it.ID
		}
		if it.Role == "user" && it.Kind == "text" && strings.Contains(it.Text, "first turn no store") {
			hasUser = true
		}
		if it.Role == "assistant" && it.Kind == "text" && strings.Contains(it.Text, "partial-1 breakpoint-end") {
			hasAsst = true
		}
	}
	if !hasUser || !hasAsst {
		t.Fatalf("missing store.db view did not restore sidecar bubbles: %+v", items)
	}
	// session.item must also succeed on missing store.db.
	if _, err := nodeCall(t, n, "session.item", map[string]any{
		"session_id": sid,
		"item_id":    firstID,
	}); err != nil {
		t.Fatalf("session.item on missing store.db failed: %v", err)
	}

	// Send endpoint must map missing store.db to recoverable error code cursor_acp_store_missing.
	_, sendErr := nodeCall(t, n, "session.send", map[string]any{
		"session_id": sid,
		"text":       "try sending on missing store",
	})
	if rpcCode(sendErr) != cursor.ECodeCursorACPStoreMissing {
		t.Fatalf("session.send on missing store.db err = %v (code=%q), want code %q", sendErr, rpcCode(sendErr), cursor.ECodeCursorACPStoreMissing)
	}
}
