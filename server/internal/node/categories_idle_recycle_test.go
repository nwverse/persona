package node

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #20009: an already-idle (done) resident Claude process can keep a stale background-task
// inventory — the empty background_tasks_changed update that clears finished tasks was missed
// (long-lived Lark-driven conversation) — while the conversation's PERSONA_CATEGORIES has since
// accumulated stricter tags. The categories transition must re-sync the inventory and recycle
// the idle process with the new categories instead of refusing every message with
// assistant_categories_busy until the process is killed by hand.
func TestCategoriesStaleIdleTUIResyncDeliversFollowUp(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := context.Background()
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "turn 1", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)
	if p1 == nil {
		t.Fatal("no resident process after turn 1")
	}

	// Reproduce the production deadlock state: the turn is done (f.idle saw !busy) but the
	// process still carries a non-empty task list from an earlier background_tasks_changed
	// event, and no empty clearing event was observed. Any held input bookkeeping is gone.
	p1.mu.Lock()
	p1.tasks = []string{"Sleep 23 minutes"}
	p1.tasksObserved = true
	p1.written = nil
	p1.mu.Unlock()

	// The bridge already published the cleared inventory, but the resident missed it.
	// Relay the bridge's actual refresh output through the fake CLI's control stream.
	var output bytes.Buffer
	bridge := &tuiBridge{out: &tuiOut{w: &output}, tr: newTUITranslator()}
	const idleScreen = "bypass permissions on"
	bridge.screenState(idleScreen)
	output.Reset()
	bridge.control(ctx, []byte(`{"type":"control_request","request_id":"snapshot","request":{"subtype":"initialize"}}`), true)
	bridge.screenState(idleScreen)
	extraPath := filepath.Join(f.dir, "control-extra.jsonl")
	if err := os.WriteFile(extraPath, output.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(extraPath) })

	sensitive := []string{"finance", "emotion"}
	f.n.setSessionCategories(id, &sensitive, false)
	if !f.n.categoriesStale(p1, cwd) || !f.n.categoriesStricterFor(p1, cwd) {
		t.Fatal("expected stale stricter categories before the send")
	}

	// Before the fix this returns CodeConversationBusy permanently (the stale tasks keep
	// workingLocked() true on an otherwise idle process).
	if _, err := f.n.assistantSend(ctx, id, cwd, "claude", "promoted categories", nil, "", "", cliExec()); err != nil {
		t.Fatalf("idle stale-categories send should recycle the resident process, got: %v", err)
	}
	f.idle(t, id)

	p2 := f.proc(id)
	if p2 == nil || p2 == p1 {
		t.Fatalf("expected the stale idle resident to be replaced; p1=%p p2=%v", p1, p2)
	}
	if val, ok := envCategories(p2.cmd.Env); !ok || val != "emotion,finance" {
		t.Fatalf("recycled process categories env: ok=%v val=%q, want emotion,finance", ok, val)
	}
	if !strings.Contains(f.file("stdin.jsonl"), "promoted categories") {
		t.Fatal("replacement process did not receive the follow-up")
	}
}

// The #13246 guard must survive the idle-recycle escape: when the re-synced inventory still
// reports a running background task (the fake CLI answers initialize with its unsupported
// control error and no clearing event), the stricter categories transition keeps refusing
// with CodeConversationBusy and leaves the process untouched.
func TestCategoriesStaleIdleWithLiveTaskStillRefusesBusy(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	f := cliTest(t)
	ctx := context.Background()
	cwd := prepareCategoriesDir(t, f.n, ".persona/assistant", []string{})

	id, err := f.n.assistantSend(ctx, "", cwd, "claude", "turn 1", nil, "", "", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p1 := f.proc(id)

	p1.mu.Lock()
	p1.tasks = []string{"Sleep 23 minutes"}
	p1.tasksObserved = true
	p1.written = nil
	p1.mu.Unlock()

	sensitive := []string{"finance", "emotion"}
	f.n.setSessionCategories(id, &sensitive, false)

	_, err = f.n.assistantSend(ctx, id, cwd, "claude", "promoted categories while task runs", nil, "", "", cliExec())
	assertConversationBusy(t, err)
	if f.proc(id) != p1 {
		t.Fatal("a process with a still-running background task must not be recycled for categories")
	}
}
