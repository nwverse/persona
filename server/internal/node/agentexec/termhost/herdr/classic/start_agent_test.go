package classic

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOtherAgentStartCommand(t *testing.T) {
	const prompt = "a 'quoted' prompt; $(printf unexpected)"
	cmd := OtherAgentCommand("wrapper", "00000000-0000-4000-8000-000000000001", prompt, "/bin/sh")
	// Execute only a fake shell function: a first prompt must remain a single literal argument.
	out, err := exec.Command("sh", "-c", `wrapper() { printf '%s\n' "$#" "$@"; }; `+cmd).Output()
	if err != nil || string(out) != "3\nresume\n00000000-0000-4000-8000-000000000001\n"+prompt+"\n" {
		t.Fatalf("command arguments = %q (%v)", out, err)
	}
	if strings.Contains(cmd, "--session-id") || strings.Contains(cmd, "--settings") || strings.Contains(cmd, "--mcp-config") {
		t.Fatal("a non-Claude start must not receive Claude flags")
	}
}

// Typed into a shell without start files, ^U would erase the line and a CR would then run what follows it; a tab
// would complete the quoted word, close the quote and leave the rest to the shell.
func TestOtherAgentStartCommandHasNoControls(t *testing.T) {
	const prompt = "hi\x15touch pwned\r\x03\x1b[201~\t;touch pwned"
	cmd := OtherAgentCommand("wrapper", "00000000-0000-4000-8000-000000000001", prompt, "/bin/sh")
	if strings.ContainsFunc(cmd, sessionexec.PasteControl) || strings.Contains(cmd, "\t") {
		t.Fatalf("command %q keeps a control character or a tab", cmd)
	}
	out, err := exec.Command("sh", "-c", `wrapper() { printf '%s\n' "$#" "$@"; }; `+cmd).Output()
	if want := "3\nresume\n00000000-0000-4000-8000-000000000001\nhi<U+0015>touch pwned\r<U+0003><ESC>[201~ ;touch pwned\n"; err != nil || string(out) != want {
		t.Fatalf("command arguments = %q (%v), want %q", out, err, want)
	}
}

// A line break inside quotes continues the command in the sh family (fish too) but ends it in csh, quote open or not,
// and runs the next line on its own; a shell not known is taken for one like csh.
func TestOtherAgentStartCommandLineBreaks(t *testing.T) {
	const prompt = "one\ttwo\r\nthree\rfour\nfive"
	for _, tc := range []struct {
		shells []string
		want   string
	}{
		{[]string{"/bin/zsh"}, "traex 'one two\r\nthree\rfour\nfive'"},
		{[]string{"-fish"}, "traex 'one two\r\nthree\rfour\nfive'"},
		{[]string{hostproc.WindowsGitBashShell}, "traex 'one two\r\nthree\rfour\nfive'"},
		{[]string{hostproc.WindowsPowerShellPane}, "traex 'one two\r\nthree\rfour\nfive'"},
		{[]string{"/bin/tcsh"}, "traex 'one two three four five'"},
		{[]string{"/bin/zsh", "csh"}, "traex 'one two three four five'"},
		{nil, "traex 'one two three four five'"},
	} {
		if got := OtherAgentCommand(string(proto.DriverFamilyTraex), "", prompt, tc.shells...); got != tc.want {
			t.Errorf("%v: command %q, want %q", tc.shells, got, tc.want)
		}
	}
}

// startOtherAgent builds its command for the shell of the pane it made: a zsh pane sources it from a start file, and a
// tcsh pane (no `.`) gets it typed out with the first message on one line. The TRAE model/effort flags that used to be
// injected here are retired with the private launch path; the generic command still quotes the message per shell.
