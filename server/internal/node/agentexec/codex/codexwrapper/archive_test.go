package codexwrapper

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const remoteRaw = "11111111-2222-3333-4444-555555555555"

// The command runs `<launcher words> archive <thread>`: an alias's words go before the subcommand.
func TestCodexSubcommandShellBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	for _, tt := range []struct {
		name, rc, launcher string
		flags              []string
	}{
		{name: "plain", launcher: "codex"},
		{name: "launcher alias", rc: "alias cx='command codex -c model=\"x y\"'\n", launcher: "cx", flags: []string{"-c", "model=x y"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(tt.rc), 0o600); err != nil {
				t.Fatal(err)
			}
			// The arguments go to a file: an interactive bash may print a notice of its own on stdout (Ubuntu's
			// system-wide bashrc does for a sudo user, #1109).
			args := filepath.Join(home, "args")
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf '%s\\0' \"$@\" > \"$HOME/args\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-ic", CodexSubcommandShell(tt.launcher, "archive"), "persona", remoteRaw)
			cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			out, err := os.ReadFile(args)
			if err != nil {
				t.Fatal(err)
			}
			want := append(append([]string{}, tt.flags...), "archive", remoteRaw)
			if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); !reflect.DeepEqual(got, want) {
				t.Fatalf("arguments = %q, want %q", got, want)
			}
		})
	}
}
