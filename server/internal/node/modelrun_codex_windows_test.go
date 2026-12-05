package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/pelletier/go-toml/v2"
)

func TestModelRunCodexWindowsScript(t *testing.T) {
	if gitBash() == "" {
		t.Skip("requires Git Bash")
	}
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "cli", true: "source wrapper"}[wrapped], func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			if err := os.MkdirAll(bin, 0700); err != nil {
				t.Fatal(err)
			}
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0700); err != nil {
					t.Fatal(err)
				}
			}
			argsFile := filepath.Join(home, "args")
			stdinFile := filepath.Join(home, "stdin")
			sourceFile := filepath.Join(home, "source")
			write(filepath.Join(bin, "codex"), "#!/bin/sh\n"+`printf '%s\0' "$@" > "$PERSONA_TEST_ARGS"
cat > "$PERSONA_TEST_STDIN"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}' '{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":1}}'
`)
			write(filepath.Join(home, ".bashrc"), "export PATH="+scriptPath(bin)+":$PATH\nmodelrun_fixture() { codex \"$@\"; }\n")
			t.Setenv("HOME", home)
			t.Setenv("PERSONA_TEST_ARGS", filepath.ToSlash(argsFile))
			t.Setenv("PERSONA_TEST_STDIN", filepath.ToSlash(stdinFile))
			t.Setenv("PERSONA_TEST_SOURCE", filepath.ToSlash(sourceFile))
			t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "")
			n := &Node{}
			if wrapped {
				helper := filepath.Join(bin, "source-helper")
				write(helper, "#!/bin/sh\n"+`printf '%s\n' "$1" "$2" "$PERSONA_MODEL_SOURCE" > "$PERSONA_TEST_SOURCE"
shift 2
exec codex "$@"
`)
				n.bin = filepath.ToSlash(helper)
				t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "example.invalid")
			}
			dir := filepath.Join(home, "work space ' quoted")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			answer, err := n.modelRunCodex(ctx, proto.ModelRunParams{Launcher: "modelrun_fixture", Prompt: "prompt bytes", System: "system bytes"}, dir, context.DeadlineExceeded)
			if err != nil || answer.Text != "ok" || answer.Usage.OutputTokens != 1 {
				t.Fatalf("answer=%+v err=%v", answer, err)
			}
			raw, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
			var system string
			for i, arg := range args {
				if arg == "-c" && i+1 < len(args) && strings.HasPrefix(args[i+1], "model_instructions_file=") {
					var cfg struct {
						Path string `toml:"model_instructions_file"`
					}
					if err := toml.Unmarshal([]byte(args[i+1]), &cfg); err != nil {
						t.Fatal(err)
					}
					system = cfg.Path
				}
			}
			if system != filepath.Join(dir, "system.md") {
				t.Fatalf("system path=%q", system)
			}
			data, err := os.ReadFile(system)
			if err != nil || string(data) != "system bytes" {
				t.Fatalf("system bytes=%q err=%v", data, err)
			}
			data, err = os.ReadFile(stdinFile)
			if err != nil || string(data) != "prompt bytes" {
				t.Fatalf("stdin=%q err=%v", data, err)
			}
			for _, flag := range []string{"--ephemeral", "--ignore-user-config", "--ignore-rules", "--json", "mcp_servers={}", "shell_tool", "multi_agent"} {
				found := false
				for _, arg := range args {
					found = found || arg == flag
				}
				if !found {
					t.Errorf("missing isolation argument %s", flag)
				}
			}
			if wrapped {
				data, err = os.ReadFile(sourceFile)
				if err != nil || !strings.HasPrefix(string(data), "model-source\ncodex\n") || !strings.Contains(string(data), `"role":"background"`) {
					t.Fatalf("source=%q err=%v", data, err)
				}
			}
			for _, failure := range []struct{ script, want string }{
				{"exit 17\n", "exit status 17"},
				{"echo 'bash: unexpected EOF' >&2\nexit 2\n", "bash: unexpected EOF (exit status 2)"},
			} {
				write(filepath.Join(bin, "codex"), "#!/bin/sh\n"+failure.script)
				_, err := n.modelRunCodex(ctx, proto.ModelRunParams{Launcher: "modelrun_fixture", Prompt: "prompt bytes", System: "system bytes"}, dir, context.DeadlineExceeded)
				if err == nil || err.Error() != "model.run: "+failure.want {
					t.Fatalf("failure diagnostic=%v want=%q", err, failure.want)
				}
			}
			if !wrapped {
				write(filepath.Join(bin, "codex"), "#!/bin/sh\nsleep 10\n")
				timeoutCtx, stop := context.WithTimeout(ctx, 300*time.Millisecond)
				defer stop()
				_, err := n.modelRunCodex(timeoutCtx, proto.ModelRunParams{Launcher: "modelrun_fixture", Prompt: "prompt bytes"}, dir, context.DeadlineExceeded)
				if err != context.DeadlineExceeded {
					t.Fatalf("timeout=%v", err)
				}
			}
		})
	}
}

// Opt-in smoke test: uses the local CLI's existing login for one isolated turn.
func TestModelRunCodexWindowsLive(t *testing.T) {
	if os.Getenv("PERSONA_TEST_CODEX_LIVE") != "1" {
		t.Skip("requires an explicitly enabled local Codex login")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	n := &Node{bin: os.Getenv("PERSONA_TEST_SOURCE_BIN")}
	start := time.Now()
	answer, err := n.modelRunCodex(ctx, proto.ModelRunParams{Launcher: "codex", Prompt: "Reply ok.", System: "Reply briefly."}, t.TempDir(), context.DeadlineExceeded)
	t.Logf("elapsed=%s answer=%q error=%v", time.Since(start), answer.Text, err)
	if err != nil || answer.Text != "ok" {
		t.Fatalf("background turn: answer=%q error=%v", answer.Text, err)
	}
}
