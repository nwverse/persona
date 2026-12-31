//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskStartNamesTabAfterSlowModel(t *testing.T) {
	s, f := newQuietService(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	f.tabModelEntered, f.tabModelGate, f.tabReply = entered, gate, "Async Login\n(second line is ignored)"
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	f.startReply = func(params map[string]any, sess *proto.Session) *proto.StartInstead {
		requested, _ := params["tab_name"].(string)
		sess.SpaceKind, sess.SlotID, sess.SlotName = "herdr", "w1:t1", requested
		return nil
	}
	task := PlanTask{Title: "Inspect the failure", Prompt: "Inspect the failure", Machine: "box", Cwd: "/code/app",
		Readonly: true, Permission: "plan"}
	type startResult struct {
		mid, sid string
		err      error
	}
	done := make(chan startResult, 1)
	go func() {
		mid, sid, err := s.startTaskAgent(context.Background(), &task, false)
		done <- startResult{mid, sid, err}
	}()
	var started startResult
	select {
	case started = <-done:
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatal("the task start waited for the naming model")
	}
	if started.err != nil || started.mid != "box" || started.sid == "" {
		release()
		t.Fatalf("start = %q/%q, %v", started.mid, started.sid, started.err)
	}
	f.mu.Lock()
	startParams := f.starts[0]
	f.mu.Unlock()
	if got := startParams["tab_name"]; got != "inspect-the-failure" {
		t.Fatalf("local placeholder = %q, want inspect-the-failure", got)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the returned session was not named in the background")
	}
	release()
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	renames := append([]map[string]any(nil), f.sends...)
	f.mu.Unlock()
	if len(renames) != 1 {
		t.Fatalf("renames = %v", renames)
	}
	params := renames[0]["rename"].(map[string]any)
	if params["session_id"] != started.sid || params["tab_id"] != "w1:t1" ||
		params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename = %v", params)
	}
	if got := s.agentNaming().DisplayName("box", proto.Session{SessionID: started.sid}); got != "Async Login" {
		t.Fatalf("display title after the guarded rename = %q", got)
	}
}

func TestLocalTabNameTaskStart(t *testing.T) {
	s, f := newQuietService(t)
	f.tabReply = "解决 PR #13875 合并冲突"
	f.startReply = func(params map[string]any, sess *proto.Session) *proto.StartInstead {
		requested, _ := params["tab_name"].(string)
		sess.SpaceKind, sess.SlotID, sess.SlotName = "herdr", "w1:t1", requested
		return nil
	}
	const title = "再解 PR #13875 合并冲突"
	task := PlanTask{Title: title, Prompt: title, Machine: "box", Cwd: "/code/app", Readonly: true, Permission: "plan"}
	_, sid, err := s.startTaskAgent(t.Context(), &task, false)
	if err != nil || sid == "" {
		t.Fatalf("start = %q, %v", sid, err)
	}
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 || f.starts[0]["tab_name"] != "persona" {
		t.Fatalf("want a task start with the persona placeholder, got %v", f.starts)
	}
	if len(f.tabAsked) != 1 || !strings.Contains(f.tabAsked[0], "<task>\n"+title+"\n</task>") || !strings.Contains(f.tabAsked[0], "<title_language>Chinese</title_language>") {
		t.Fatalf("want the original task title and language hint sent for naming, got %v", f.tabAsked)
	}
	if len(f.sends) != 1 {
		t.Fatalf("renames = %v", f.sends)
	}
	rename := f.sends[0]["rename"].(map[string]any)
	if rename["session_id"] != sid || rename["expected_tab_name"] != "persona" || rename["tab_name"] != "解决 PR #13875 合并冲突" {
		t.Fatalf("guarded rename = %v", rename)
	}
}
