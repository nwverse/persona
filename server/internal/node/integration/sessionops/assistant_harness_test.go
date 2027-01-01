package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sessionLog struct {
	mu  sync.Mutex
	out strings.Builder
}

func (s *sessionLog) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(b)
}

func (s *sessionLog) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.out.String() }

func nodeCall(t *testing.T, n *testNode, method string, params any) (json.RawMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(n.ctx, 60*time.Second)
	defer cancel()
	var out json.RawMessage
	if b, ok := params.([]byte); ok {
		params = json.RawMessage(b)
	}
	err := n.hub.Call(ctx, method, params, &out)
	return out, err
}

func callMap(n *testNode, method string, params any) (map[string]any, error) {
	b, err := nodeCall(n.t, n, method, params)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	err = json.Unmarshal(b, &m)
	return m, err
}

func rpcCode(err error) string {
	if re, ok := errors.AsType[*rpc.Error](err); ok {
		return re.Code
	}
	return ""
}

func awaitCondition(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.After(patience)
	for !ready() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func savedRecord(n *testNode, id string) (recordtest.Row, bool) {
	var put struct {
		Session string         `json:"session_id"`
		State   recordtest.Row `json:"state"`
	}
	all := n.events("state.put")
	for i := len(all) - 1; i >= 0; i-- {
		put.State = recordtest.Row{}
		if json.Unmarshal([]byte(all[i]), &put) == nil && put.Session == id {
			return put.State, true
		}
	}
	return recordtest.Row{}, false
}

func awaitRecord(n *testNode, id string, ok func(recordtest.Row) bool) recordtest.Row {
	n.t.Helper()
	var row recordtest.Row
	n.until("state.put for "+id, func() bool {
		v, found := savedRecord(n, id)
		row = v
		return found && ok(v)
	})
	return row
}

func listRows(n *testNode) map[string]proto.Session {
	b, err := nodeCall(n.t, n, "sessions.list", map[string]any{})
	var list struct{ Sessions []proto.Session }
	if err != nil || json.Unmarshal(b, &list) != nil {
		n.t.Fatalf("sessions.list: %.200s %v", b, err)
	}
	rows := map[string]proto.Session{}
	for _, s := range list.Sessions {
		rows[s.SessionID] = s
	}
	return rows
}

func feedAssistant(n *testNode, p *nodeassistant.Process, lines ...string) {
	p.Read(n.node, strings.NewReader(strings.Join(lines, "\n")+"\n"))
}

func nowOf(p *nodeassistant.Process) agentexec.ProcessRun { _, v, _ := p.Stands(); return v }

func testProc(s agentexec.ProcessStart, run ...agentexec.ProcessRun) *nodeassistant.Process {
	var r agentexec.ProcessRun
	if len(run) > 0 {
		r = run[0]
	}
	return nodeassistant.NewProcess(s, r, modelswitch.Execution{}, nil)
}

func assistantProjectPath(home, id string) string {
	path := filepath.Join(home, ".persona", "assistant")
	if real, e := filepath.EvalSymlinks(home); e == nil {
		path = filepath.Join(real, ".persona", "assistant")
	}
	return filepath.Join(home, ".claude", "projects", regexp.MustCompile("[^A-Za-z0-9]").ReplaceAllString(path, "-"), id+".jsonl")
}

func goroutineAt(status, frame string) bool {
	var stacks strings.Builder
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	for goroutine := range strings.SplitSeq(stacks.String(), "\n\n") {
		header, _, _ := strings.Cut(goroutine, "\n")
		if strings.Contains(header, status) && strings.Contains(goroutine, frame) {
			return true
		}
	}
	return false
}

func argAfter(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func unanswered(p *nodeassistant.Process) []agentexec.ProcessInput {
	p.CommandLifecycle("another message", "queued")
	return p.HeldInputs()
}
