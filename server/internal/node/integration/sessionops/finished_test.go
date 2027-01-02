package sessionops_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// panes.list labels the terminal a stopped agent left with its session; "Close finished terminals"
// (panes.close_finished) lists those as they are now (preview: nothing closed), closes only the ones the user
// confirmed when it names them, and never a plain shell the user opened.
func TestCloseFinishedTerminals(t *testing.T) {
	const sidA = "0d000000-0000-4000-8000-00000000000a"
	n := startNode(t, nil)
	f := n.listenTerminal()
	f.configureClaude(sidA, "", t.TempDir())
	f.mu.Lock()
	f.agentLeft = true
	f.finishedWithNeighbor = true
	f.mu.Unlock()
	n.configure()
	call := func(method string, params map[string]any) (map[string]any, error) {
		t.Helper()
		got := n.call(method, params)
		if got.result == "" {
			t.Fatalf("%s: %+v", method, got)
		}
		var res map[string]any
		err := json.Unmarshal([]byte(got.result), &res)
		return res, err
	}
	res, err := call("panes.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if s := string(b); !strings.Contains(s, `"pane":"w1:p1"`) || !strings.Contains(s, `"agent_session":"`+sidA+`"`) ||
		strings.Count(s, `"agent_session"`) != 1 {
		t.Fatalf("panes.list = %s", s)
	}

	res, err = call("panes.close_finished", map[string]any{"preview": true})
	if b, _ := json.Marshal(res["closed"]); err != nil || !strings.Contains(string(b), `"pane":"w1:p1"`) || strings.Contains(string(b), "w1:p2") {
		t.Fatalf("preview = %v, %v", res, err)
	}
	res, err = call("panes.close_finished", map[string]any{"panes": "w1:p9"})
	if b, _ := json.Marshal(res["closed"]); err != nil || string(b) != "[]" {
		t.Fatalf("not confirmed = %v, %v", res, err)
	}
	if got := f.got(); len(got) != 0 {
		t.Errorf("closed the agent's terminal: %q", got)
	}

	res, err = call("panes.close_finished", map[string]any{"panes": "w1:p1"})
	if b, _ := json.Marshal(res["closed"]); err != nil || !strings.Contains(string(b), `"pane":"w1:p1"`) {
		t.Fatalf("close = %v, %v", res, err)
	}
	if got := f.got(); len(got) != 1 || !strings.Contains(got[0], "w1:t1") {
		t.Errorf("closed %q", got)
	}
}
