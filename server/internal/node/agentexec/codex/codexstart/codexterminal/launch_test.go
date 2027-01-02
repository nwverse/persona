package codexterminal

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

func TestCodexHooksReviewLocalization(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := i18n.T(lang, "node-codex-start.hooks_review")
		if strings.TrimSpace(got) == "" || !strings.Contains(got, "Hooks need review") {
			t.Errorf("locale %s hooks_review = %q, want non-empty message mentioning Hooks need review", lang, got)
		}
	}
}

func TestCodexExecutionArgsBeforePromptSeparator(t *testing.T) {
	got := ExecutionArgs([]string{"codex", "--"}, modelswitch.Execution{Model: "purpose", Effort: "high"})
	want := []string{"codex", "--model", "purpose", "-c", "model_reasoning_effort=high", "--"}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
}

func TestCodexStartPreservesLauncherConfig(t *testing.T) {
	if params, _ := codexdaemon.StartParams([]string{"codex", "--model", "default"}, "/workspace", modelswitch.Execution{Model: "default"}); params == nil || params["model"] != nil {
		t.Fatalf("the placeholder of a legacy hub went to the shared daemon: %v", params) // its forms: codexstart, TestPlanArgsDefaultPlaceholder
	}
	for _, argv := range [][]string{
		{"codex", "-c", `model="custom"`, "-c", "model_provider=local"},
		{"codex", "--config=model=custom", "--config", "model_provider=local"},
	} {
		if !codexstart.HasModelOrProfile(argv, codexstart.ValueFlags) || codexstart.OwnProcess(argv) == "" {
			t.Fatalf("launcher configuration not detected: %q", argv)
		}
		if params, _ := codexdaemon.StartParams(argv, "/workspace", modelswitch.Execution{}); params != nil {
			t.Fatalf("provider override must stay with the launcher: %v", params)
		}
		if got := ExecutionArgs(argv, modelswitch.Execution{}); !slices.Equal(got, argv) {
			t.Fatalf("terminal arguments = %q, want %q", got, argv)
		}
	}
}

// Execute the captured start through codex-start and, for managed launchers, the real launch socket path.
// The rule both paths apply, the node to a start's argv and personad launch to a managed launcher's deferred one: the flag
// goes before the first "--" unless the options there already bypass, and a value flag's value is not an option. These
// are the shapes TestCodexStartBypassLauncherArguments starts for real.
func TestCodexBypassArgsShapes(t *testing.T) {
	const bypass = "--dangerously-bypass-approvals-and-sandbox"
	for _, c := range []struct{ args, want []string }{
		{[]string{"codex"}, []string{"codex", bypass}},
		{[]string{"codex", "--yolo"}, []string{"codex", "--yolo"}},
		{[]string{"codex", bypass}, []string{"codex", bypass}},
		{[]string{"codex", "--"}, []string{"codex", bypass, "--"}},
		{[]string{"codex", "--", "--yolo"}, []string{"codex", bypass, "--", "--yolo"}},
		{[]string{"codex", "--", bypass}, []string{"codex", bypass, "--", bypass}},
		{[]string{"codex", "--yolo", "--", "--yolo"}, []string{"codex", "--yolo", "--", "--yolo"}},
		{[]string{"codex", "--model", "sample-model", "--", "--", "--yolo"}, []string{"codex", "--model", "sample-model", bypass, "--", "--", "--yolo"}},
		{[]string{"codex", "--model", "--yolo"}, []string{"codex", "--model", "--yolo", bypass}},
	} {
		args := slices.Clone(c.args)
		if got := codexstart.BypassArgs(args, codexstart.ValueFlags); !slices.Equal(got, c.want) || !slices.Equal(args, c.args) {
			t.Errorf("codexstart.BypassArgs(%q, codexstart.ValueFlags) = %q (argv now %q), want %q", c.args, got, args, c.want)
		}
	}
}

