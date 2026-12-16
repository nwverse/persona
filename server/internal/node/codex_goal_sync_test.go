package node

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type goalRPCFixture struct {
	mu      sync.Mutex
	status  string
	failSet bool
	gets    int
	sets    []map[string]any
}

func (f *goalRPCFixture) respond(method string, p map[string]any) (any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "thread/goal/get":
		f.gets++
		status := f.status
		if status == "" {
			return map[string]any{"goal": nil}, true
		}
		return map[string]any{"goal": map[string]any{"status": status}}, true
	case "thread/goal/set":
		params := map[string]any{}
		for k, v := range p {
			params[k] = v
		}
		f.sets = append(f.sets, params)
		if f.failSet {
			return &codexError{Code: -32600, Message: "no goal exists"}, true
		}
		if status, _ := p["status"].(string); status != "" {
			f.status = status
		}
		return map[string]any{}, true
	}
	return nil, false
}

func (f *goalRPCFixture) setCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}

func newGoalSyncNode(t *testing.T, status string, fail bool) (*Node, *goalRPCFixture, string) {
	t.Helper()
	n := remoteTestNode(t)
	home := t.TempDir()
	thread := remoteRaw
	rpc := &goalRPCFixture{status: status, failSet: fail}
	f := &remoteFixture{home: home, threads: []string{thread}, response: rpc.respond}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	connectFixtureEndpoint(t, n, home, "goal-sync", "ws"+strings.TrimPrefix(server.URL, "http"))
	id := n.registerCodex(home, thread, "")
	return n, rpc, id
}

func TestCodexGoalSyncPausesResumesAndDoesNotRetryFailure(t *testing.T) {
	n, rpc, id := newGoalSyncNode(t, proto.GoalActive, false)
	ctx := context.Background()
	pause := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(id), Waiting: true, Generation: "park-1"}
	reply, err := n.codexGoalSync(ctx, pause)
	if err != nil || reply.Action != assistantwire.GoalSyncPaused {
		t.Fatalf("pause = %+v, %v", reply, err)
	}
	if _, err := n.codexGoalSync(ctx, pause); err != nil {
		t.Fatal(err)
	}
	if got := rpc.setCount(); got != 1 {
		t.Fatalf("duplicate park sent %d goal/set calls, want 1", got)
	}
	wake := pause
	wake.Waiting, wake.Generation = false, "clear"
	reply, err = n.codexGoalSync(ctx, wake)
	if err != nil || reply.Action != assistantwire.GoalSyncResumed {
		t.Fatalf("resume = %+v, %v", reply, err)
	}
	if got := rpc.setCount(); got != 2 {
		t.Fatalf("resume sent %d total goal/set calls, want 2", got)
	}
	for _, p := range rpc.sets {
		if len(p) != 2 || p["threadId"] != remoteRaw {
			t.Fatalf("status-only set carried unexpected fields: %v", p)
		}
	}

	failing, failedRPC, failedID := newGoalSyncNode(t, proto.GoalActive, true)
	failedParams := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(failedID), Waiting: true, Generation: "park-fail"}
	for i := 0; i < 3; i++ {
		reply, err = failing.codexGoalSync(ctx, failedParams)
		if err != nil || reply.Action != assistantwire.GoalSyncFailed {
			t.Fatalf("failed attempt %d = %+v, %v", i, reply, err)
		}
	}
	if got := failedRPC.setCount(); got != 1 {
		t.Fatalf("failed generation was retried %d times, want exactly 1", got)
	}
}

func TestCodexGoalWakeCheckRefusesTerminalDialogsWithoutTyping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"permission", screenFixture(t, "codex-0.163.0-exec-approval-120.txt")},
		{"hooks review", codexHooksReviewScreen},
		{"folder trust", codexTrustDialogs(t)["0.167"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := cxTerminalNode(t, proto.StatusIdle, "0.172.0", "gpt-a", "medium")
			n.mu.Lock()
			n.panes[cxPane] = cxID
			n.mu.Unlock()
			f.setScreen(cxPane, tc.screen)
			reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
				SessionID: wireids.SessionID(cxID), Waiting: false, Generation: "wake-dialog", WakeCheck: true,
			})
			if err != nil || reply.Action != assistantwire.GoalSyncFailed || reply.Error == "" {
				t.Fatalf("dialog wake reply = %+v, err=%v", reply, err)
			}
			if typed := cxTyped(f); len(typed) != 0 {
				t.Fatalf("wake typed into dialog: %q", typed)
			}
		})
	}
}

