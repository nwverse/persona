package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func closeoutTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	coUserAsk    = `{"type":"user","message":{"role":"user","content":"fix the retry"}}`
	coToolResult = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	coEditCall   = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"editing"},{"type":"tool_use","id":"t1","name":"Edit","input":{}}]}}`
	coAnswer     = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`
)

func TestStopRecognizesOnlyTheCompleteTerminalReport(t *testing.T) {
	n, asked := closeoutHookNode(t, func(method string, raw json.RawMessage) (any, error) {
		var request assistantwire.CloseoutCheckRequest
		if method != assistantwire.MethodCloseoutCheck || json.Unmarshal(raw, &request) != nil || request.SessionID != "s" {
			t.Errorf("unexpected request %s %s", method, raw)
		}
		return assistantwire.CloseoutCheckResponse{Reason: "Please report the work already done."}, nil
	})
	p := closeoutTranscript(t, coUserAsk, coEditCall, coToolResult, coAnswer)
	report := "### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n\n---"
	for _, tc := range []struct {
		text string
		hold bool
	}{{report, false}, {strings.Replace(report, "Status: done", "Status: blocked", 1), false},
		{"<closeout status=\"done\">verified: four entries</closeout>", false},
		{strings.TrimSuffix(report, "---"), true}, {"    " + report, true}, {"> " + strings.ReplaceAll(report, "\n", "\n> "), true}} {
		in := hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p, LastAssistantMessage: tc.text}
		before := asked.Load()
		got := holdStop(t.Context(), n.peer, n, nodeclient.Request{}, in)
		if got != nil && (got.Decision != "block" || got.Reason != "Please report the work already done.") {
			t.Fatalf("wrong stop response: %+v", got)
		}
		if (got != nil) != tc.hold || (asked.Load() > before) != tc.hold {
			t.Errorf("held = %v for %q", got, tc.text)
		}
	}
}

func TestCloseoutStopLetsGo(t *testing.T) {
	p := closeoutTranscript(t, coUserAsk, coEditCall, coToolResult, coAnswer)
	n := &closeoutFixture{}
	for name, tc := range map[string]struct {
		req nodeclient.Request
		in  hookwire.Input
	}{
		"no hub":       {nodeclient.Request{}, hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p, LastAssistantMessage: "done"}},
		"report only":  {nodeclient.Request{ReportOnly: true}, hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p, LastAssistantMessage: "done"}},
		"second stop":  {nodeclient.Request{}, hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p, LastAssistantMessage: "done", StopHookActive: true}},
		"a subagent":   {nodeclient.Request{}, hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p, LastAssistantMessage: "done", AgentID: "a1"}},
		"not a stop":   {nodeclient.Request{}, hookwire.Input{HookEventName: "Notification", SessionID: "s", TranscriptPath: p, LastAssistantMessage: "done"}},
		"empty answer": {nodeclient.Request{}, hookwire.Input{HookEventName: "Stop", SessionID: "s", TranscriptPath: p}},
	} {
		if out := holdStop(t.Context(), n.peer, n, tc.req, tc.in); out != nil {
			t.Errorf("%s: the stop was held: %v", name, out)
		}
	}
}
