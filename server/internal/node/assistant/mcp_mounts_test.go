package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestMCPMountBookIsolatesMutableCommands(t *testing.T) {
	var book MCPMountBook
	cwd := t.TempDir()
	mounts := assistantwire.AssistantMCPMounts{Servers: []assistantwire.MCPServerMount{{Name: "example", Args: []string{"one"}, Env: map[string]string{"MODE": "local"}}}}
	book.Set(cwd, mounts)
	mounts.Servers[0].Args[0] = "two"
	mounts.Servers[0].Env["MODE"] = "changed"
	previous := book.Get(cwd)
	previous.Servers[0].Name = "other"
	previous.Servers[0].Env["MODE"] = "remote"
	got := book.Get(cwd).Servers[0]
	if got.Name != "example" || got.Args[0] != "one" || got.Env["MODE"] != "local" {
		t.Fatal("mutable mount escaped")
	}
}

func TestMCPMountBookResolvesSymlinksAndClearsOnEmptyPrepare(t *testing.T) {
	configured, real := linkedStateDir(t)
	var book MCPMountBook
	mounts := assistantwire.AssistantMCPMounts{
		Revision: "rev-1",
		Servers:  []assistantwire.MCPServerMount{{Name: "custom-stdio", Command: "example-mcp"}},
	}
	book.Set(configured, mounts)
	if got := book.Get(real); got.Revision != "rev-1" || len(got.Servers) != 1 {
		t.Fatalf("Get(real) = %+v, want rev-1", got)
	}
	if rev := book.Revision(configured); rev != "rev-1" {
		t.Fatalf("Revision(configured) = %q, want rev-1", rev)
	}
	book.Set(real, assistantwire.AssistantMCPMounts{})
	if rev := book.Revision(configured); rev != "" {
		t.Fatalf("Revision after clear = %q, want empty", rev)
	}
}

func TestBuildClaudeMCPFlagsCustomPrivateAndExtensionWiring(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache space café")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LocalAppData", cache)
	bin := fakeexe.Write(t, filepath.Join(t.TempDir(), "example-agent"), "#!/bin/sh\necho 'Usage: example-agent mcp-server --control'\n")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	ext := []proto.AssistantMCPServer{{
		Plugin: "example", ID: "example", Command: "example-agent", Env: "PERSONA_EXAMPLE_AGENT",
		Args: []string{"mcp-server", "--control"}, Requires: []string{"mcp-server", "--control"},
		Allow: []string{"hub_agents", "agent_sessions"}, Deny: []string{"approval_decide", "herdr_prompt"},
	}}
	mounts := assistantwire.AssistantMCPMounts{
		Revision: "fixture",
		Servers: []assistantwire.MCPServerMount{
			{Name: "custom-stdio", Command: "example-mcp", Env: map[string]string{"API_TOKEN": "fixture-value"}},
			{Name: "custom-http", URL: "https://example.com/mcp?key=fixture-value"},
			{Name: "custom-plain", Command: "example-mcp"},
			{Name: "example", Command: "must-not-use-extension-name"},
		},
		ExtensionPins: []assistantwire.ExtensionMCPPin{{ExtensionID: "example", Name: "example", Mode: assistantwire.CapabilityFolded}},
	}
	flags, private := BuildClaudeMCPFlags("/bin/personad", t.TempDir(), "fixture", t.TempDir(), "", false, mounts, "Bash,Read", "mcp__persona", ext, nil, nil, nil)
	if !private {
		t.Fatal("credential-bearing MCP flags must use a private config")
	}
	flags, cleanup, err := PrivateAssistantMCPFlags(flags)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if strings.Contains(strings.Join(flags, " "), "fixture-value") {
		t.Fatal("a credential reached the command line")
	}
	idx := slices.Index(flags, "--mcp-config")
	if idx < 0 || idx+1 >= len(flags) {
		t.Fatalf("missing --mcp-config: %v", flags)
	}
	file := flags[idx+1]
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]struct {
			Env map[string]string
			URL string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil || len(cfg.Servers) != 4 || cfg.Servers["custom-stdio"].Env["API_TOKEN"] != "fixture-value" ||
		cfg.Servers["custom-http"].URL != mounts.Servers[1].URL || strings.Contains(string(content), `"env":null`) {
		t.Fatalf("unexpected prepared MCP config: %s (%v)", string(content), err)
	}
	cleanup()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the launch config was not cleaned up")
	}
	for _, restrictions := range []struct {
		toolSet string
		inbox   bool
	}{{toolSet: "supervise"}, {inbox: true}} {
		rflags, rpriv := BuildClaudeMCPFlags("/bin/personad", t.TempDir(), "fixture", t.TempDir(), restrictions.toolSet, restrictions.inbox, mounts, "Bash,Read", "mcp__persona", ext, nil, nil, nil)
		if rpriv || strings.Contains(strings.Join(rflags, " "), "custom-stdio") {
			t.Fatal("a restricted conversation received custom mounts")
		}
	}

	// Extension wiring without fold pin: extension allow/deny rules are emitted, and turned-off env drops it.
	extFlags, _ := BuildClaudeMCPFlags("/bin/personad", t.TempDir(), "sess-123", "", "", false, assistantwire.AssistantMCPMounts{}, "Bash,Read", "mcp__persona", ext, nil, nil, nil)
	var extCfg struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	extIdx := slices.Index(extFlags, "--mcp-config")
	if err := json.Unmarshal([]byte(extFlags[extIdx+1]), &extCfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := extCfg.MCPServers["persona"]; !ok || extCfg.MCPServers["example"]["command"] != bin {
		t.Fatalf("mcpServers = %+v", extCfg.MCPServers)
	}
	if _, ok := extCfg.MCPServers[compat.MCPServer]; ok {
		t.Fatalf("unexpected compat alias: %+v", extCfg.MCPServers)
	}
	allowedIdx := slices.Index(extFlags, "--allowedTools")
	if allowedIdx < 0 || !slices.Contains(strings.Split(extFlags[allowedIdx+1], ","), "mcp__example__hub_agents") {
		t.Fatalf("--allowedTools = %v", extFlags)
	}
	disallowedIdx := slices.Index(extFlags, "--disallowedTools")
	if disallowedIdx < 0 || !slices.Contains(strings.Split(extFlags[disallowedIdx+1], ","), "mcp__example__approval_decide") {
		t.Fatalf("--disallowedTools = %v", extFlags)
	}

	t.Setenv("PERSONA_EXAMPLE_AGENT", "")
	offFlags, _ := BuildClaudeMCPFlags("/bin/personad", t.TempDir(), "sess-123", "", "", false, assistantwire.AssistantMCPMounts{}, "Bash,Read", "mcp__persona", ext, nil, nil, nil)
	if slices.Contains(offFlags, "--disallowedTools") {
		t.Fatalf("unexpected --disallowedTools when turned off: %v", offFlags)
	}
}
