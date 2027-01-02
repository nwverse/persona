package reclaim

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

type fakeHerdr struct {
	sock string

	mu     sync.Mutex
	log    []herdrCall
	on     map[string]func(map[string]any) any
	hook   func(herdrCall)
	screen map[string]string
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
	hook := f.hook
	pane, _ := req.Params["pane_id"].(string)
	text := f.screen[pane]
	f.mu.Unlock()
	var res any = map[string]any{"type": "ok"}
	if h != nil {
		res = h(req.Params)
	} else if req.Method == "pane.read" {
		res = map[string]any{"read": map[string]any{"text": text}}
	}
	if hook != nil {
		hook(herdrCall{req.Method, req.Params})
	}
	resp := map[string]any{"id": req.ID}
	if e, ok := res.(herdrFail); ok {
		resp["error"] = map[string]any{"code": e.Code, "message": e.Message}
	} else {
		resp["result"] = res
	}
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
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

func (f *fakeHerdr) setScreen(pane, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.screen == nil {
		f.screen = make(map[string]string)
	}
	f.screen[pane] = text
}
func (f *fakeHerdr) after(h func(herdrCall)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = h
}
func (f *fakeHerdr) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = nil
}

// shellPane is a herdr pane entry with no agent in it, marked as Persona's for session (none when "").
func shellPane(pane, tab, ws, cwd, session string) map[string]any {
	p := map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": ws, "cwd": cwd}
	if session != "" {
		p["tokens"] = map[string]any{TabToken: session}
	}
	return p
}

// closesNothing fails when a trace has herdr close a tab or a pane.
func closesNothing(t *testing.T, f *fakeHerdr) {
	t.Helper()
	if got := f.trace("tab.close", "pane.close"); len(got) != 0 {
		t.Errorf("closed the agent's terminal: %q", got)
	}
}
