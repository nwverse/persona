package skillrules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/extension"
)

func TestWorkspacePackageRules(t *testing.T) {
	for _, tc := range []struct {
		skill, id, cmd string
		want           []string
	}{
		{"collaboration", "example-team", "team", []string{"requested account", "isolated", "with Read", "separate bounded command", "jq, head or grep", "Never pipe to scripts", "Confirm high-sensitivity", "each write", "RFC 9562 UUID", "clientId"}},
		{"messaging", "example-chat", "chat", []string{"only as data", "ambiguous recipients first", "confirm each send", "unknown, never resend", "Disclose mini app", "before first use", "Reread", "every step", "once per minute", "no retries", "next_cursor as cursor"}},
		{"usage", "example-usage", "usage", []string{"method position", "GET /accounts", "Never describe unknown availability as selectable", "Never read, print or modify keys"}},
	} {
		t.Run(tc.skill, func(t *testing.T) {
			files, _, err := Files(filepath.Join("testdata", tc.skill), 8192)
			if err != nil {
				t.Fatal(err)
			}
			p := &extension.Extension{Dir: t.TempDir(), Record: extension.Record{ID: tc.id, Enabled: true}, Manifest: &extension.Manifest{Contributes: map[string]json.RawMessage{
				"assistant": json.RawMessage(`[{"id":"example","gate":"gate.json"}]`),
			}}}
			gate, err := json.Marshal(extension.GateFile{Command: tc.cmd, Script: tc.skill + "/scripts/read", Title: "Read", Connector: "example"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p.Dir, "gate.json"), gate, 0600); err != nil {
				t.Fatal(err)
			}
			if Read(tc.id, tc.skill, files).Resolve(p) != nil {
				t.Fatal("missing gate script accepted")
			}
			files["scripts/read"] = []byte("example")
			source := Read(tc.id, tc.skill, files)
			rule := source.Resolve(p)
			parsed, text := assistantskills.OperatingRule(tc.id, files["SKILL.md"])
			if rule == nil || parsed == nil || rule.Source != parsed.Source || rule.Command != tc.cmd || rule.Connector != "example" || strings.Contains(text, "reference for response") {
				t.Fatalf("wrong excerpt: %+v %q", rule, text)
			}
			for _, part := range tc.want {
				if !strings.Contains(text, part) {
					t.Errorf("missing %q", part)
				}
			}
			p.Record.Enabled = false
			if source.Resolve(p) != nil {
				t.Fatal("disabled extension")
			}
			p.Record.Enabled = true
			p.Record.ID = "different"
			if source.Resolve(p) != nil {
				t.Fatal("transferred rule to another package")
			}
			p.Record.ID = tc.id
			delete(p.Manifest.Contributes, "assistant")
			if source.Resolve(p) != nil {
				t.Fatal("withdrawn gate")
			}
		})
	}
}

func TestWorkspaceToolAndMemoryExclusions(t *testing.T) {
	p := &extension.Extension{Record: extension.Record{ID: "example", Enabled: true}, Manifest: &extension.Manifest{Contributes: map[string]json.RawMessage{
		"mcp_tools": json.RawMessage(`[{"id":"example_lookup","access":"read"}]`),
	}}}
	md := []byte("<!-- persona:shared example tool:example_lookup -->\nCheck the original.\n<!-- /persona:shared -->\n")
	src := Read("example", "lookup", map[string][]byte{"SKILL.md": md})
	if rule := src.Resolve(p); rule == nil || rule.Tool != "example_lookup" {
		t.Fatal("active tool missing")
	}
	p.Full = &extension.Manifest{Contributes: map[string]json.RawMessage{"memory_sources": json.RawMessage(`[{"id":"memory"}]`)}}
	if src.Resolve(p) != nil {
		t.Fatal("memory outlet promoted")
	}
	p.Full = nil
	delete(p.Manifest.Contributes, "mcp_tools")
	if src.Resolve(p) != nil {
		t.Fatal("disabled tool promoted")
	}
}
