package instprep

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type workspaceOwner struct{ exttools.Provider }

func (workspaceOwner) ExtensionAssistantTool(name string) bool { return name == "example_lookup" }

func TestWorkspaceVisibilityAndRevocation(t *testing.T) {
	p := &assistantwire.ToolVisibilityPolicies{Roles: map[assistantwire.ToolVisibilityRole]assistantwire.ToolVisibilityRule{}}
	plugins := assistantwire.WorkspacePlugins{Skills: assistantwire.RawPayload(`[
		{"plugin":"example","name":"search","digest":"d1","operating_rule":{"tool":"example_lookup","source":"first"}},
		{"plugin":"example-chat","name":"chat","digest":"d2","operating_rule":{"command":"chat","gate_tool":"chat_read","connector":"messages","source":"second"}}
	]`)}
	w := NewWorkspace("", "en", []string{"messages"}, exttools.SpaceBinding{}, false)
	run := func(known bool, want ...string) string {
		t.Helper()
		w.Discover(t.Context(), func(ctx context.Context, assistant bool) []proto.Tool {
			space, resolved, _, guest, marked := connector.ToolCallSpaceOf(ctx)
			if !assistant || !marked || !resolved || guest || space != w.space {
				t.Fatalf("wrong scope %q", space)
			}
			return []proto.Tool{{Name: "example_lookup"}, {Name: "kb_search"}, {Name: "mail_send"}}
		}, workspaceOwner{}, false, "", p, known, []proto.Session{{SessionID: "lead"}}, "computer", func(id string) string { return id })
		out := w.Assemble("", plugins, "base", "", "", nodeproto.AssistantInstructionVariants{})
		params := map[string]any{}
		out.AddParams(params, nodeproto.WorkGuideFeatures{})
		encoded, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var received struct {
			nodeproto.WorkspaceInstructions
		}
		if err := json.Unmarshal(encoded, &received); err != nil {
			t.Fatal(err)
		}
		got := received.WorkspaceRules
		if received.WorkspaceBaseline == "" || len(want) != 0 && received.WorkspaceLanguage != "en" {
			t.Fatal("workspace metadata lost in prepare")
		}
		if len(got) != len(want) {
			t.Fatalf("approved %v, want %v", got, want)
		}
		for _, key := range want {
			if got[key] == "" {
				t.Fatalf("missing %s", key)
			}
		}
		digest, files, _, baseline := out.Inventory()
		if baseline != received.WorkspaceBaseline || files || out.NeedsSkillCheck() != (len(want) > 0) {
			t.Fatal("wrong refresh decision")
		}
		return digest
	}
	initial := run(true, "search", "chat")
	p.Roles[assistantwire.ToolRoleLeader] = assistantwire.ToolVisibilityRule{Denylist: []string{"example_lookup", "mail_send"}}
	if run(true, "chat") == initial || slices.Contains(w.tools, "mail_send") {
		t.Fatal("leader restriction ignored")
	}
	w.space = "one"
	delete(p.Roles, assistantwire.ToolRoleLeader)
	run(true, "chat")
	p.Sessions = []assistantwire.SessionToolVisibility{{AgentRef: wireids.AgentRef{Machine: "computer", Session: "lead"}, ToolVisibilityRule: assistantwire.ToolVisibilityRule{Denylist: []string{"chat_read"}}}}
	run(true)
	p.Sessions = nil
	w.connectors = nil
	run(true)
	w.connectors = []string{"messages"}
	w.private = true
	run(true)
	w.private = false
	run(false)
	w.space = ""
	if run(true, "search", "chat") != initial {
		t.Fatal("switch back failed")
	}
}

func TestWorkspaceMainAndSpaceVariants(t *testing.T) {
	private := strings.Repeat("Main inbox and resumption policy. ", 24)
	plugins := assistantwire.WorkspacePlugins{Instructions: private, InstructionBlocks: []assistantwire.ExtensionInstructionBlock{{Extension: "sample", Content: private, Body: private}}}
	for _, space := range []string{"", "one", "two", "health"} {
		w := Workspace{space: space, language: "en", tools: []string{"kb_get", "kb_search"}}
		out := w.Assemble("indexed", plugins, "full", "work", "views", nodeproto.AssistantInstructionVariants{Full: "other", WorkGuide: "other work", Views: "other views"})
		variants := []string{out.ClaudeMD(), out.WorkGuideMD(), out.ViewsGuideMD(), out.NonClaude().Full, out.NonClaude().WorkGuide, out.NonClaude().Views}
		idx := out.Index()
		if space != "" && idx != nil {
			t.Fatal("space received main guide files")
		}
		if space == "" {
			if idx == nil {
				t.Fatal("indexed policy missing")
			}
			variants = append(variants, idx.ClaudeMD, idx.NonClaude.WorkGuide)
		}
		params := map[string]any{}
		out.AddParams(params, nodeproto.WorkGuideFeatures{})
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var workspace nodeproto.WorkspaceInstructions
		if err := json.Unmarshal(raw, &workspace); err != nil {
			t.Fatal(err)
		}
		for i, content := range variants {
			if strings.Contains(content, private) != (space == "" && i < 6) || strings.Contains(content, "meeting transcript") {
				t.Fatalf("wrong role or legacy bytes for %q: %s", space, content)
			}
			assistantskills.AppendWorkspaceSections("", workspace, nil, assistantwire.PinnedSkillSelection{}, assistantskills.Selection{}, &content)
			if strings.Count(content, "meeting transcript") != 1 {
				t.Fatalf("wrong coverage for %q: %s", space, content)
			}
		}
	}
}

func TestWorkspaceLegacyPayloadAndCapabilityRefresh(t *testing.T) {
	var plugins assistantwire.WorkspacePlugins
	const skills = `[{"name":"example","plugin":"sample","digest":"d1","future":true}]`
	if err := json.Unmarshal([]byte(`{"skills":`+skills+`}`), &plugins); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(plugins.Skills)
	if err != nil || string(encoded) != skills {
		t.Fatalf("skill payload changed: %s, %v", encoded, err)
	}
	w := NewWorkspace("", "en", nil, exttools.SpaceBinding{}, false)
	prepare := func() string {
		out := w.Assemble("", plugins, "full", "", "", nodeproto.AssistantInstructionVariants{})
		_, _, _, baseline := out.Inventory()
		if out.ClaudeMD() != "full" || out.NeedsSkillCheck() {
			t.Fatal("unmarked legacy skill changed the original instructions")
		}
		return baseline
	}
	before := prepare()
	w.tools = []string{"kb_get"}
	if after := prepare(); before == after || !strings.Contains(after, "meeting transcript") {
		t.Fatal("tool change did not invalidate the instruction cache")
	}
}
