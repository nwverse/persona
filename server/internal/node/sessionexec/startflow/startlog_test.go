package startflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSendWaitsForTheStart(t *testing.T) {
	var l State
	l.add("s1", &startRec{done: make(chan struct{}), session: proto.Session{SessionID: "s1", Starting: true}})
	if got := l.Listed(nil); len(got) != 1 || !got[0].Starting {
		t.Fatalf("a starting session is listed as starting: %+v", got)
	}
	if l.Listed(map[string]bool{"s1": true}) != nil {
		t.Fatal("one herdr lists already is not listed twice")
	}
	waited := make(chan error, 1)
	go func() { waited <- l.Wait(context.Background(), "s1") }()
	select {
	case <-waited:
		t.Fatal("a send did not wait for the start")
	case <-time.After(50 * time.Millisecond):
	}
	l.finish("s1", nil)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("the send never went")
	}
	if l.get("s1") != nil || l.Listed(nil) != nil {
		t.Fatal("a started session is left to herdr's list")
	}
	if err := l.Wait(context.Background(), "other"); err != nil {
		t.Fatal("a session that is not starting does not wait")
	}
}

func TestFailedStartIsShownAndAnswersSends(t *testing.T) {
	var l State
	l.add("s1", &startRec{done: make(chan struct{}), session: proto.Session{SessionID: "s1", Starting: true}})
	l.finish("s1", errors.New("claude did not become ready"))
	err := l.Wait(context.Background(), "s1")
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("send after a failed start: %v", err)
	}
	got := l.Listed(nil)
	if len(got) != 1 || got[0].Starting || got[0].StartError == "" || got[0].Status != proto.StatusOffline {
		t.Fatalf("a failed start is listed with its error: %+v", got)
	}
}

func TestRecoveryKeepsPendingStartsWaiting(t *testing.T) {
	var l State
	r := &startRec{done: make(chan struct{}), session: proto.Session{SessionID: "s1", Starting: true}}
	l.add("s1", r)
	l.Recovered("s1")
	if l.get("s1") != r {
		t.Fatal("finding a pane before an async start finishes must not release queued messages")
	}
	l.finish("s1", nil)
	if err := l.Wait(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
}

func TestTabNameBeforeAndAfterTheTab(t *testing.T) {
	var l State
	l.add("s1", &startRec{done: make(chan struct{})})
	if kept, _ := l.NameTab("s1", "fix-login"); !kept {
		t.Fatal("a name before the tab exists is kept for it")
	}
	if name := l.TabCreated("s1", "t1"); name != "fix-login" {
		t.Fatalf("the new tab gets the kept name, got %q", name)
	}
	if kept, tab := l.NameTab("s1", "other"); kept || tab != "t1" {
		t.Fatalf("once the tab exists it is renamed directly: %v %q", kept, tab)
	}
	l.finish("s1", nil)
	if kept, tab := l.NameTab("s1", "x"); kept || tab != "" {
		t.Fatal("a started session is renamed the normal way")
	}
}

func TestFailedAsyncStartCanRestartUnderItsID(t *testing.T) {
	var l State
	t.Cleanup(l.Close)
	failed := &startRec{done: make(chan struct{}), session: proto.Session{SessionID: "session", Starting: true}}
	if err := l.add("session", failed); err != nil {
		t.Fatal(err)
	}
	if err := l.restart("session", failed, &startRec{done: make(chan struct{})}); !errors.Is(err, ErrStartNotWaiting) {
		t.Errorf("restarted a start still running: %v", err)
	}
	l.finish("session", sessionexec.Refusal(proto.CodeShellWaiting, "waiting", map[string]any{"line": "q?"}))
	if err := l.Wait(context.Background(), "session"); errorCode(err) != proto.CodeShellWaiting {
		t.Fatalf("wait: %v", err)
	}
	if err := l.add("session", &startRec{done: make(chan struct{})}); err == nil || !strings.Contains(err.Error(), "already starting") {
		t.Errorf("add over a failed start: %v", err)
	}
	again := &startRec{done: make(chan struct{}), session: proto.Session{SessionID: "session", Starting: true}}
	if err := l.restart("session", failed, again); err != nil {
		t.Fatal(err)
	}
	if err := l.restart("session", failed, &startRec{done: make(chan struct{})}); !errors.Is(err, ErrStartNotWaiting) {
		t.Errorf("restarted twice: %v", err)
	}
	if r, _ := l.Failed("session"); r != nil {
		t.Error("listed as failed while starting again")
	}
	if got := l.Listed(nil); len(got) != 1 || !got[0].Starting || got[0].StartErrorCode != "" {
		t.Errorf("listed %+v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := l.Wait(ctx, "session"); err == nil || errorCode(err) != "" {
		t.Errorf("a message did not wait for the new start: %v", err)
	}
	l.finish("session", nil)
	if err := l.Wait(context.Background(), "session"); err != nil {
		t.Errorf("after the new start: %v", err)
	}
}

// A Retry named to the kept tab (in_pane) whose question is still open fails at once with the question, its answers
// and a renewed kept_until, rather than wait out the question again; no new tab is opened and nothing is typed.

// Only one start holds a kept tab at a time; the others are refused until it is released, and a released tab is
// kept again (startremedy.go).
func TestKeptTabIsClaimedOnce(t *testing.T) {
	var l State
	n := l.Tabs(new(sync.Mutex), new(panes.PaneBook))
	created := &host.Created{Pane: host.PaneRef{ID: "w1:p2", Kind: host.Herdr}, SlotID: "w1:t2", SpaceID: "w1"}
	n.mu.Lock()
	l.kept = map[string]keptStart{
		"w1:p2": {created: created, until: time.Now().Add(time.Minute)},
	}
	n.mu.Unlock()
	start := make(chan struct{})
	got := make(chan *Claim, 2)
	for range 2 {
		go func() {
			<-start
			c, err := n.Claim("w1:p2")
			if c == nil && errorCode(err) != "start_tab_taken" {
				t.Errorf("the second claim: %v", err)
			}
			got <- c
		}()
	}
	close(start)
	var held *Claim
	for range 2 {
		if c := <-got; c != nil {
			if held != nil {
				t.Fatal("kept tab was claimed twice")
			}
			held = c
		}
	}
	if held == nil {
		t.Fatal("kept tab was not claimed")
	}
	if _, ok := n.Available("w1:p2"); ok {
		t.Error("start.keys could type into a held tab")
	}
	held.Release()
	if c, err := n.Claim("w1:p2"); c == nil || err != nil {
		t.Errorf("a released tab is not kept again: %v", err)
	}
}

func TestCodexStalledCodeSurvivesStartLog(t *testing.T) {
	var starts State
	rec := &startRec{done: make(chan struct{})}
	starts.add("pending", rec)
	starts.finish("pending", fmt.Errorf("start failed: %w", &rpc.Error{Code: proto.CodeAgentStartStalled, Message: "stalled"}))
	if rec.session.StartErrorCode != proto.CodeAgentStartStalled {
		t.Fatalf("session lost code: %+v", rec.session)
	}
	if code := errorCode(starts.Wait(context.Background(), "pending")); code != proto.CodeAgentStartStalled {
		t.Fatalf("wait lost code: %s", code)
	}
}

func errorCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
