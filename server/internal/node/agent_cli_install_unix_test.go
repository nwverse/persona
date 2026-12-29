//go:build !windows

package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	machineprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentCLIInstallClaudeScriptDownloadAndExec(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")

	// Serve a local fake installer script that installs a fake claude binary into ~/.local/bin.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`#!/bin/sh
set -eu
mkdir -p "$HOME/.local/bin"
cat > "$HOME/.local/bin/claude" <<'EOF'
#!/bin/sh
echo "2.1.500 (Claude Code)"
EOF
chmod +x "$HOME/.local/bin/claude"
echo "claude installed ok"
`))
	}))
	defer srv.Close()

	origURL := agentCLIClaudeScriptURL
	origFind := agentCLIFindExecutable
	origSystem := agentSystemDirs
	origDistro := distroNodeDir
	t.Cleanup(func() {
		agentCLIClaudeScriptURL = origURL
		agentCLIFindExecutable = origFind
		agentSystemDirs = origSystem
		distroNodeDir = origDistro
	})
	agentSystemDirs = []string{t.TempDir()}
	distroNodeDir = t.TempDir()
	agentCLIClaudeScriptURL = srv.URL + "/install.sh"
	agentCLIFindExecutable = func(bin string) string {
		p := filepath.Join(home, ".local", "bin", bin)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		return ""
	}

	// Prime toolchain cache before install to verify invalidation works.
	localProbe := machineprobe.NewLocal(home, filepath.Join(home, ".persona"), nil)
	before, err := localProbe.Toolchain(context.Background(), proto.MachineToolchainParams{})
	if err != nil {
		t.Fatalf("before Toolchain: %v", err)
	}
	if before.Cached {
		t.Fatal("first toolchain probe should not be cached")
	}

	n := &Node{home: home}
	st, err := n.agentCLIInstall(context.Background(), proto.AgentCLIInstallParams{CLI: "claude"})
	if err != nil {
		t.Fatalf("agentCLIInstall: %v", err)
	}
	if st.State != proto.AgentCLIStateInstalling {
		t.Fatalf("initial state = %+v", st)
	}
	n.cliInstall.waitBackground()

	rep, err := n.agentCLIStatus(context.Background(), proto.AgentCLIStatusParams{CLI: "claude"})
	if err != nil {
		t.Fatalf("agentCLIStatus: %v", err)
	}
	got := rep.CLIs[0]
	if got.State != proto.AgentCLIStateInstalled || got.Version != "2.1.500" || got.Method != "official_script" {
		t.Fatalf("installed state = %+v", got)
	}

	// Next Toolchain probe without Refresh must NOT serve stale cache.
	after, err := localProbe.Toolchain(context.Background(), proto.MachineToolchainParams{})
	if err != nil {
		t.Fatalf("after Toolchain: %v", err)
	}
	if after.Cached {
		t.Fatal("toolchain probe after CLI install should bypass invalidated cache")
	}
}

func TestAgentCLIInstallCodexMissingPrereqsGivesActionableError(t *testing.T) {
	home := t.TempDir()
	empty := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", empty)

	origSystem := agentSystemDirs
	origDistro := distroNodeDir
	origOS := agentCLIInstallOS
	origFind := agentCLIFindExecutable
	t.Cleanup(func() {
		agentSystemDirs = origSystem
		distroNodeDir = origDistro
		agentCLIInstallOS = origOS
		agentCLIFindExecutable = origFind
	})
	agentSystemDirs = []string{empty}
	distroNodeDir = empty
	agentCLIInstallOS = func() string { return "linux" }
	agentCLIFindExecutable = func(string) string { return "" }

	n := &Node{home: home}
	if _, err := n.agentCLIInstall(context.Background(), proto.AgentCLIInstallParams{CLI: "codex"}); err != nil {
		t.Fatalf("agentCLIInstall codex: %v", err)
	}
	n.cliInstall.waitBackground()

	rep, err := n.agentCLIStatus(context.Background(), proto.AgentCLIStatusParams{CLI: "codex"})
	if err != nil {
		t.Fatalf("agentCLIStatus codex: %v", err)
	}
	got := rep.CLIs[0]
	if got.State != proto.AgentCLIStateFailed || !strings.Contains(got.Error, "Node.js (npm)") {
		t.Fatalf("codex failed state = %+v, want actionable npm prerequisite error", got)
	}
}
