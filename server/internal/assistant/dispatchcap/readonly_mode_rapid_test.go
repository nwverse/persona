package dispatchcap_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/proto"
)

type launcher bool

func (l launcher) AllowAll() bool                     { return bool(l) }
func (l launcher) AllowAllOver(string) bool           { return bool(l) }
func (l launcher) SupportsPermissionMode(string) bool { return true }

// Prompt-constrained read-only runs under the launcher's normal permission mode (bypassPermissions for allow-all
// launchers, default otherwise) without forcing plan mode.
func TestRapidPromptOnlyReadonlyMode(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fit, role := launcher(rapid.Bool().Draw(rt, "allow all")), rapid.Bool().Draw(rt, "read-only role")
		got := dispatchcap.PromptOnlyReadonlyMode(fit, role)
		want := proto.ModeDefault
		if fit.AllowAll() {
			want = proto.ModeBypass
		}
		if got != want {
			rt.Fatalf("PromptOnlyReadonlyMode(allowAll=%t, role=%t) = %q, want %q", fit.AllowAll(), role, got, want)
		}
	})
}
