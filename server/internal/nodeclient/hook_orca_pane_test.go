package nodeclient_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestHookPaneOrca(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"ORCA_PANE_KEY": "tab1:leaf1"}, "orca:tab1:leaf1"},
		{map[string]string{"ORCA_AGENT_PANE": "tab1:leaf1"}, "orca:tab1:leaf1"},
		{map[string]string{"HERDR_PANE_ID": "w1:p2", "ORCA_PANE_KEY": "tab1:leaf1"}, "w1:p2"},
		{map[string]string{"HC_TERMINAL_ID": "t7", "ORCA_PANE_KEY": "tab1:leaf1"}, "herdr-core:t7"},
	} {
		if got := nodeclient.HookPane(env(c.env)); got != c.want {
			t.Errorf("%v: HookPane = %q, want %q", c.env, got, c.want)
		}
	}
	if r := host.ParsePane("orca:tab1:leaf1"); r != (host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}) {
		t.Errorf("ParsePane = %+v", r)
	}
}
