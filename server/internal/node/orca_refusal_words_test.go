package node

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
)

// The refusals on the Orca paths carry a code and the data the hub words them by in the reader's language (apierr,
// #17057), and keep the words and the error matching they had: an older hub, the logs and the node's own checks see
// what they saw before.

func TestUnsupportedIsCodedForTheHub(t *testing.T) {
	err := termhost.Unsupported(&bareHost{kind: host.Orca})
	if !errors.Is(err, host.ErrUnsupported) || err.Error() != "unsupported: orca cannot do this" {
		t.Fatalf("unsupported = %v", err)
	}
	code, data := refusalOf(t, err)
	if code != "unsupported" || data["reason"] != "engine_unsupported" || data["engine"] != host.Orca || data["delivered"] != nil {
		t.Fatalf("unsupported = %s %v", code, data)
	}
}

func TestOrcaPathRefusalsCarryTheirReason(t *testing.T) {
	for _, tc := range []struct {
		err          error
		code, reason string
		words        string
	}{
		{termflow.NoEngineRefusal(), engineMissing, engineNone, i18n.T(i18n.Default, "rpc-errors.engine_none")},
		{orca.TerminalChangedRefusal(), "agent_busy", "terminal_changed", i18n.T(i18n.En, "rpc-errors.agent_busy_terminal_changed")},
		{termflow.ShellOnlyRefusal(), termflow.NotRunning, termflow.NotRunningAgentExited, i18n.T(i18n.Default, "rpc-errors.not_running_agent_exited")},
		{termflow.UnreadBoxRefusal(), termflow.NotDelivered, "screen_unreadable", i18n.T(i18n.Default, "rpc-errors.not_delivered_screen_unreadable")},
		{launchPreferencesRefusal("quoting"), "codex_launch_preferences", "quoting", i18n.T(i18n.En, "rpc-errors.codex_launch_preferences_quoting")},
	} {
		code, data := refusalOf(t, tc.err)
		if code != tc.code || data["reason"] != tc.reason || data["delivered"] != sessionexec.DeliveredNone || tc.err.Error() != tc.words {
			t.Errorf("%s/%s: %s %v %q", tc.code, tc.reason, code, data, tc.err)
		}
	}
}
