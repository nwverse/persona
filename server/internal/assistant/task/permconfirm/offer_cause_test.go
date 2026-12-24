package permconfirm_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A decision card's offer that cannot be verified names why, so the card can say what to do; naming it opens nothing:
// the offer still takes no mode. An offer blocked for another reason, or none, names no cause.
func TestExecutionOfferSaysWhyItIsUnverified(t *testing.T) {
	offer := func(p assistantwire.TaskPermissionPreview) *assistantwire.TodoExecutionPermission {
		return permconfirm.BuildExecutionOffer(p, "s1", time.Time{}, "")
	}
	for _, tc := range []struct {
		name  string
		in    assistantwire.TaskPermissionPreview
		cause string
		modes int
	}{
		{"nothing proves the agent", assistantwire.TaskPermissionPreview{Reason: "unverified", UnverifiedCause: permconfirm.CauseAgentUnknown, Requested: proto.ModeBypass}, permconfirm.CauseAgentUnknown, 0},
		{"the computer is away", assistantwire.TaskPermissionPreview{Reason: "unverified", UnverifiedCause: permconfirm.CauseComputerOffline}, permconfirm.CauseComputerOffline, 0},
		{"nothing said", assistantwire.TaskPermissionPreview{Reason: "unverified"}, permconfirm.CauseTargetUnresolved, 0},
		{"the agent's own settings", assistantwire.TaskPermissionPreview{Source: "native"}, permconfirm.CauseAgentSettings, 0},
		{"the agent's own settings, unproven", assistantwire.TaskPermissionPreview{Source: "native", UnverifiedCause: permconfirm.CauseAgentUnknown}, permconfirm.CauseAgentUnknown, 0},
		{"read-only", assistantwire.TaskPermissionPreview{Effective: proto.ModePlan, Reason: "readonly"}, "", 0},
		{"verified", assistantwire.TaskPermissionPreview{Effective: proto.ModeBypass, AllowedModes: []string{proto.ModeDefault, proto.ModeBypass}}, "", 2},
	} {
		if got := offer(tc.in); got.UnverifiedCause != tc.cause || len(got.AllowedModes) != tc.modes {
			t.Errorf("%s: offer %+v, want cause %q and %d modes", tc.name, got, tc.cause, tc.modes)
		}
	}
}

// A launcher whose agent nothing proves, on a task nobody gave a permission: the plan card starts it on the agent's own
// settings, and the preview keeps why a decision card cannot grant it a mode.
func TestUnprovenAgentOnItsOwnSettingsKeepsTheCause(t *testing.T) {
	var p assistantwire.TaskPermissionPreview
	permconfirm.EvaluateResolvedPermission(&p, "box", proto.EngineHerdr, assistantwire.ResolvedLaunchWire{LegacyLauncher: "cc-wrap"},
		models.StartAgent{Agent: "claude", Source: "zshrc"}, false, false, false, "", "", "", "", "", "", nil,
		func() string { return proto.ModeDefault }, func() bool { return true })
	if !permconfirm.IsNativeConfirmation(p) || p.UnverifiedCause != permconfirm.CauseAgentUnknown {
		t.Fatalf("preview = %+v, want the agent's own settings with cause %s", p, permconfirm.CauseAgentUnknown)
	}
}
