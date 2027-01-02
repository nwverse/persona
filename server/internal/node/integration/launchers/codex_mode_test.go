package launchers

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModeFromCodex(t *testing.T) {
	for _, mode := range []string{"default", "auto", "plan", proto.ModeBypass} {
		a, s := codex.ThreadPolicy(mode)
		if got := modelpool.ModeFromCodex(a, s); got != mode {
			t.Errorf("%s → (%s, %s) → %s", mode, a, s, got)
		}
	}
	for sandbox, want := range map[string]string{"danger-full-access": proto.ModeBypass, "read-only": proto.ModePlan} {
		if got := modelpool.ModeFromCodex("untrusted", sandbox); got != want {
			t.Errorf("historical %s read as %q, want %q", sandbox, got, want)
		}
	}
}
