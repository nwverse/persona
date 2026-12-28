package classic

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
)

type herdrFail struct{ Code, Message string }

type herdrCall struct {
	Method string
	Params map[string]any
}

func (c herdrCall) String() string {
	b, _ := json.Marshal(c.Params)
	return c.Method + " " + string(b)
}

func call(method string, params map[string]any) string {
	return herdrCall{Method: method, Params: params}.String()
}

func assertTrace(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("trace:\n got: %v\nwant: %v", got, want)
	}
}

type fakeHerdr struct {
	sock string

	mu         sync.Mutex
	log        []herdrCall
	on         map[string]func(map[string]any) any
	replyLimit int
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	dir, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "herdr.sock")
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &fakeHerdr{sock: sock, on: map[string]func(map[string]any) any{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeHerdr) serve(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	_ = json.Unmarshal(line, &req)
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	f.mu.Lock()
	f.log = append(f.log, herdrCall{Method: req.Method, Params: req.Params})
	h := f.on[req.Method]
	limit := f.replyLimit
	f.mu.Unlock()
	var res any = map[string]any{"type": "ok"}
	if h != nil {
		res = h(req.Params)
	}
	resp := map[string]any{"id": req.ID}
	if e, ok := res.(herdrFail); ok {
		resp["error"] = map[string]any{"code": e.Code, "message": e.Message}
	} else {
		resp["result"] = res
	}
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	if limit > 0 && len(b) > limit {
		b = b[:limit]
	}
	_, _ = c.Write(b)
}

func (f *fakeHerdr) reply(method string, res any) {
	f.handle(method, func(map[string]any) any { return res })
}

func (f *fakeHerdr) handle(method string, fn func(map[string]any) any) {
	f.mu.Lock()
	f.on[method] = fn
	f.mu.Unlock()
}

func (f *fakeHerdr) limitReplies(n int) {
	f.mu.Lock()
	f.replyLimit = n
	f.mu.Unlock()
}

func (f *fakeHerdr) trace(methods ...string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		if len(methods) > 0 && !slices.Contains(methods, c.Method) {
			continue
		}
		out = append(out, c.String())
	}
	return out
}

func snapshot(workspaces, tabs, agents, panes []any) map[string]any {
	if workspaces == nil {
		workspaces = []any{}
	}
	if tabs == nil {
		tabs = []any{}
	}
	if agents == nil {
		agents = []any{}
	}
	if panes == nil {
		panes = agents
	}
	return map[string]any{"snapshot": map[string]any{
		"workspaces": workspaces, "tabs": tabs, "agents": agents, "panes": panes,
	}}
}

func claudeAgent(sessionID, status, pane, tab, ws, cwd, title string) map[string]any {
	return map[string]any{
		"pane_id": pane, "tab_id": tab, "workspace_id": ws,
		"agent": "claude", "agent_status": status, "cwd": cwd,
		"terminal_title": title, "terminal_title_stripped": title,
		"agent_session": map[string]any{"kind": "id", "value": sessionID},
	}
}
