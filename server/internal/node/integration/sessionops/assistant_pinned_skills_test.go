package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Pinned-skill instruction redaction, moved from the node root: preparation and the CLI capability report both
// go through public RPC (assistant.prepare and assistant.cli_capabilities); only files are asserted directly.
func TestAssistantPreparePinnedSkillInstructions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	path := filepath.Join(root, "review", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: review\ndescription: Check the change's behavior.\n---\nPRIVATE BODY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const claude = "# Owner instructions\n\nText.\n"
	const agents = "# Other runtimes\n\nText.\n"
	params := map[string]any{"dir": ".persona/assistant", "claude_md": claude,
		"non_claude_instructions": nodeproto.AssistantInstructionVariants{Full: agents}}

	n := startNode(t, nil)
	n.configure()
	prepare := func() string { return prepareGuides(t, n, params) }

	read := func(dir, name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	readPrep := func(dir string, nonClaude bool) string {
		t.Helper()
		got, ok := nodeassistant.ReadPreparedInstructions(dir, nonClaude)
		if !ok {
			t.Fatalf("missing prepared instructions (nonClaude=%v)", nonClaude)
		}
		return got
	}

	cwd := prepare()
	if read(cwd, "CLAUDE.md") != nodeassistant.SharedAssistantStub || read(cwd, "AGENTS.md") != nodeassistant.SharedAssistantStub {
		t.Fatal("shared CLAUDE.md/AGENTS.md did not keep constant stub")
	}
	if readPrep(cwd, false) != claude || readPrep(cwd, true) != agents {
		t.Fatal("the default prepare changed instruction bytes")
	}

	pins := assistantwire.PinnedSkillSelection{Names: []string{"review", "persona-settings"}, Language: "en"} // settings_v2 omitted: provisioned
	params["pinned_skills"] = pins
	prepare()
	actual := strings.TrimPrefix(readPrep(cwd, false), claude)
	req := assistantwire.CLICapabilitiesRequest{Launcher: "codex", PinnedSkills: pins}
	rep := n.call(assistantwire.DeviceCLICapabilities, req)
	if rep.result == "" {
		t.Fatalf("assistant.cli_capabilities failed: %+v", rep)
	}
	var caps assistantwire.CLICapabilities
	if err := json.Unmarshal([]byte(rep.result), &caps); err != nil {
		t.Fatalf("decode cli capabilities %s: %v", rep.result, err)
	}
	report := caps.SkillSummaries
	if report == nil || len(actual) != report.Bytes || !strings.Contains(actual, "Check the change's behavior.") || !strings.Contains(actual, "reset any Persona setting.") ||
		strings.Contains(actual, "PRIVATE BODY") || readPrep(cwd, true) != agents+actual {
		t.Fatal("prepared instructions disagree with the redacted byte report")
	}
	delete(params, "pinned_skills")
	prepare()
	if readPrep(cwd, false) != claude || readPrep(cwd, true) != agents {
		t.Fatal("unpinning did not restore the original instruction bytes")
	}
}
