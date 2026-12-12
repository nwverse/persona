package node

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// assistant.prepare with the direct profile marks the directory and writes the main conversation's complete
// supervision policy beside its instructions; a standard prepare takes both back.
func TestDirectPromptPrepareTracksTheProfile(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	prepare := func(params map[string]any) string {
		t.Helper()
		out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(params))
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["cwd"].(string)
	}
	params := map[string]any{"dir": ".persona/assistant", "claude_md": "# Persona\n", "prompt_profile": "direct", "supervision_reference": "the complete policy"}
	cwd := prepare(params)
	ref := filepath.Join(cwd, prompts.SupervisionReferenceFile)
	if got, err := os.ReadFile(ref); err != nil || string(got) != "the complete policy" || !n.directPrompt(cwd) {
		t.Fatalf("direct prepare: reference %q %v, direct %v", got, err, n.directPrompt(cwd))
	}
	n.assistantPrepared = nil // a node restart: only the manager's next prepare says the profile again
	if n.directPrompt(cwd) {
		t.Fatal("a directory not prepared since the node started counted as direct")
	}
	delete(params, "prompt_profile")
	delete(params, "supervision_reference")
	cwd = prepare(params)
	if _, err := os.Stat(ref); !os.IsNotExist(err) || n.directPrompt(cwd) {
		t.Fatalf("standard prepare kept the direct profile: %v %v", err, n.directPrompt(cwd))
	}
}

// The direct main conversation gets every built-in tool; its MCP servers, allow and deny rules (the health
// directory's included) are the standard ones, and an Inbox conversation and a supervision round keep their lists.
func TestDirectPromptMainBuiltinTools(t *testing.T) {
	n, _ := testNode(t)
	cwd := t.TempDir()
	standard := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "", false)
	direct := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "", true)
	if argAfter(direct, "--tools") != directBuiltinTools || argAfter(standard, "--tools") == directBuiltinTools ||
		!slices.Contains(strings.Split(argAfter(standard, "--tools"), ","), "Bash") {
		t.Fatalf("--tools standard %q direct %q", argAfter(standard, "--tools"), argAfter(direct, "--tools"))
	}
	for _, flag := range []string{"--mcp-config", "--allowedTools", "--disallowedTools"} {
		if argAfter(direct, flag) != argAfter(standard, flag) {
			t.Errorf("%s differs: %q / %q", flag, argAfter(standard, flag), argAfter(direct, flag))
		}
	}
	if round := n.claudeAssistantMCPAndToolsWith("main", cwd, false, "round", true); argAfter(round, "--tools") != claudeShellBuiltins(runtime.GOOS, roundBuiltinTools) {
		t.Errorf("a supervision round got %q", argAfter(round, "--tools"))
	}
	n.state.put("inbox", sessionState{Origin: originInbox, OriginKnown: true})
	if inbox := n.claudeAssistantMCPAndToolsWith("inbox", cwd, false, "", true); argAfter(inbox, "--tools") != claudeShellBuiltins(runtime.GOOS, assistantInboxBuiltinTools) {
		t.Errorf("an Inbox conversation got %q", argAfter(inbox, "--tools"))
	}
}

// The direct main conversation's settings keep Claude Code's bundled skills; the hooks, permissions and the
// development plugins it never uses are as under the standard profile.
func TestDirectPromptKeepsBundledSkills(t *testing.T) {
	n := assistantNode(t)
	n.dir = t.TempDir()
	settings := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settings, []byte(`{"hooks":{"PermissionRequest":[]},"permissions":{"deny":["Read(/health/**)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, direct := range []bool{false, true} {
		path, err := n.assistantCompactionSettings("test-id", n.home, settings, assistantCompaction{window: 400_000, capacity: 1_000_000, pin: true, direct: direct})
		if err != nil {
			t.Fatal(err)
		}
		s, err := readLauncherSettings(path, n.home, n.home)
		if err != nil {
			t.Fatal(err)
		}
		env, _ := s["env"].(map[string]any)
		plugins, _ := s["enabledPlugins"].(map[string]any)
		if _, off := env["CLAUDE_CODE_DISABLE_BUNDLED_SKILLS"]; off == direct || s["hooks"] == nil || s["permissions"] == nil ||
			plugins["feature-dev@claude-plugins-official"] != false {
			t.Fatalf("direct=%v settings %v", direct, s)
		}
	}
}

// claudeAssistantMCPAndToolsWith is claudeAssistantMCPAndToolsFor with the direct prompt profile's built-ins when direct.
func (n *Node) claudeAssistantMCPAndToolsWith(id, cwd string, legacyMCP bool, toolSet string, direct bool) []string {
	flags, _ := n.claudeAssistantMCPFlags(id, cwd, legacyMCP, toolSet, n.assistantOrigin(id) == originInbox, n.preparedMCPMounts(cwd), direct)
	return flags
}

// The main conversation and a direction leader take the direct launch; a side chat and the background supervisor do not.
func TestDirectPromptRole(t *testing.T) {
	for _, tc := range []struct {
		main bool
		role assistantwire.SupervisionRole
		want bool
	}{
		{true, assistantwire.SupervisionRoleMain, true},
		{false, assistantwire.SupervisionRoleLeader, true},
		{false, assistantwire.SupervisionRoleSide, false},
		{false, assistantwire.SupervisionRoleBackground, false},
		{false, assistantwire.SupervisionRoleNone, false},
	} {
		if got := directRole(tc.main, tc.role); got != tc.want {
			t.Errorf("directRole(%v, %q) = %v", tc.main, tc.role, got)
		}
	}
}
