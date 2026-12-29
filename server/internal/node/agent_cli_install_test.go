package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgentCLIInstallRejectsNonAllowlistedCLI(t *testing.T) {
	n := &Node{home: t.TempDir()}
	for _, bad := range []string{"", "bash", "claude; id", "$(whoami)", "rm -rf /", "python3", "../claude"} {
		_, err := n.handle(context.Background(), proto.MethodAgentCLIInstall, agentCLIMarshalJSON(t, proto.AgentCLIInstallParams{CLI: bad}))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "bad_request" {
			t.Errorf("install(%q) err = %v, want bad_request rpc.Error", bad, err)
		}
		if bad != "" {
			_, err = n.handle(context.Background(), proto.MethodAgentCLIStatus, agentCLIMarshalJSON(t, proto.AgentCLIStatusParams{CLI: bad}))
			if !errors.As(err, &re) || re.Code != "bad_request" {
				t.Errorf("status(%q) err = %v, want bad_request rpc.Error", bad, err)
			}
		}
	}
}

func TestAgentCLIInstallSingleFlightAndCacheRefresh(t *testing.T) {
	home := t.TempDir()
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeClaude := filepath.Join(binDir, "claude")

	var (
		installed atomic.Bool
		calls     atomic.Int32
		started   = make(chan struct{})
		release   = make(chan struct{})
	)

	origFind := agentCLIFindExecutable
	origRun := agentCLIRunInstaller
	origProbe := agentCLIProbeVersion
	origClaudeVer := claudeVersionOf
	t.Cleanup(func() {
		agentCLIFindExecutable = origFind
		agentCLIRunInstaller = origRun
		agentCLIProbeVersion = origProbe
		claudeVersionOf = origClaudeVer
	})

	agentCLIFindExecutable = func(bin string) string {
		if bin == "claude" && installed.Load() {
			return fakeClaude
		}
		return ""
	}
	agentCLIProbeVersion = func(_ context.Context, cli, _ string) string {
		if cli == "claude" && installed.Load() {
			return "2.1.400"
		}
		return ""
	}
	claudeVersionOf = func(context.Context) string {
		if installed.Load() {
			return "2.1.400"
		}
		return ""
	}
	agentCLIRunInstaller = func(_ context.Context, _, cli string, step func(string, string)) (agentCLIInstallResult, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		step("installing claude", "official_script")
		<-release
		installed.Store(true)
		return agentCLIInstallResult{Path: fakeClaude, Method: "official_script", Output: "Installed Claude Code 2.1.400"}, nil
	}

	n := &Node{home: home}
	// Trigger two concurrent installs for claude; only one installer run must happen.
	var wg sync.WaitGroup
	results := make([]proto.AgentCLIInstallState, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, err := n.handle(context.Background(), proto.MethodAgentCLIInstall, agentCLIMarshalJSON(t, proto.AgentCLIInstallParams{CLI: "claude"}))
			if err != nil {
				t.Errorf("install[%d]: %v", idx, err)
				return
			}
			results[idx] = out.(proto.AgentCLIInstallState)
		}(i)
	}
	<-started
	wg.Wait()

	for i, st := range results {
		if st.State != proto.AgentCLIStateInstalling {
			t.Fatalf("result[%d].State = %q, want installing", i, st.State)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("installer calls = %d, want 1 (single-flight)", calls.Load())
	}

	// Status while running shows installing for claude and idle for codex.
	rawStatus, err := n.handle(context.Background(), proto.MethodAgentCLIStatus, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("status while installing: %v", err)
	}
	rep := rawStatus.(proto.AgentCLIStatusReport)
	if len(rep.Supported) != 2 || rep.Supported[0] != "claude" || rep.Supported[1] != "codex" {
		t.Fatalf("supported = %v", rep.Supported)
	}
	if rep.CLIs[0].CLI != "claude" || rep.CLIs[0].State != proto.AgentCLIStateInstalling {
		t.Fatalf("claude state while running = %+v", rep.CLIs[0])
	}
	if rep.CLIs[1].CLI != "codex" || rep.CLIs[1].State != proto.AgentCLIStateIdle {
		t.Fatalf("codex state = %+v", rep.CLIs[1])
	}

	// Finish install and wait for background goroutine.
	close(release)
	n.cliInstall.waitBackground()

	// claudeV cache must be refreshed immediately.
	if got := n.claudeV.cached(); got != "2.1.400" {
		t.Fatalf("claudeV.cached() = %q, want 2.1.400", got)
	}

	rawDone, err := n.handle(context.Background(), proto.MethodAgentCLIStatus, agentCLIMarshalJSON(t, proto.AgentCLIStatusParams{CLI: "claude"}))
	if err != nil {
		t.Fatalf("status after install: %v", err)
	}
	doneRep := rawDone.(proto.AgentCLIStatusReport)
	if len(doneRep.CLIs) != 1 || doneRep.CLIs[0].State != proto.AgentCLIStateInstalled || doneRep.CLIs[0].Version != "2.1.400" || doneRep.CLIs[0].Path != fakeClaude {
		t.Fatalf("claude state after install = %+v", doneRep.CLIs)
	}
}

func TestAgentCLIInstallTimeout(t *testing.T) {
	origTimeout := agentCLIInstallTimeout
	origRun := agentCLIRunInstaller
	origFind := agentCLIFindExecutable
	t.Cleanup(func() {
		agentCLIInstallTimeout = origTimeout
		agentCLIRunInstaller = origRun
		agentCLIFindExecutable = origFind
	})
	agentCLIInstallTimeout = 40 * time.Millisecond
	agentCLIFindExecutable = func(string) string { return "" }
	agentCLIRunInstaller = func(ctx context.Context, _, _ string, _ func(string, string)) (agentCLIInstallResult, error) {
		<-ctx.Done()
		return agentCLIInstallResult{}, ctx.Err()
	}

	n := &Node{home: t.TempDir()}
	if _, err := n.agentCLIInstall(context.Background(), proto.AgentCLIInstallParams{CLI: "claude"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	n.cliInstall.waitBackground()

	rep, err := n.agentCLIStatus(context.Background(), proto.AgentCLIStatusParams{CLI: "claude"})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if rep.CLIs[0].State != proto.AgentCLIStateFailed || !strings.Contains(rep.CLIs[0].Error, "timed out") {
		t.Fatalf("timeout state = %+v", rep.CLIs[0])
	}
}

func TestAgentCLIOutputRedactsSecrets(t *testing.T) {
	got := sanitizeAgentCLIOutput("token sk-1234567890abcdef\nhttps://user:pass@proxy.example.com:8080\nok")
	if strings.Contains(got, "sk-1234567890abcdef") || strings.Contains(got, "user:pass@") {
		t.Fatalf("secrets leaked in sanitized output: %q", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Fatalf("expected redaction marker in %q", got)
	}
}

func agentCLIMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
