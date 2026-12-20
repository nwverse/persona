//go:build !windows && (!node_shard || node_agy)

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyPaneProxyStartScript(t *testing.T) {
	old := detectSystemProxy
	t.Cleanup(func() { detectSystemProxy = old })
	const proxy = "http://proxy.example.test:8080"
	detectSystemProxy = func(context.Context) systemProxy {
		return systemProxy{HTTP: proxy, HTTPS: proxy, Exceptions: []string{"example.test"}}
	}
	// Node-only environment values must never be serialized in a pane script.
	t.Setenv("HTTP_PROXY", "http://node-only.example.test:8080")
	dir := t.TempDir()
	n := &Node{dir: dir}
	const program = "HERDR_AGENT=agy agy --mode plan"
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(`#!/bin/sh
printf '%s\n' "$*" "$HTTP_PROXY" "$https_proxy" "$NO_PROXY" "$no_proxy" "$HERDR_AGENT"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"sh", "bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			sh, err := exec.LookPath(shell)
			if err != nil {
				t.Skip(err)
			}
			line := n.workAgentStartCommand(t.Context(), &herdrHost{}, agyAgent, agyAgent, program, sh)
			if strings.Contains(line, "node-only") {
				t.Fatal("node proxy in a terminal start script")
			}
			for _, tc := range []struct{ setup, want string }{
				{"", "--mode plan\n" + proxy + "\n" + proxy + "\nupper," + loopbackNoProxy + ",example.test\nlower," + loopbackNoProxy + ",example.test\nagy"},
				{"export https_proxy=explicit", "--mode plan\n\nexplicit\nupper\nlower\nagy"},
				{"export ALL_PROXY=''", "--mode plan\n\n\nupper\nlower\nagy"},
				{"agy() { printf 'wrapper %s %s\\n' \"$*\" \"${HTTP_PROXY-unset}\"; }", "wrapper --mode plan unset"},
			} {
				path, err := writeStartScript(dir, line, "")
				if err != nil {
					t.Fatal(err)
				}
				script := tc.setup + "\n. " + shellQuote(path) + "\nprintf 'after=%s\\n' \"${HTTP_PROXY-unset}\""
				cmd := exec.Command(sh, "-c", script)
				cmd.Env = []string{"HOME=" + dir, "PATH=" + dir + ":/usr/bin:/bin", "NO_PROXY=upper", "no_proxy=lower"}
				if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want+"\nafter=unset\n" {
					t.Errorf("%s: %v, got %q, want %q followed by clean shell", tc.setup, err, out, tc.want)
				}
			}
		})
	}
}

func TestAgyPaneProxyOnlyForPlainPrivateStarts(t *testing.T) {
	n := &Node{dir: t.TempDir()}
	old := detectSystemProxy
	t.Cleanup(func() { detectSystemProxy = old })
	detectSystemProxy = func(context.Context) systemProxy {
		t.Fatal("unexpected system proxy lookup")
		return systemProxy{}
	}
	for _, tc := range []struct{ kind, command, shell string }{
		{agyAgent, "custom", "sh"},
		{agyAgent, "agy --remote-agent", "zsh"},
		{agyAgent, "node launch agy", "bash"},
		{agyAgent, agyAgent, "fish"},
		{agyAgent, agyAgent, "unknown"},
		{cursorAgent, "cursor", "sh"},
	} {
		if got := n.workAgentStartCommand(t.Context(), &herdrHost{}, tc.kind, tc.command, tc.command, tc.shell); got != n.agentStartCommand(tc.command, localShellQuote, tc.shell) {
			t.Fatalf("unexpected change to %v", tc)
		}
	}
	n.workAgentStartCommand(t.Context(), nil, agyAgent, agyAgent, "agy", "sh")
	detectSystemProxy = func(context.Context) systemProxy { return systemProxy{} }
	if got := n.workAgentStartCommand(t.Context(), &herdrHost{}, agyAgent, agyAgent, "agy", "sh"); got != n.agentStartCommand("agy", localShellQuote, "sh") {
		t.Fatal("changed a launch with no system proxy")
	}
}
