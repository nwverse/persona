package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func parseStartArgs(t *testing.T, record string) ([]string, string) {
	t.Helper()
	// fakeClaudeStart writes: "<configDir> <pwd> [arg1] [arg2] ...<cat of any file args>"
	start := strings.Index(record, " [")
	if start < 0 {
		t.Fatalf("unexpected start record: %q", record)
	}
	var args []string
	rest := record[start+1:]
	for strings.HasPrefix(rest, "[") {
		end := strings.Index(rest, "]")
		if end < 0 {
			break
		}
		args = append(args, rest[1:end])
		rest = rest[end+1:]
		if strings.HasPrefix(rest, " ") {
			rest = rest[1:]
		} else {
			break
		}
	}
	return args, rest
}

func mcpFlagValue(t *testing.T, flags []string, key string) string {
	t.Helper()
	i := slices.Index(flags, key)
	if i < 0 || i+1 >= len(flags) {
		t.Fatalf("missing flag %s in %v", key, flags)
	}
	return flags[i+1]
}

func isolatedMCPCache(t *testing.T) {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "cache space café")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LocalAppData", cache)
}

func TestPreparedCustomMCPUsesPrivateLaunchConfigAndClearsOnEmptyPrepare(t *testing.T) {
	isolatedMCPCache(t)
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	bin := fakeexe.Write(t, filepath.Join(t.TempDir(), "example-agent"), "#!/bin/sh\necho 'Usage: example-agent mcp-server --control'\n")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)

	n := startNode(t, nil)
	n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		if method == "assistant.lark" {
			return proto.AssistantLark{MCPServers: []proto.AssistantMCPServer{{
				Plugin: "example", ID: "example", Command: "example-agent", Env: "PERSONA_EXAMPLE_AGENT",
				Args: []string{"mcp-server", "--control"}, Requires: []string{"mcp-server", "--control"},
				Allow: []string{"hub_agents", "agent_sessions"}, Deny: []string{"approval_decide", "herdr_prompt"},
			}}}, true, nil
		}
		return nil, false, nil
	})
	n.configure()
	installStartClaude(t, startClaudeScript)

	const relDir = ".persona/assistant"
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
	prep := n.call("assistant.prepare", map[string]any{"dir": relDir, "mcp_mounts": mounts})
	if prep.result == "" {
		t.Fatalf("assistant.prepare failed: %+v", prep)
	}
	var prepOut struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(prep.result), &prepOut); err != nil || prepOut.Cwd == "" {
		t.Fatalf("assistant.prepare decode: %s (%v)", prep.result, err)
	}
	send := n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": prepOut.Cwd, "text": "hello"})
	if send.result == "" {
		t.Fatalf("assistant.send failed: %+v", send)
	}
	var sent struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(send.result), &sent); err != nil || sent.SessionID == "" {
		t.Fatalf("assistant.send decode: %s (%v)", send.result, err)
	}
	n.until("claude started with private MCP config", func() bool { return len(startRawStarts(t)) >= 1 })
	args, fileBody := parseStartArgs(t, startRawStarts(t)[0])
	if strings.Contains(strings.Join(args, " "), "fixture-value") {
		t.Fatal("credential reached the command line")
	}
	cfgPath := mcpFlagValue(t, args, "--mcp-config")
	if !filepath.IsAbs(cfgPath) {
		t.Fatalf("--mcp-config = %q, want private file path", cfgPath)
	}
	if !strings.Contains(fileBody, `"API_TOKEN":"fixture-value"`) || !strings.Contains(fileBody, mounts.Servers[1].URL) {
		t.Fatalf("private launch config missing custom mounts: %s", fileBody)
	}
	// Closing the process cleans up the private launch config file.
	n.ask("session.close", sent.SessionID, nil)
	n.until("assistant closed", func() bool { return !n.node.Assistants().Status(sent.SessionID).Alive })
	n.until("private MCP config cleaned up", func() bool {
		_, err := os.Stat(cfgPath)
		return os.IsNotExist(err)
	})

	// Later prepare without mounts clears the remembered mounts so the next start omits custom servers.
	if res := n.call("assistant.prepare", map[string]any{"dir": relDir}); res.result == "" {
		t.Fatalf("second assistant.prepare failed: %+v", res)
	}
	send2 := n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": prepOut.Cwd, "text": "second"})
	if send2.result == "" {
		t.Fatalf("second assistant.send failed: %+v", send2)
	}
	n.until("second claude started", func() bool { return len(startRawStarts(t)) >= 2 })
	if strings.Contains(startRawStarts(t)[1], "custom-stdio") {
		t.Fatal("a later prepare without mounts retained old custom servers")
	}
}

func TestAssistantMCPFileLifecycleOnWindowsConfigPath(t *testing.T) {
	t.Run("start-failure", func(t *testing.T) {
		isolatedMCPCache(t)
		orig := nodeassistant.CLIMCPFlags
		t.Cleanup(func() { nodeassistant.CLIMCPFlags = orig })
		var path string
		cwd := filepath.Join(t.TempDir(), "vanish")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		nodeassistant.CLIMCPFlags = func(flags []string) ([]string, func(), error) {
			args, cleanup, err := nodeassistant.CLIMCPFlagsForOS("windows", flags)
			if err == nil {
				path = mcpFlagValue(t, args, "--mcp-config")
				_ = os.RemoveAll(cwd)
			}
			return args, cleanup, err
		}
		n := startNode(t, nil)
		n.configure()
		installStartClaude(t, startClaudeScript)
		res := n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": cwd, "text": "hi"})
		if res.result != "" || path == "" {
			t.Fatalf("expected start failure after removing cwd; res=%+v path=%q", res, path)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("start failure left MCP file %s", path)
		}
	})

	t.Run("process-exit-stop", func(t *testing.T) {
		isolatedMCPCache(t)
		orig := nodeassistant.CLIMCPFlags
		t.Cleanup(func() { nodeassistant.CLIMCPFlags = orig })
		var path string
		nodeassistant.CLIMCPFlags = func(flags []string) ([]string, func(), error) {
			args, cleanup, err := nodeassistant.CLIMCPFlagsForOS("windows", flags)
			if err == nil {
				path = mcpFlagValue(t, args, "--mcp-config")
			}
			return args, cleanup, err
		}
		n := startNode(t, nil)
		n.configure()
		installStartClaude(t, startClaudeScript)
		res := n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hi"})
		if res.result == "" || path == "" {
			t.Fatalf("start failed: %+v path=%q", res, path)
		}
		var sent struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(res.result), &sent); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("MCP config file removed before process exit: %v", err)
		}
		n.ask("session.close", sent.SessionID, nil)
		n.until("MCP config cleaned up on exit", func() bool {
			_, err := os.Stat(path)
			return os.IsNotExist(err)
		})
	})
}