func TestCodexGoalSyncLeavesMissingAndUserPausedGoalsAlone(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		waiting      bool
	}{
		{"missing", "", true},
		{"user paused", proto.GoalPaused, false},
		{"blocked", proto.GoalBlocked, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, rpc, id := newGoalSyncNode(t, tc.status, false)
			reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
				SessionID: wireids.SessionID(id), Waiting: tc.waiting, Generation: "g1",
			})
			if err != nil || reply.Action != assistantwire.GoalSyncUnchanged {
				t.Fatalf("sync = %+v, %v", reply, err)
			}
			if rpc.setCount() != 0 {
				t.Fatalf("untouched goal sent %d mutations", rpc.setCount())
			}
		})
	}
}

func TestCodexGoalErrorCodeClassifiesTerminalFailures(t *testing.T) {
	terminalRefusal := refusal(notDelivered, "terminal finished", map[string]any{"reason": "terminal_finished"})
	for _, tc := range []struct {
		name string
		err  error
		want assistantwire.GoalSyncErrorCode
	}{
		{"sentinel", errTerminalFinished, assistantwire.GoalSyncErrorTerminalFinished},
		{"rpc refusal data", terminalRefusal, assistantwire.GoalSyncErrorTerminalFinished},
		{"codex thread missing", &codexError{Code: -32600, Message: "thread 01a24183 not found"}, assistantwire.GoalSyncErrorThreadMissing},
		{"codex no goal", &codexError{Code: -32600, Message: "cannot update goal: no goal exists"}, assistantwire.GoalSyncErrorNoGoal},
		{"busy writer stays transient", errors.New("another message is being typed"), ""},
		{"deadline stays transient", context.DeadlineExceeded, ""},
		{"nil", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexGoalErrorCode(tc.err); got != tc.want {
				t.Fatalf("codexGoalErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// TestCodexGoalForceWakeRestoresPausedWithoutOwnership covers #33849 gap 3: a lost/stale
// pauseOwned marker must not stop the live ForceWake barrier from restoring and confirming active.
func TestCodexGoalForceWakeRestoresPausedWithoutOwnership(t *testing.T) {
	n, rpc, id := newGoalSyncNode(t, proto.GoalPaused, false)
	reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
		SessionID: wireids.SessionID(id), Waiting: false, Generation: "wake:wait:1", WakeCheck: true, ForceWake: true})
	if err != nil || reply.Action != assistantwire.GoalSyncResumed || rpc.setCount() != 1 || rpc.gets < 2 {
		t.Fatalf("ForceWake reply=%+v err=%v sets=%d gets=%d", reply, err, rpc.setCount(), rpc.gets)
	}
}

func TestCodexGoalForceWakeLeavesActiveAlone(t *testing.T) {
	n, rpc, id := newGoalSyncNode(t, proto.GoalActive, false)
	reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
		SessionID: wireids.SessionID(id), Waiting: false, Generation: "wake:wait:1", ForceWake: true})
	if err != nil || reply.Action != assistantwire.GoalSyncUnchanged || rpc.setCount() != 0 {
		t.Fatalf("active ForceWake reply=%+v err=%v sets=%d", reply, err, rpc.setCount())
	}
}

func TestCodexGoalSyncReplyCarriesTerminalCode(t *testing.T) {
	n, _, id := newGoalSyncNode(t, proto.GoalActive, true)
	// The fixture fails thread/goal/set with "no goal exists".
	reply, err := n.codexGoalSync(context.Background(), assistantwire.GoalSyncParams{
		SessionID: wireids.SessionID(id), Waiting: true, Generation: "park-no-goal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Action != assistantwire.GoalSyncFailed {
		t.Fatalf("action = %q, want failed", reply.Action)
	}
	if reply.Code != assistantwire.GoalSyncErrorNoGoal {
		t.Fatalf("code = %q, want no_goal (error=%q)", reply.Code, reply.Error)
	}
}
