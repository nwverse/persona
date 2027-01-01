//go:build !node_shard || node_agy

package node

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
)

// The warm agy pool keeps one worker per process key (the launcher and its channel connection), several at once, and
// never reads or writes agy's machine-wide modelProvider.

// TestModelRunAgyWarmLRUNeverEvictsBusy moved to
// internal/node/agentexec/modelpool/warm_pool_rules_whitebox_test.go (#33387,
// W10-1b1): it exercises the exported Pool state machine directly.

func TestAgyMachineModelProviderNeitherReadNorWritten(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	settingsPath := filepath.Join(fx.realAgy, "settings.json")
	machine := `{"modelProvider":"gemini","customModelsConfig":{"models":["fixture"]}}`
	if err := os.WriteFile(settingsPath, []byte(machine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_API_KEY", "fixture-node-env-key")

	mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy", Prompt: "native"})
	startups := countAgyStartups(t, fx.tracePath)
	if len(startups) != 1 {
		t.Fatalf("startups = %d", len(startups))
	}
	if s := startups[0].SettingsJSON; strings.Contains(s, "modelProvider") || !strings.Contains(s, "customModelsConfig") {
		t.Fatalf("native worker settings must not take the machine's modelProvider: %s", s)
	}
	for _, ev := range readFakeTrace(t, fx.tracePath) {
		if ev.Method == "authenticate" {
			t.Fatalf("native sign-in worker authenticated with %q", ev.AuthMethod)
		}
	}
	if b, err := os.ReadFile(settingsPath); err != nil || string(b) != machine {
		t.Fatalf("machine settings.json changed: %q %v", b, err)
	}

	// The machine config editor no longer offers or writes modelProvider.
	settings, err := fx.node.getAgySettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settings {
		if s.Key == "modelProvider" {
			t.Fatal("agy settings still expose modelProvider")
		}
	}
	if err := fx.node.setAgySetting("modelProvider", "oauth"); err == nil {
		t.Fatal("setAgySetting accepted modelProvider")
	}
	if b, _ := os.ReadFile(settingsPath); string(b) != machine {
		t.Fatalf("machine settings.json changed by the editor: %q", b)
	}
}

// readFakeTrace reads the fake ACP subprocess trace shared by agy profile and model-run entry tests.
func readFakeTrace(t *testing.T, path string) []agyfakeacp.TraceEvent {
	t.Helper()
	return agyfakeacp.ReadTrace(t, path)
}

// countAgyStartups returns the worker process startups in the trace.
func countAgyStartups(t *testing.T, tracePath string) []agyfakeacp.TraceEvent {
	t.Helper()
	var out []agyfakeacp.TraceEvent
	for _, ev := range readFakeTrace(t, tracePath) {
		if ev.Method == "startup" {
			out = append(out, ev)
		}
	}
	return out
}

// profileWorkerDirs reports each profile's warm worker workspace from the fake ACP startup trace.
func profileWorkerDirs(events []agyfakeacp.TraceEvent) map[string]string {
	out := map[string]string{}
	for _, ev := range events {
		if ev.Method == "startup" && ev.Profile != "" {
			out["agy-profile:"+ev.Profile] = filepath.Dir(ev.Cwd)
		}
	}
	return out
}

// TestModelRunAgyWarmServeCloseENTRY is the cross-domain Node.Serve entry assertion: exiting Serve closes the
// warm pool, removes every worker directory and exits the worker process. The TTL/key/rotation subtests of the former
// combined test moved to agentexec/agy/agymodels with the pool rules.
func TestModelRunAgyWarmServeCloseENTRY(t *testing.T) {
	fx := setupFakeAgyWarm(t, nil)
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.logger = log.New(io.Discard, "", 0)

	pr, pw := io.Pipe()
	serveDone := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		serveDone <- n.Serve(ctx, pr, io.Discard, nil)
	}()

	// Warm up a worker on this live Node.
	if _, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "serve-1"}); err != nil {
		t.Fatal(err)
	}
	startups := countAgyStartups(t, fx.tracePath)
	if len(startups) == 0 {
		t.Fatal("no warm worker startup was traced")
	}
	last := startups[len(startups)-1]
	pid, dir := last.PID, filepath.Dir(last.Cwd) // Cwd is <workerDir>/ws.

	// End the hub connection so Node.Serve exits and its deferred pool Close runs.
	_ = pw.Close()
	cancel()
	select {
	case <-serveDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not exit")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("workerDir leaked after Node.Serve exit: %s", dir)
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for osproc.Alive(pid) {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("worker %d still alive after Serve", pid)
		}
	}
}
