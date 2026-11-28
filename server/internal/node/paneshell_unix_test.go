//go:build !windows

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// A classic herdr pane reads its start line with the shell herdr actually opened, not the node's login shell.
// The host's own answer wins; otherwise the foreground shell wins over default_shell, which wins over the login shell.
func TestHerdrFreshPaneShellOnUnix(t *testing.T) {
	const (
		bash = "/bin/bash"
		fish = "/usr/bin/fish"
		zsh  = "/bin/zsh"
	)
	for _, tc := range []struct {
		name        string
		kind        string
		hostShell   string
		configShell string
		foreground  any
		want        []string
	}{
		{name: "foreground fish with bash login", kind: host.Herdr, foreground: foreground([2]string{"fish", fish}), want: []string{fish}},
		{name: "configured fish without a foreground answer", kind: host.Herdr, configShell: fish,
			foreground: herdrFail{Code: "internal", Message: "process lookup failed"}, want: []string{fish}},
		{name: "innermost foreground shell", kind: host.Herdr, configShell: fish,
			foreground: foreground([2]string{"fish", fish}, [2]string{"zsh", zsh}), want: []string{zsh}},
		{name: "non-shell foreground uses config", kind: host.Herdr, configShell: fish,
			foreground: foreground([2]string{"fish", fish}, [2]string{"node", "node"}), want: []string{fish}},
		{name: "host answer wins", kind: host.Herdr, hostShell: zsh, configShell: fish,
			foreground: foreground([2]string{"fish", fish}), want: []string{zsh}},
		{name: "login shell remains the last fallback", kind: host.Herdr,
			foreground: herdrFail{Code: "internal", Message: "process lookup failed"}, want: []string{bash}},
		{name: "nonclassic pane keeps the old fallback", kind: host.Orca, configShell: fish, want: []string{bash}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPaneShell(t, bash)
			n, f, home := herdrNode(t)
			if tc.configShell != "" {
				writeFile(t, filepath.Join(home, ".config", "herdr", "config.toml"),
					"[terminal]\ndefault_shell = "+strconvQuote(tc.configShell)+"\n")
			}
			if tc.foreground != nil {
				f.reply("pane.process_info", tc.foreground)
			}
			kind := tc.kind
			if kind == "" {
				kind = host.Herdr
			}
			created := &host.Created{Pane: host.PaneRef{Kind: kind, ID: "w1:p2"}, Shell: tc.hostShell}
			got := n.startPaneShells(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), created)
			if !slices.Equal(got, tc.want) {
				t.Errorf("pane shells = %q, want %q (login shell %q)", got, tc.want, bash)
			}
		})
	}
}

// Drive the same resolved shell list through agentCommand and typeStart as a Claude start does, then let real fish
// read the generated file. Before the fix a bash login selected `.` and an unset prefix, so fish never ran claude.
func TestHerdrFishPaneStartFile(t *testing.T) {
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish is not installed")
	}
	withPaneShell(t, "/bin/bash")
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(home, ".config", "herdr", "config.toml"), "[terminal]\ndefault_shell = "+strconvQuote(fish)+"\n")
	f.reply("pane.process_info", foreground([2]string{"fish", fish}))
	fakeProgram(t, filepath.Join(home, "bin", "claude"), `printf '%s' "${PERSONA_HOME-unset}" >"$HOME/claude-env"`)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	created := &host.Created{Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p2"}, SlotID: "w1:t2", SpaceID: "w1"}
	ctx := context.Background()
	shells := n.startPaneShells(ctx, launch, created)
	if !slices.Equal(shells, []string{fish}) {
		t.Errorf("pane shells = %q, want fish %q", shells, fish)
	}
	line := n.claudeCommandLine(claudeLaunch{Launcher: "claude"}, "--session-id "+startID, shellQuote)
	cmd := n.agentStartCommand(withHerdrAgent(typedHerdrAgent(launch, "claude", shells...), line), shellQuote, shells...)
	if strings.Contains(cmd, "unset ") {
		t.Errorf("fish start command contains bash-only unset: %q", cmd)
	}
	typed, err := n.typeStart(ctx, launch, created, "w1", startID, cmd, shells...)
	if err != nil {
		t.Fatal(err)
	}
	defer typed.done()
	if typed.path == "" {
		t.Fatal("the start did not use a start file")
	}
	if !strings.HasPrefix(typed.line, "source ") {
		t.Errorf("fish typed line = %q, want source", typed.line)
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	command := exec.CommandContext(runCtx, fish, "-ic", typed.line)
	command.Env = []string{
		"HOME=" + home,
		"SHELL=/bin/bash",
		"PATH=" + filepath.Join(home, "bin") + ":/usr/bin:/bin",
	}
	out, runErr := command.CombinedOutput()
	cancel()
	if runErr != nil {
		t.Errorf("fish could not run the start file: %v\n%s", runErr, out)
	}
	if got, err := os.ReadFile(filepath.Join(home, "claude-env")); err != nil {
		t.Errorf("claude did not run: %v", err)
	} else if string(got) != n.dir {
		t.Errorf("claude PERSONA_HOME = %q, want %q", got, n.dir)
	}
}
