package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeAgentMCPTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeAgentMCPTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	writeAgentMCPTestFile(t, path, string(raw))
}

func TestAgentMCPolicyPrecedenceAndValidation(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	project := filepath.Join(work, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := agentMCPolicyFileConfig{
		Default: agentMCPPolicy{Mode: agentMCPInherit},
		Launchers: map[string]agentMCPPolicy{
			"desktop": {Mode: agentMCPAllowlist, Servers: []string{"z-tools", "a-tools"}},
		},
		Workspaces: []agentMCPWorkspaceRule{
			{Prefix: work, Mode: agentMCPAllowlist, Servers: []string{"work-tools"}},
			{Prefix: project, Mode: agentMCPPersonaOnly},
		},
	}
	writeAgentMCPTestJSON(t, filepath.Join(root, agentMCPolicyFile), cfg)
	loaded, err := loadAgentMCPolicyConfig(filepath.Join(root, agentMCPolicyFile), root)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.policyFor("desktop", project); got.Mode != agentMCPPersonaOnly {
		t.Fatalf("longest workspace prefix = %q, want persona_only", got.Mode)
	}
	if got := loaded.policyFor("desktop", filepath.Join(work, "other")); got.Mode != agentMCPAllowlist || len(got.Servers) != 1 || got.Servers[0] != "work-tools" {
		t.Fatalf("parent workspace policy = %+v, want work-tools allowlist", got)
	}
	if got := loaded.policyFor("desktop", ""); got.Mode != agentMCPAllowlist || strings.Join(got.Servers, ",") != "a-tools,z-tools" {
		t.Fatalf("launcher policy = %+v, want sorted a-tools,z-tools", got)
	}
	if got := loaded.policyFor("other", ""); got.Mode != agentMCPInherit {
		t.Fatalf("default = %q, want inherit", got.Mode)
	}

	missing, err := loadAgentMCPolicyConfig(filepath.Join(root, "absent.json"), root)
	if err != nil || missing.Default.Mode != agentMCPPersonaOnly {
		t.Fatalf("missing policy = %+v, %v; want persona_only", missing, err)
	}

	for name, contents := range map[string]string{
		"malformed": `{`,
		"mode":      `{"default":{"mode":"wide_open"}}`,
		"servers":   `{"default":{"mode":"inherit","servers":["a"]}}`,
		"name":      `{"default":{"mode":"allowlist","servers":["../escape"]}}`,
		"relative":  `{"workspaces":[{"prefix":"relative","mode":"inherit"}]}`,
	} {
		t.Run("invalid_"+name, func(t *testing.T) {
			path := filepath.Join(root, name+".json")
			writeAgentMCPTestFile(t, path, contents)
			if _, err := loadAgentMCPolicyConfig(path, root); err == nil {
				t.Fatal("invalid policy accepted")
			}
		})
	}
}

func TestAgentMCPolicyForStartKeepsSessionPolicy(t *testing.T) {
	recorded := agentMCPPolicy{Mode: agentMCPAllowlist, Servers: []string{"recorded"}}
	n := &Node{state: &stateFile{Sessions: map[string]sessionState{
		"old": {StartedAt: time.Now()},
		"new": {StartedAt: time.Now(), MCPPolicy: &recorded},
	}}}
	if got := n.agentMCPolicyForStart("old", "old", "claude", ""); got != nil {
		t.Fatalf("old session policy = %+v, want nil (inherit)", got)
	}
	got := n.agentMCPolicyForStart("new", "new", "claude", "")
	if got == nil || got.Mode != agentMCPAllowlist || len(got.Servers) != 1 || got.Servers[0] != "recorded" {
		t.Fatalf("new session policy = %+v, want recorded allowlist", got)
	}
	got.Servers[0] = "mutated"
	if recorded.Servers[0] != "recorded" {
		t.Fatal("start policy aliases the stored session policy")
	}
	if got := n.agentMCPolicyForStart("unknown", "unknown", "claude", ""); got == nil || got.Mode != agentMCPPersonaOnly {
		t.Fatalf("unknown resume policy = %+v, want configured persona_only", got)
	}
	if got := n.agentMCPolicyForStart("fresh", "", "claude", ""); got == nil || got.Mode != agentMCPPersonaOnly {
		t.Fatalf("fresh start policy = %+v, want persona_only", got)
	}

	// Later metadata writes and the state.load merge keep the launch policy even when their own record omits it.
	n.state.put("new", sessionState{StartedAt: time.Now(), Launcher: "claude", Cwd: "/project"})
	if got, _ := n.state.get("new"); got.MCPPolicy == nil || got.MCPPolicy.Mode != agentMCPAllowlist {
		t.Fatalf("state.put dropped the MCP policy: %+v", got.MCPPolicy)
	}
	merged := &stateFile{Sessions: map[string]sessionState{"new": {StartedAt: time.Now(), Launcher: "claude"}}}
	merged.merge(map[string]sessionState{"new": {StartedAt: time.Now(), Launcher: "claude", MCPPolicy: &recorded}})
	if got, _ := merged.get("new"); got.MCPPolicy == nil || got.MCPPolicy.Servers[0] != "recorded" {
		t.Fatalf("state.merge did not keep the loaded MCP policy: %+v", got.MCPPolicy)
	}
}

func TestClaudeAgentMCPAllowConfigFiltersAndProtectsSecrets(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	dir := filepath.Join(root, "node")
	cwd := filepath.Join(root, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAgentMCPTestJSON(t, filepath.Join(home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{
			"user":   map[string]any{"command": "user-tool", "env": map[string]string{"PRIVATE_TOKEN": "not-on-argv"}},
			"unused": map[string]any{"command": "unused-tool"},
		},
		"projects": map[string]any{
			cwd: map[string]any{
				"mcpServers":             map[string]any{"local": map[string]any{"command": "local-tool", "args": []string{"--work"}}},
				"disabledMcpjsonServers": []string{"denied"},
			},
		},
	})
	writeAgentMCPTestJSON(t, filepath.Join(cwd, ".mcp.json"), map[string]any{
		"mcpServers": map[string]any{
			"project": map[string]any{"type": "http", "url": "https://example.invalid/mcp"},
			"denied":  map[string]any{"command": "denied-tool"},
		},
	})
	n := &Node{home: home, dir: dir}
	policy := agentMCPPolicy{Mode: agentMCPAllowlist, Servers: []string{"user", "local", "project", "denied", "missing"}}
	path, err := n.writeClaudeAgentMCPAllowConfig(cwd, "", policy)
	if err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatal("no allow config written")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("allow config mode = %o, want 600", info.Mode().Perm())
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if len(written.Servers) != 3 || written.Servers["user"] == nil || written.Servers["local"] == nil || written.Servers["project"] == nil {
		t.Fatalf("allowed servers = %v, want user/local/project only", written.Servers)
	}
	if written.Servers["denied"] != nil || written.Servers["unused"] != nil || written.Servers["missing"] != nil {
		t.Fatal("denied, unselected, or missing server was copied")
	}
	if !strings.Contains(string(raw), "PRIVATE_TOKEN") {
		t.Fatal("the selected server's environment was not preserved in the private config")
	}

	suffix := n.agentMCPCommandSuffix(claudeLaunch{Cwd: cwd, MCPPolicy: &policy}, func(s string) string { return s })
	if !strings.Contains(suffix, "--strict-mcp-config") || !strings.Contains(suffix, "--mcp-config "+path) {
		t.Fatalf("command suffix = %q, want strict isolation and the allow config %s", suffix, path)
	}
	if strings.Contains(suffix, "not-on-argv") {
		t.Fatal("a third-party environment value leaked into the command suffix")
	}
	if got := n.agentMCPCommandSuffix(claudeLaunch{}, func(s string) string { return s }); got != "" {
		t.Fatalf("nil policy suffix = %q, want legacy no-op", got)
	}
	if got := n.agentMCPCommandSuffix(claudeLaunch{MCPPolicy: &agentMCPPolicy{Mode: agentMCPInherit}}, func(s string) string { return s }); got != "" {
		t.Fatalf("inherit suffix = %q, want no isolation flag", got)
	}
	if got := n.agentMCPCommandSuffix(claudeLaunch{MCPPolicy: &agentMCPPolicy{Mode: agentMCPPersonaOnly}}, func(s string) string { return s }); got != " --strict-mcp-config" {
		t.Fatalf("persona-only suffix = %q", got)
	}
}

func TestClaudeAgentMCPAllowConfigUsesPinnedProfile(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	profile := filepath.Join(root, "profile")
	cwd := filepath.Join(root, "project")
	for _, dir := range []string{home, profile, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeAgentMCPTestJSON(t, filepath.Join(home, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"home": map[string]any{"command": "home-tool"}},
	})
	writeAgentMCPTestJSON(t, filepath.Join(profile, ".claude.json"), map[string]any{
		"mcpServers": map[string]any{"profile": map[string]any{"command": "profile-tool"}},
	})
	n := &Node{home: home, dir: filepath.Join(root, "node")}
	policy := agentMCPPolicy{Mode: agentMCPAllowlist, Servers: []string{"home", "profile"}}
	path, err := n.writeClaudeAgentMCPAllowConfig(cwd, profile, policy)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if written.Servers["profile"] == nil || written.Servers["home"] != nil {
		t.Fatalf("pinned profile servers = %v, want profile only", written.Servers)
	}
}

func TestSessionStateMCPPolicyJSONCompatibility(t *testing.T) {
	var old sessionState
	if err := json.Unmarshal([]byte(`{"launcher":"claude","cwd":"/tmp"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.MCPPolicy != nil {
		t.Fatal("old session unexpectedly gained a policy")
	}
	raw, err := json.Marshal(sessionState{Launcher: "claude", Cwd: "/tmp", MCPPolicy: &agentMCPPolicy{Mode: agentMCPAllowlist, Servers: []string{"tools"}}})
	if err != nil {
		t.Fatal(err)
	}
	var restored sessionState
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.MCPPolicy == nil || restored.MCPPolicy.Mode != agentMCPAllowlist || len(restored.MCPPolicy.Servers) != 1 {
		t.Fatalf("round-tripped policy = %+v", restored.MCPPolicy)
	}
}
