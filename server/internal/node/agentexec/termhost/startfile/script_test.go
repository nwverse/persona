package startfile

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
)

// The file itself carries the prelude ahead of the command it removes itself for, and the command runs after both.
func TestStartScriptPreludeComesFirst(t *testing.T) {
	got := StartScript("/d/agent-start-1.sh", "claude", "status job-control full\n")
	want := "status job-control full\ncommand rm -f -- /d/agent-start-1.sh\nclaude\n"
	if got != want {
		t.Fatalf("startScript = %q, want %q", got, want)
	}
	if got := StartScript("/d/agent-start-1.sh", "claude", ""); got != "command rm -f -- /d/agent-start-1.sh\nclaude\n" {
		t.Fatalf("startScript without a prelude = %q", got)
	}
}

// A fish pane of herdr-core gets the job-control line its start file needs: sourced files are read
// non-interactively, where fish's default keeps the agent in the shell's process group and herdr-core then names the
// shell as the foreground program. Every other shell, and every other host, keeps the start file as it was.
func TestStartFilePreludeForFishOnHerdrCore(t *testing.T) {
	fish := []string{"/usr/local/bin/fish"}
	bash := []string{"/bin/bash"}
	cases := []struct {
		name   string
		launch host.Launcher
		shells []string
		want   string
	}{
		{"herdr-core fish", &termherdr.CoreHost{}, fish, "status job-control full\n"},
		{"herdr-core fish -l", &termherdr.CoreHost{}, []string{"/usr/local/bin/fish", "-l"}, "status job-control full\n"},
		{"herdr-core bash", &termherdr.CoreHost{}, bash, ""},
		{"herdr-core no shell", &termherdr.CoreHost{}, nil, ""},
		{"herdr fish", &classic.Host{}, fish, ""},
		{"orca fish", &orcahost.Host{}, fish, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := New(tc.launch, "", nil, true).Prelude(tc.shells...); got != tc.want {
				t.Fatalf("startPrelude = %q, want %q", got, tc.want)
			}
		})
	}
}
