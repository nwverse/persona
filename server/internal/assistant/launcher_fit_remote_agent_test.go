package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A launcher whose agy runs on remote agents (proto.Launcher.RemoteAgent) is never picked in place of another: it runs
// only when someone picks it.
func TestLauncherReplacementSkipsRemoteAgentLaunchers(t *testing.T) {
	remote := proto.Launcher{Name: "agy-remote-cli", Agent: "agy", Source: "zshrc", DisplayName: "Antigravity CLI (remote)", RemoteAgent: true}
	wrapper := proto.Launcher{Name: "agy-research", Agent: "agy", Source: "path", RemoteAgent: true}
	local := proto.Launcher{Name: "agy", Agent: "agy", Source: "zshrc", DisplayName: "Antigravity CLI"}
	if got := launcherInsteadForFamily(Device{}, []proto.Launcher{remote, wrapper, local}, "agy"); got != "agy" {
		t.Fatalf("replacement = %q, want the local agy", got)
	}
	if got := launcherInsteadForFamily(Device{}, []proto.Launcher{remote, wrapper}, "agy"); got != "claude" {
		t.Fatalf("replacement = %q, want no remote launcher", got)
	}
}
