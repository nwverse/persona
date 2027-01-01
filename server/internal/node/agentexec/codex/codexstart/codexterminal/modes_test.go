package codexterminal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Codex's refusals as 0.169 to 0.171 print them, each only when it is new on the screen (one more copy than before
// counts), at the start of its line and about what was typed.
// Only Codex's record written after the typing counts, and only with the values typed; a level alone matches whatever
// model, a model alone whatever level.
func TestCodexSettingsRecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	earlier := cxSettingsLine("gpt-b", "max") + "\n"
	if err := os.WriteFile(path, []byte(earlier+cxSettingsLine("gpt-a", "")+"\n"+cxSettingsLine("gpt-a", "low")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	from := int64(len(earlier))
	for _, c := range []struct {
		model, effort string
		want          bool
	}{
		{"gpt-a", "low", true}, {"", "low", true}, {"gpt-a", "", true},
		{"gpt-b", "max", false}, {"", "max", false}, {"gpt-a", "high", false},
	} {
		if got := SettingsRecorded(path, from, TerminalSettings{Model: c.model, Effort: c.effort}); got != c.want {
			t.Errorf("%q %q: %v", c.model, c.effort, got)
		}
	}
	if SettingsRecorded(filepath.Join(t.TempDir(), "none.jsonl"), 0, TerminalSettings{Effort: "low"}) {
		t.Error("a missing rollout recorded a change")
	}
}

// codexBinaryVersion caches `<exe> --version` by (path, mtime, size, inode), invalidates on mtime change or atomic
// replacement, keeps separate paths independent, throttles failed probes without poisoning cancelled callers, and
// executes a real binary end-to-end on Unix.
func TestCodexVersionCache(t *testing.T) {
	t.Run("caches by path and invalidates on mtime change with identical file size", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "12345678")
		var runs atomic.Int32
		ver := "codex-cli 0.168.0\n"
		RunVersion = func(context.Context, string) ([]byte, error) {
			runs.Add(1)
			return []byte(ver), nil
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.168.0" {
			t.Fatalf("first read = %q, want 0.168.0", got)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.168.0" {
			t.Fatalf("cached read = %q, want 0.168.0", got)
		}
		if runs.Load() != 1 {
			t.Fatalf("ran --version %d times on unchanged file, want 1", runs.Load())
		}
		// Bump mtime while keeping size and inode identical.
		ver = "codex-cli 0.169.0\n"
		next := time.Now().Add(5 * time.Second)
		if err := os.Chtimes(bin, next, next); err != nil {
			t.Fatal(err)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.169.0" {
			t.Fatalf("after mtime change = %q, want 0.169.0", got)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.169.0" {
			t.Fatalf("re-cached read = %q, want 0.169.0", got)
		}
		if runs.Load() != 2 {
			t.Fatalf("ran --version %d times after mtime change, want 2", runs.Load())
		}
	})

	t.Run("invalidates on atomic replacement and caches distinct paths independently", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		dir := t.TempDir()
		binA := writeFakeCodexBin(t, filepath.Join(dir, "a", "codex"), "same-len")
		binB := writeFakeCodexBin(t, filepath.Join(dir, "b", "codex"), "same-len")
		stamp := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
		if err := os.Chtimes(binA, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		versions := map[string]string{binA: "codex-cli 0.168.1\n", binB: "codex-cli 0.170.0\n"}
		var runs atomic.Int32
		RunVersion = func(_ context.Context, exe string) ([]byte, error) {
			runs.Add(1)
			return []byte(versions[exe]), nil
		}
		if got := BinaryVersion(context.Background(), binA); got != "0.168.1" {
			t.Fatalf("binA = %q", got)
		}
		if got := BinaryVersion(context.Background(), binB); got != "0.170.0" {
			t.Fatalf("binB = %q", got)
		}
		if got := BinaryVersion(context.Background(), binA); got != "0.168.1" {
			t.Fatalf("binA second read = %q", got)
		}
		if got := BinaryVersion(context.Background(), binB); got != "0.170.0" {
			t.Fatalf("binB second read = %q", got)
		}
		if runs.Load() != 2 {
			t.Fatalf("two distinct binaries thrashed cache: %d runs, want 2", runs.Load())
		}
		// Atomically replace binA with a new file carrying the exact same size and mtime.
		tmp := writeFakeCodexBin(t, filepath.Join(dir, "a", "codex.new"), "same-len")
		if err := os.Chtimes(tmp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, binA); err != nil {
			t.Fatal(err)
		}
		versions[binA] = "codex-cli 0.171.0\n"
		if got := BinaryVersion(context.Background(), binA); got != "0.171.0" {
			t.Fatalf("after atomic replace = %q, want 0.171.0", got)
		}
		if runs.Load() != 3 {
			t.Fatalf("runs = %d, want 3", runs.Load())
		}
	})

	t.Run("failed run backs off until mtime change or retry window, cancelled ctx not cached", func(t *testing.T) {
		resetCodexVersionTestHooks(t)
		BinaryVersionRetry = time.Minute
		bin := writeFakeCodexBin(t, filepath.Join(t.TempDir(), "codex"), "stub")
		var runs atomic.Int32
		fail := true
		RunVersion = func(ctx context.Context, _ string) ([]byte, error) {
			runs.Add(1)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if fail {
				return nil, errors.New("exit status 1")
			}
			return []byte("codex-cli 0.169.5\n"), nil
		}
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		if got := BinaryVersion(cancelled, bin); got != "" {
			t.Fatalf("cancelled ctx returned %q", got)
		}
		if runs.Load() != 0 {
			t.Fatalf("pre-cancelled ctx ran --version %d times", runs.Load())
		}
		// First real failure caches backoff so repeated list refreshes do not respawn failing binary.
		if got := BinaryVersion(context.Background(), bin); got != "" {
			t.Fatalf("failing binary returned %q", got)
		}
		if got := BinaryVersion(context.Background(), bin); got != "" {
			t.Fatalf("backed-off binary returned %q", got)
		}
		if runs.Load() != 1 {
			t.Fatalf("failing binary ran %d times during backoff, want 1", runs.Load())
		}
		// Updating the binary's mtime immediately bypasses backoff and reads the fixed binary.
		fail = false
		next := time.Now().Add(10 * time.Second)
		if err := os.Chtimes(bin, next, next); err != nil {
			t.Fatal(err)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.169.5" {
			t.Fatalf("fixed binary after mtime bump = %q, want 0.169.5", got)
		}
		if runs.Load() != 2 {
			t.Fatalf("runs = %d, want 2", runs.Load())
		}
	})

	t.Run("real executable script end-to-end with mtime invalidation and timeout fallback", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses POSIX shell script as fake codex binary")
		}
		resetCodexVersionTestHooks(t)
		dir := t.TempDir()
		logPath := filepath.Join(dir, "runs")
		bin := filepath.Join(dir, "codex")
		writeFakeCodexBin(t, bin, "#!/bin/sh\necho x >> "+logPath+"\necho 'codex-cli 0.168.9'\n")
		if got := BinaryVersion(context.Background(), bin); got != "0.168.9" {
			t.Fatalf("real script first read = %q, want 0.168.9", got)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.168.9" {
			t.Fatalf("real script cached read = %q, want 0.168.9", got)
		}
		b, err := os.ReadFile(logPath)
		if err != nil || strings.Count(string(b), "x") != 1 {
			t.Fatalf("real script ran %d times, want 1", strings.Count(string(b), "x"))
		}
		writeFakeCodexBin(t, bin, "#!/bin/sh\necho x >> "+logPath+"\necho 'codex-cli 0.169.1'\n")
		next := time.Now().Add(5 * time.Second)
		if err := os.Chtimes(bin, next, next); err != nil {
			t.Fatal(err)
		}
		if got := BinaryVersion(context.Background(), bin); got != "0.169.1" {
			t.Fatalf("real script upgraded read = %q, want 0.169.1", got)
		}
		b, err = os.ReadFile(logPath)
		if err != nil || strings.Count(string(b), "x") != 2 {
			t.Fatalf("real script ran %d times after upgrade, want 2", strings.Count(string(b), "x"))
		}
		// Hanging binary times out cleanly and returns "" (triggering rollout fallback).
		BinaryVersionTimeout = 100 * time.Millisecond
		hang := writeFakeCodexBin(t, filepath.Join(dir, "codex-hang"), "#!/bin/sh\nsleep 5\n")
		if got := BinaryVersion(context.Background(), hang); got != "" {
			t.Fatalf("hanging binary returned %q, want empty", got)
		}
	})
}

