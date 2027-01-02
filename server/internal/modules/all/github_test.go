package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
)

// The GitHub module metadata follows the build tags while the retired bundled
// standard program is no longer registered. Run with -tags
// persona_without_github or persona_core_only as well (scripts/ci/server.sh).
func TestGitHubFollowsTheBuildTags(t *testing.T) {
	if _, compiled := builtinext.LookupProgram("github"); compiled {
		t.Fatal("retired bundled github program must not be registered")
	}
	got := false
	for _, m := range Builtin() {
		if m.Info().ID == "github" {
			got = true
			break
		}
	}
	if want := slices.Contains(wantModules, "github"); got != want {
		t.Fatalf("github metadata provided: %v, want %v for this build's tags", got, want)
	}
}
