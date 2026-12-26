package modelswitch

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The node writes a managed launcher's three settings files (the start's "<launcher>-settings.json", the sign-in
// check's "-auth-settings.json" and the hooks-as-plugin start's "-env-settings.json") from one call, providerEnv(l, "",
// "", false) through node managedSettingsEnv, so they agree whenever the launcher the hub gave agrees with itself. The
// env's ANTHROPIC_BASE_URL wins over base_url: a launcher with a public base_url and a loopback env address ran every
// file against the loopback one (#36162), which is why the manager puts one address in both for each computer
// (assistant/models/models_launchers_baseurl.go).
func TestProviderEnvBaseURLFollowsTheDeliveredLauncher(t *testing.T) {
	const public, loopback = "https://gw.example.com", "http://127.0.0.1:8088"
	for _, c := range []struct {
		name string
		l    proto.ManagedLauncher
		want string
	}{
		{"base only", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1"}, public},
		{"base and env agree", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1", Env: "ANTHROPIC_BASE_URL=" + public}, public},
		{"the env's address wins", proto.ManagedLauncher{Name: "gate", BaseURL: public, Model: "m1", Env: "ANTHROPIC_BASE_URL=" + loopback}, loopback},
	} {
		if got := providerEnv(c.l, "", "", false)["ANTHROPIC_BASE_URL"]; got != c.want {
			t.Fatalf("%s: ANTHROPIC_BASE_URL %q, want %q", c.name, got, c.want)
		}
	}
}

// A Messages-API provider stored with a trailing /v1 before the hub dropped it
// on saving (#4886) still produces the bare base URL in providerEnv for both
// agent starts and the main conversation. Sunk from internal/node/launcherenv_test.go (W13-2H).
func TestProviderEnvDropsTrailingV1FromMessagesBases(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		l    proto.ManagedLauncher
		want string
	}{
		{proto.ManagedLauncher{Name: "a", BaseURL: "https://gw.example.com/v1", APIKey: "sk-test-1"}, "https://gw.example.com"},
		{proto.ManagedLauncher{Name: "a", BaseURL: "https://gw.example.com/team/v1", Model: "m1"}, "https://gw.example.com/team"},
		{proto.ManagedLauncher{Name: "a", Kind: "api", API: "messages", BaseURL: "https://gw.example.com/v1"}, "https://gw.example.com"},
		{proto.ManagedLauncher{Name: "a", Agent: "omp", BaseURL: "https://gw.example.com/v1"}, "https://gw.example.com"},
	} {
		for _, main := range []bool{false, true} {
			if got := providerEnv(c.l, "", "", main)["ANTHROPIC_BASE_URL"]; got != c.want {
				t.Errorf("main=%v %+v: ANTHROPIC_BASE_URL=%q, want %q", main, c.l, got, c.want)
			}
		}
	}
}
