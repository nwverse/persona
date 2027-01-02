package launchers

// Migrated from server/internal/node/agy_models_test.go (c3c-agy2 owner move).
// ManagedLaunchArgv is owned by node/machineops/launchers; the table and
// expected argv values are preserved verbatim.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyManagedDiscoveryUsesModelsSubcommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		env  []string
		want []string
	}{
		{"native", []string{"--model", "fixed"}, nil, []string{"agy", "models"}},
		{"Gemini API key", []string{"--model", "fixed", "--log-level", "debug"}, []string{"GEMINI_API_KEY=fixture"},
			[]string{"agy", "--log-level", "debug", "--settings", `{"modelProvider":"gemini"}`, "models"}},
		{"explicit provider settings", []string{"--model=fixed", `--settings={"modelProvider":"oauth"}`}, []string{"GEMINI_API_KEY=fixture"},
			[]string{"agy", `--settings={"modelProvider":"oauth"}`, "models"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ManagedLaunchArgv("agy", []string{"models"}, tc.args, proto.CodexProviderOptions{}, "configured", tc.env, "")
			if !slices.Equal(got, tc.want) {
				t.Fatalf("managed discovery argv = %q, want %q", got, tc.want)
			}
		})
	}
}
