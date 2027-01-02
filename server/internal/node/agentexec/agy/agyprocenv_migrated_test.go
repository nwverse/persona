package agy_test

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// Migrated from server/internal/node/agyinput_test.go (S5). The owner rule is
// agy.InputOrchReadProcEnv plus agyinput.ReadProcEnvBlob; the OS environ reader
// is hostproc.ReadProcEnviron, the same process helper the node root adapter
// readAgyProcEnv delegates to. The root idleTerminalTestProcess re-executes the
// node test binary through its TestMain; this owner harness re-executes this
// package's test binary with -test.run pointing at TestAgyOwnerProcEnvIdleChild.

const relocatedIdleChildEnv = "AGY_OWNER_PROC_ENV_IDLE"

// TestAgyOwnerProcEnvIdleChild blocks on stdin in the spawned fixture process.
// It skips in the normal test run; the parent spawns the binary with
// relocatedIdleChildEnv set.
func TestAgyOwnerProcEnvIdleChild(t *testing.T) {
	if os.Getenv(relocatedIdleChildEnv) != "1" {
		t.Skip("proc-env idle child fixture")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func relocatedIdleProcess(t *testing.T, env ...string) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgyOwnerProcEnvIdleChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), relocatedIdleChildEnv+"=1")
	cmd.Env = append(cmd.Env, env...)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		if err := input.Close(); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return cmd.Process.Pid, stop
}

func relocatedReadProcEnv(pid int) map[string]string {
	return agy.InputOrchReadProcEnv(hostproc.ReadProcEnviron, pid)
}

// agy's language server is found in the environment of a process under the pane's agy, as agy starts its commands.
func TestReadAgyProcEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy's environment is not read on Windows")
	}
	t.Setenv(agyinput.LSAddressEnv, "")
	t.Setenv(agyinput.LSTokenEnv, "")
	// The test binary kept idle, not sleep: macOS's ps -E shows no environment for its own system binaries.
	pid, stop := relocatedIdleProcess(t, agyinput.LSAddressEnv+"=127.0.0.1:43210", agyinput.LSTokenEnv+"=csrf-env-token")
	var env map[string]string
	waitForEnv(t, "the child's environment", func() bool {
		env = relocatedReadProcEnv(pid)
		return env[agyinput.LSTokenEnv] != ""
	})
	if env[agyinput.LSAddressEnv] != "127.0.0.1:43210" || env[agyinput.LSTokenEnv] != "csrf-env-token" {
		t.Fatalf("env %v", env)
	}
	// A process that is not one of agy's commands reads as none (not nil: its environment was read); one that has
	// exited runs nothing. Read once it has started: Linux shows a process still in exec with an empty environment
	// for some microseconds after Start returns, and that reads as unreadable (nil), which keeps a card.
	other, _ := relocatedIdleProcess(t)
	waitForEnv(t, "the other process's environment", func() bool {
		env = relocatedReadProcEnv(other)
		return env != nil
	})
	if len(env) != 0 {
		t.Fatalf("another process: %v", env)
	}
	stop()
	if env := relocatedReadProcEnv(pid); env == nil || len(env) != 0 {
		t.Fatalf("an exited process: %v", env)
	}
}

func waitForEnv(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(20 * time.Millisecond)
	}
}