func TestCodexStartWaitFromEnv(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 180 * time.Second},
		{" 4m30s ", 270 * time.Second},
		{"invalid", 180 * time.Second},
		{"0s", 180 * time.Second},
		{"-1s", 180 * time.Second},
	} {
		t.Setenv(codexstart.StartWaitEnv, tc.value)
		if got := codexstart.WaitFromEnv(log.Printf); got != tc.want {
			t.Errorf("%s=%q: got %s, want %s", codexstart.StartWaitEnv, tc.value, got, tc.want)
		}
	}
}

func TestCodexExecutionDefaultPlaceholder(t *testing.T) {
	for _, argv := range [][]string{{"codex", "exec"}, {"codex", "--model", "default", "exec"}, {"codex", "--model=default", "exec", "--"}} {
		for _, model := range []string{"", "default"} {
			got := ExecutionArgs(argv, modelswitch.Execution{Model: model})
			for _, arg := range got {
				if arg == "default" || arg == "--model=default" {
					t.Fatalf("placeholder reached Codex: %v", got)
				}
			}
		}
	}
}

func TestCodexPlaceholderKeepsLauncherDefault(t *testing.T) {
	got := ExecutionArgs([]string{"codex", "--model", "configured-model", "exec"}, modelswitch.Execution{Model: "default"})
	if !slices.Contains(got, "configured-model") {
		t.Fatalf("lost target launcher default: %v", got)
	}
}

// codex-start's notes (the agent sandbox not wrapping the start) are never read as it failing: the Codex after them
// has the message.
func TestCodexStartNotesAreNoFailure(t *testing.T) {
	var b strings.Builder
	codexstart.StartNotef(&b, "agent sandbox: %s not wrapped (%s): %s", "codex-start", "off", "why")
	if strings.Contains(b.String(), codexstart.StartErrorPrefix) {
		t.Fatalf("a note reads as codex-start failing: %q", b.String())
	}
}

// codex-start claims its file by renaming it away before it reads it, and a node that withdrew it first leaves it
// nothing: exactly one of them has the message.
func TestCodexStartClaimsItsFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "start.json")
	if err := os.WriteFile(file, []byte(`{"argv":["codex"],"prompt":"hi"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := ClaimCodexStartFile(file)
	if err != nil || !strings.Contains(string(b), `"hi"`) {
		t.Fatalf("claimed %q, %v", b, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if os.Rename(file, file+".withdrawn") == nil {
		t.Error("the node could still withdraw a claimed file")
	}
	if err := os.WriteFile(file, []byte(`{"argv":["codex"],"prompt":"hi"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, file+".withdrawn"); err != nil { // the node withdraws it first
		t.Fatal(err)
	}
	if b, err := ClaimCodexStartFile(file); err == nil {
		t.Fatalf("codex-start claimed a withdrawn file: %q", b)
	}
}

// codex-start tries a claim again that another program holds up for a moment (a scanner on Windows), and gives up on a
// file that is gone.
func TestCodexStartClaimWaitsForABusyFile(t *testing.T) {
	busy := errors.New("the file is in use")
	oldRename, oldRetry := claimRename, claimRetryable
	t.Cleanup(func() { claimRename, claimRetryable = oldRename, oldRetry })
	tries := 0
	claimRename = func(from, to string) error {
		if tries++; tries < 3 {
			return busy
		}
		return os.Rename(from, to)
	}
	claimRetryable = func(err error) bool { return errors.Is(err, busy) }
	file := filepath.Join(t.TempDir(), "start.json")
	if err := os.WriteFile(file, []byte(`{"prompt":"hi"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ClaimCodexStartFile(file); err != nil || !strings.Contains(string(b), "hi") || tries != 3 {
		t.Fatalf("claimed %q, %v after %d tries", b, err, tries)
	}
	if _, err := ClaimCodexStartFile(file); err == nil {
		t.Fatal("claimed a file that is gone")
	}
}