func TestTerminalSpeedConfirmation(t *testing.T) {
	refused := "■ Speed 'ultrafast' is unavailable for example. Available: standard, priority."
	target := TerminalSettings{Tier: "ultrafast"}
	if TerminalOutcome(refused, refused, target) != nil ||
		TerminalOutcome(refused, refused+"\n"+refused, target) == nil {
		t.Fatal("did not distinguish current runtime refusals from old screen text")
	}
}

// resetCodexVersionTestHooks resets the process-lookup and binary-version test seams and cache between tests.
func resetCodexVersionTestHooks(t *testing.T) {
	t.Helper()
	oldExec, oldRun := ProcessExecPath, RunVersion
	oldTimeout, oldRetry := BinaryVersionTimeout, BinaryVersionRetry
	clearCache := func() {
		codexdiscovery.ResetBinaryVersionCache()
	}
	clearCache()
	t.Cleanup(func() {
		ProcessExecPath, RunVersion = oldExec, oldRun
		BinaryVersionTimeout, BinaryVersionRetry = oldTimeout, oldRetry
		clearCache()
	})
}

// writeFakeCodexBin writes an executable file at path and returns its path. On Unix it is a runnable shell script that
// records each `--version` invocation into countFile (when non-empty) and runs body; on Windows a regular placeholder
// file is written for stubbed-runner tests.
func writeFakeCodexBin(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(body, "#!") {
		return fakeexe.Write(t, path, body) // <path>.exe on Windows (#32726)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// cxSettingsLine is the thread_settings_applied Codex writes when it applies model and effort ("" effort: null).
func cxSettingsLine(model, effort string) string {
	var e any
	if effort != "" {
		e = effort
	}
	b, _ := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "type": "event_msg",
		"payload": map[string]any{"type": "thread_settings_applied", "thread_id": "01a19756-bcef-7f23-91dd-a562c8d078e4",
			"thread_settings": map[string]any{"model": model, "reasoning_effort": e, "approval_policy": "on-request"}}})
	return string(b)
}
