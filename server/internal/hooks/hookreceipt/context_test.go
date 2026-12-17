package hookreceipt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScopedReport(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var q Queue
	in := hookwire.Input{SessionID: "parent", AgentID: "child", HookEventName: "PostToolUse", ToolName: "Write", ToolInput: hookwire.Payload(`{"file_path":"research.md","content":"## Findings\n42%"}`)}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("early delivery")
	}
	in.ToolName = "Edit"
	in.ToolInput = hookwire.Payload(`{"file_path":"research.md","old_string":"42%","new_string":"51%"}`)
	in.ToolResponse = hookwire.Payload(`{"originalFile":"## Findings\n42%"}`)
	q.Observe(in, nil, nil)
	in.HookEventName = "SubagentStop"
	in.SessionID = "other"
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("cross-session delivery")
	}
	in.SessionID = "parent"
	got := q.Observe(in, nil, nil).(result).Output
	var v struct{ Reports []document }
	if got.Event != in.HookEventName || json.Unmarshal([]byte(got.Text), &v) != nil || len(v.Reports) != 1 {
		t.Fatal(got)
	}
	d := v.Reports[0]
	b, err := os.ReadFile(d.File)
	if err != nil || filepath.Base(d.File) != "MANIFEST.json" || len(b) > 1024 || string(b) != string(d.Index) || !strings.Contains(string(b), "51%") {
		t.Fatal(err, string(b))
	}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("repeated delivery")
	}
}

func TestToolVolumeAndInTurn(t *testing.T) {
	var q Queue
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Read", ToolUseID: "one", ToolInput: hookwire.Payload(`{"file_path":"notes.md"}`), ToolResponse: hookwire.Payload(`"` + strings.Repeat("x", (64<<10)-2) + `"`)}
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 59, ContextWindow: 100}}
	if q.Observe(in, rows, nil) != nil || q.Observe(in, rows, nil) != nil {
		t.Fatal("threshold or duplicate")
	}
	rows[0].ContextTokens = 60
	in.ToolName, in.ToolUseID, in.ToolResponse = "Bash", "two", hookwire.Payload(`{}`)
	out := q.Observe(in, rows, result{contextText{"PostToolUse", "receipt"}})
	msg := out.(result).Output.Text
	for _, want := range []string{"receipt", "notes.md", "turn_output_bytes", "context_percent_at_least"} {
		if !strings.Contains(msg, want) {
			t.Fatal(msg)
		}
	}
	q.mark("chat", true)
	out, done := q.Attach(t.Context(), "chat", "Bash", out, func(string) bool { return true }, func(_ context.Context, _ string, p, r any) error {
		req := p.(assistantwire.InTurnQuery)
		if req.Used != len(msg)+2 {
			t.Fatal(req)
		}
		if req.Receipt == "" {
			*r.(*assistantwire.InTurnReply) = assistantwire.InTurnReply{Block: "update", Receipt: "ok"}
		}
		return nil
	})
	if done == nil || out.(result).Output.Text != msg+"\n\nupdate" {
		t.Fatal(out)
	}
	done()
	in.ToolUseID = "three"
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("repeated warning")
	}
	q.Boundary("Stop", "chat", "", false)
	in.ToolResponse = hookwire.Payload(`"` + strings.Repeat("x", 65535) + `"`)
	if q.Observe(in, rows, nil) == nil {
		t.Fatal("missing new turn signal")
	}
}

func TestHistoricalBashReference(t *testing.T) {
	var q Queue
	in := hookwire.Input{SessionID: "chat", HookEventName: "PostToolUse", ToolName: "Bash", ToolUseID: "first", TranscriptPath: "history.jsonl", ToolResponse: hookwire.Payload(`"` + strings.Repeat("z", 12000) + `"`)}
	if q.Observe(in, nil, nil) != nil {
		t.Fatal("missing water level")
	}
	q.Boundary("Stop", "chat", "", false)
	in.ToolName = "Grep"
	rows := []proto.Session{{SessionID: "chat", ContextTokens: 60, ContextWindow: 100}}
	msg := q.Observe(in, rows, nil).(result).Output.Text
	if !strings.Contains(msg, "history.jsonl") || !strings.Contains(msg, "first") || !strings.Contains(msg, "sha256_prefix") || strings.Contains(msg, "zzzz") {
		t.Fatal(msg)
	}
	if q.Observe(in, nil, nil) != nil || q.Observe(in, rows, nil) != nil {
		t.Fatal("stale inventory reset the signal")
	}
	q.Boundary("SessionStart", "chat", "", false)
	if q.Observe(in, rows, nil) != nil {
		t.Fatal("stale handle after restart")
	}
}
