package agy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestAgyHooksDefaultDirOmitsHomeFlag(t *testing.T) {
	cmd := HookCommand("linux", "/bin/personad", "", "/h", "Stop")
	if cmd != "/bin/personad hook --agy Stop" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestAgyHookCommandQuoting(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	for _, tc := range []struct {
		name, goos, bin, dir, home, event, want string
	}{
		{
			"windows quotes the binary", "windows",
			`C:\Program Files\Persona\bin\persona-node.exe`, "", `C:\Users\Test User`, "Stop",
			`"C:\Program Files\Persona\bin\persona-node.exe" hook --agy Stop`,
		},
		{
			"windows quotes a home directory with spaces", "windows",
			`C:\Program Files\Persona\bin\persona-node.exe`, `D:\Persona Data\node`, `C:\Users\Test User`, "PostToolUse",
			`"C:\Program Files\Persona\bin\persona-node.exe" hook --persona-home "D:\Persona Data\node" --agy PostToolUse`,
		},
		{
			"linux keeps POSIX quoting", "linux",
			"/opt/my tools/personad", "/data/persona", "/home/u", "Stop",
			`'/opt/my tools/personad' hook --persona-home /data/persona --agy Stop`,
		},
		{
			"darwin keeps POSIX quoting", "darwin",
			"/opt/my tools/personad", "/Users/u/Persona Data", "/Users/u", "SessionStart",
			`'/opt/my tools/personad' hook --persona-home '/Users/u/Persona Data' --agy SessionStart`,
		},
	} {
		if got := HookCommand(tc.goos, tc.bin, tc.dir, tc.home, tc.event); got != tc.want {
			t.Errorf("%s: command = %q, want %q", tc.name, got, tc.want)
		}
	}
	// A directory equal to the platform's default data directory omits --persona-home on Windows too.
	home := `C:\Users\Test User`
	got := HookCommand("windows", `C:\bin\persona-node.exe`, identity.DataDir(home), home, "Stop")
	if want := `"C:\bin\persona-node.exe" hook --agy Stop`; got != want {
		t.Errorf("default directory: command = %q, want %q", got, want)
	}
}
