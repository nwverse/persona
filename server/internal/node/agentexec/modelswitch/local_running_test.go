package modelswitch_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// An Agent started by the shell launcher of the name carries no stamp. What its script exported is no sign that the
// registration of a local launcher changed it: the hub holds no gateway or key to compare with (#4406).
func TestLocalLauncherLeavesAnUnstampedProcessRunning(t *testing.T) {
	env := map[string]string{"ANTHROPIC_BASE_URL": "https://script-gateway.example.com", "ANTHROPIC_AUTH_TOKEN": "script-fixture"}
	l := proto.ManagedLauncher{Name: "mycc", Agent: "claude", Local: true, Env: "MYCC_OPTION=1"}
	if modelswitch.LegacyManagedConfigDiffers(env, l) {
		t.Fatal("a local launcher's process was taken for one with other settings")
	}
	l.Local, l.BaseURL = false, "https://gateway.example.com"
	if !modelswitch.LegacyManagedConfigDiffers(env, l) {
		t.Fatal("a gateway launcher's process on another gateway was kept")
	}
}

// A local launcher's script may set a config directory the node cannot see: none registered is a directory that cannot
// be told, so no switch or message is refused for it.
func TestLocalLauncherConfigDirectoryIsUnknownUnlessRegistered(t *testing.T) {
	in := modelswitch.ClaudeDirInput{Home: "/home/someone", Managed: true, Local: true,
		LoginShell: func() (string, bool) { return "/from-shell", true }}
	if dir, known := modelswitch.ResolveClaudeConfigDir(in); known || dir != "" {
		t.Fatalf("dir = %q, known %v, want unknown", dir, known)
	}
	in.ManagedConfigDir, in.ManagedConfigSet = "/registered", true
	if dir, known := modelswitch.ResolveClaudeConfigDir(in); !known || dir != "/registered" {
		t.Fatalf("dir = %q, known %v, want the registered one", dir, known)
	}
}
