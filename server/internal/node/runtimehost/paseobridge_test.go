package runtimehost

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
)

// The bridge is told the node's mcp.json, the one beside the runtime socket, to give its new Agents the Persona tools,
// and which of them its Agents call without a card: the same as a Claude Agent's start allows (#4966). On Windows it
// dials the runtime pipe, but mcp.json still sits beside the socket, not in \\.\pipe.
func TestPaseoBridgeArgsNameTheNodesMCPConfig(t *testing.T) {
	sock := filepath.FromSlash("/data/persona/runtime.sock")
	for _, pipe := range []string{"", `\\.\pipe\persona-runtime-0123456789abcdef`} {
		rh := &Host{dataDir: filepath.FromSlash("/data/persona"), path: sock, pipe: pipe}
		got := light.PaseoBridgeArgs("/pkg", rh.DialPath(), rh.mcpConfig(), "/home/u/.paseo")
		want := []string{filepath.FromSlash("/pkg/paseo/bridge.mjs"), "--socket", rh.DialPath(), "--paseo-home", "/home/u/.paseo",
			"--mcp-config", filepath.FromSlash("/data/persona/mcp.json"), "--allow-tools", strings.Join(compat.MCPAllowedToolNames(assistantwire.AgentOwnTools), ",")}
		if !slices.Equal(got, want) {
			t.Fatalf("pipe %q: got %q, want %q", pipe, got, want)
		}
	}
}
