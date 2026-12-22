package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeAppServer struct {
	calls    []string
	statuses []string // JSON answers to mcpServerStatus/list, the last one repeating
	listErr  error
	onList   func()
}

func (f *fakeAppServer) call(_ context.Context, method string, _, out any) error {
	f.calls = append(f.calls, method)
	if method != "mcpServerStatus/list" {
		return nil
	}
	if f.onList != nil {
		f.onList()
	}
	if f.listErr != nil {
		return f.listErr
	}
	answer := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return json.Unmarshal([]byte(answer), out)
}

func serverStatus(runtime, toolsError string, tools ...string) string {
	listed := map[string]any{}
	for _, name := range tools {
		listed[name] = map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"data": []any{map[string]any{
		"name": "persona", "runtimeStatus": runtime, "toolsError": toolsError, "tools": listed}}})
	return string(b)
}

func armed(space bool, events *[]string) *CodexStartup {
	s := &CodexStartup{wait: 5 * time.Second}
	s.Arm(space, func(format string, args ...any) { *events = append(*events, fmt.Sprintf(format, args...)) })
	return s
}

func turns(f *fakeAppServer) int {
	return len(slices.DeleteFunc(slices.Clone(f.calls), func(m string) bool { return m != "turn/start" }))
}

func TestCodexStartupSendsTheTurnOnceToolsAreListed(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("starting", ""), serverStatus("connected", "", "kb_search", "kb_get", "decisions_query")}}
	s := armed(true, &events)
	for range 2 {
		if err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"mcpServerStatus/list", "mcpServerStatus/list", "turn/start", "turn/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupReloadsAFailedServerOnce(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("failed", "synthetic"), serverStatus("connected", "", "kb_search")}}
	if err := armed(false, &events).StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"mcpServerStatus/list", "config/mcpServer/reload", "mcpServerStatus/list", "turn/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupNeverSendsATurnWithoutTools(t *testing.T) {
	for name, tc := range map[string]struct {
		status, reason string
		space          bool
	}{
		"failed":        {serverStatus("failed", "synthetic"), "startup_failed", false},
		"never ready":   {serverStatus("starting", ""), "startup_timeout", false},
		"not listed":    {`{"data":[]}`, "startup_timeout", false},
		"missing tools": {serverStatus("connected", "", "kb_search"), "reason=missing_tools missing=kb_get,decisions_query", true},
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			f := &fakeAppServer{statuses: []string{tc.status}}
			s := armed(tc.space, &events)
			if tc.reason == "startup_timeout" {
				s.wait = 100 * time.Millisecond
			}
			if err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err == nil {
				t.Fatal("turn started without Persona tools")
			}
			if turns(f) != 0 {
				t.Fatalf("calls = %v", f.calls)
			}
			log := strings.Join(events, "\n")
			if !strings.Contains(log, "event=persona_mcp_unavailable runtime=codex") || !strings.Contains(log, tc.reason) {
				t.Fatalf("events = %q", log)
			}
		})
	}
}

func TestCodexStartupFollowsNotifications(t *testing.T) {
	var events []string
	f := &fakeAppServer{listErr: errors.New("method not found")}
	s := armed(false, &events)
	notify := func(status string) {
		s.Observe("mcpServer/startupStatus/updated", json.RawMessage(`{"name":"persona","status":"`+status+`","error":"synthetic"}`))
	}
	f.onList = func() { notify("ready") }
	if err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.onList, s.wait = nil, 100*time.Millisecond
	notify("failed")
	if err := s.Await(context.Background(), "thread", f.call); err == nil {
		t.Fatal("a later failure must block the next turn")
	}
	if !strings.Contains(strings.Join(events, "\n"), "event=persona_mcp_status runtime=codex status=failed") {
		t.Fatalf("events = %q", events)
	}
}

func TestUnarmedCodexStartupNeverWaits(t *testing.T) {
	f := &fakeAppServer{}
	if err := new(CodexStartup).StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil || !slices.Equal(f.calls, []string{"turn/start"}) {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
}

func TestObserveStartReportsMissingSpaceTools(t *testing.T) {
	var g MissingGuard
	var events []string
	logf := func(format string, args ...any) { events = append(events, fmt.Sprintf(format, args...)) }
	full := []string{"mcp__persona__kb_search", "mcp__persona__kb_get", "mcp__persona__decisions_query"}
	folded := []string{"mcp__persona__kb_search", "mcp__persona__kb_get", "mcp__persona__persona_tools_search", "mcp__persona__persona_tool_call"}
	for _, tools := range [][]string{full, folded} {
		if notice := g.ObserveStart("conversation", tools, true, true, logf); notice != "" || len(events) != 0 {
			t.Fatalf("healthy start: notice %q, events %v", notice, events)
		}
	}
	var turn TurnNotice
	turn.Set(g.ObserveStart("conversation", full[:1], true, true, logf))
	if text, _ := turn.Wrap("", ""); !strings.Contains(text, "kb_get, decisions_query") {
		t.Fatalf("notice = %q", text)
	}
	if text, kind := turn.Wrap("model failed", "transient"); text != "model failed" || kind != "transient" {
		t.Fatalf("an existing failure was replaced: %q %q", text, kind)
	}
	if !g.RebuildPending("conversation") || !strings.Contains(strings.Join(events, "\n"), "runtime=claude space=true reason=missing_tools") {
		t.Fatalf("events = %v", events)
	}
}
