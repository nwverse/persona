package agymodels

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestModelRunAgyColdOptionalEffortRetry(t *testing.T) {
	skipPOSIXOnWindows(t, "agy cold runs a POSIX shell launcher")
	shell, rcName, rcEnvVar := fixtureLoginShell(t)
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	argvLog := filepath.Join(t.TempDir(), "argv.log")
	modeFile := filepath.Join(t.TempDir(), "mode")
	fakeAgyBin := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> " + shellQuote(argvLog) + "\n" +
		"mode=$(cat " + shellQuote(modeFile) + " 2>/dev/null)\n" +
		"has_effort=0\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"--effort\" ]; then has_effort=1; fi\n" +
		"done\n" +
		"if [ \"$mode\" = \"isolation_err\" ]; then\n" +
		"  echo 'unknown flag: --disable-slash-commands (effort check)' >&2\n" +
		"  exit 2\n" +
		"fi\n" +
		"if [ \"$has_effort\" = \"1\" ] && [ \"$mode\" = \"conflict\" ]; then\n" +
		"  echo 'Error: --model gemini-4-hydrogen-high conflicts with --effort=low' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"if [ \"$has_effort\" = \"1\" ] && [ \"$mode\" = \"effort_unsupported\" ]; then\n" +
		"  echo 'Error: --effort=low is not supported for model \"gemini-2.5-flash\"' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		`printf '{"event":"init","conversation_id":"c-cold","init":{"model":"gemini-2.5-flash"}}'
printf '\n'
printf '{"event":"result","result":{"conversation_id":"c-cold","status":"SUCCESS","response":"cold-retry-ok","num_turns":1,"usage":{"input_tokens":4,"output_tokens":2}}}'
printf '\n'
`
	if err := os.WriteFile(fakeAgyBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rcPath := filepath.Join(home, rcName)
	if err := os.WriteFile(rcPath, []byte("export PATH="+shellQuote(binDir)+":$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", shell)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	if rcEnvVar != "" {
		t.Setenv(rcEnvVar, rcPath)
	}

	n := newTestNode(home)
	n.host.bin = fakeAgyBin
	n.verified = true

	reset := func(mode string) {
		_ = os.Remove(argvLog)
		if err := os.WriteFile(modeFile, []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readCalls := func() []string {
		raw, err := os.ReadFile(argvLog)
		if err != nil {
			return nil
		}
		var lines []string
		for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			if line != "" && line != "acp --help" { // the folder-flag probe
				lines = append(lines, line)
			}
		}
		return lines
	}
	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "timeout"}

	t.Run("EffortOptional retries once without --effort and preserves all isolation flags", func(t *testing.T) {
		reset("effort_unsupported")
		ans, err := n.agyRuns().modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut)
		if err != nil || ans.Text != "cold-retry-ok" {
			t.Fatalf("optional cold retry failed: ans=%+v err=%v", ans, err)
		}
		calls := readCalls()
		if len(calls) != 2 {
			t.Fatalf("expected 2 invocations (with and without --effort), got %d: %q", len(calls), calls)
		}
		if !strings.Contains(calls[0], "--effort low") {
			t.Fatalf("first call missing --effort low: %q", calls[0])
		}
		if strings.Contains(calls[1], "--effort") {
			t.Fatalf("retry call still passed --effort: %q", calls[1])
		}
		for _, required := range []string{"--agent persona-model-run", "--input-format stream-json", "--output-format stream-json", "--disable-slash-commands", "--settings"} {
			if !strings.Contains(calls[1], required) {
				t.Fatalf("retry call dropped required isolation flag %q: %q", required, calls[1])
			}
		}
	})

	t.Run("explicit EffortOptional=false fails closed without retry", func(t *testing.T) {
		reset("effort_unsupported")
		if _, err := n.agyRuns().modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: false,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Fatalf("expected explicit effort error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry, got %d: %q", len(calls), calls)
		}
	})

	t.Run("model/effort conflict fails closed even when EffortOptional=true", func(t *testing.T) {
		reset("conflict")
		if _, err := n.agyRuns().modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-4-hydrogen-high",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "conflicts with --effort=low") {
			t.Fatalf("expected conflict error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry on conflict, got %d: %q", len(calls), calls)
		}
	})

	t.Run("isolation flag error fails closed even when EffortOptional=true", func(t *testing.T) {
		reset("isolation_err")
		if _, err := n.agyRuns().modelRunAgyCold(context.Background(), proto.ModelRunParams{
			Launcher:       "agy",
			Model:          "gemini-2.5-flash",
			Effort:         "low",
			EffortOptional: true,
			Prompt:         "ping",
		}, true, timedOut); err == nil || !strings.Contains(err.Error(), "required isolation flags") {
			t.Fatalf("expected isolation flag error, got %v", err)
		}
		if calls := readCalls(); len(calls) != 1 {
			t.Fatalf("expected 1 invocation without retry on isolation error, got %d: %q", len(calls), calls)
		}
	})
}

func TestModelRunAgyColdOverridesDisableAutoUpdateEnv(t *testing.T) {
	out := t.TempDir()
	fakeModelRunCLIHome(t, "agy", "agy", `[ "$1" = acp ] && exit 2
printf '%s\n' "$AGY_CLI_DISABLE_AUTO_UPDATE" > `+shellQuote(filepath.Join(out, "env"))+`
printf '{"event":"init","conversation_id":"c-upd","init":{"model":"gemini-4-hydrogen-low"}}\n'
printf '{"event":"result","result":{"conversation_id":"c-upd","status":"SUCCESS","response":"ok","num_turns":1}}\n'
`)
	// Even if the parent process explicitly sets AGY_CLI_DISABLE_AUTO_UPDATE=false, cold model.run forces true.
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "false")
	n := newTestNode(os.Getenv("HOME"))
	got, err := runModelWithNode(t, n, proto.ModelRunParams{Launcher: "agy", Prompt: "/plan check updater env"})
	if a, ok := got.(proto.ModelRunAnswer); err != nil || !ok || a.Text != "ok" {
		t.Fatalf("cold model.run: %#v %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(out, "env"))
	if err != nil {
		t.Fatalf("read captured env: %v", err)
	}
	if gotEnv := strings.TrimSpace(string(b)); gotEnv != "true" {
		t.Fatalf("AGY_CLI_DISABLE_AUTO_UPDATE = %q, want %q", gotEnv, "true")
	}
}
