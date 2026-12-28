package models

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeCodexPersistent(t *testing.T) {
	c, _ := newRoleLaunchComponent(t)
	ctx := t.Context()
	const mode = "persistent"
	levels := []string{"medium", "ultra", mode}
	c.models.Rows = map[string][]proto.AgentModel{
		"box\x00codex":  {{ID: "long-work", Efforts: levels, DefaultEffort: "medium"}, {ID: "standard", Efforts: []string{"medium", "ultra"}}, {ID: "no-levels"}},
		"box\x00claude": {{ID: "other", Efforts: []string{"medium", "max"}}},
	}
	now := time.Now()
	c.models.RowsAt = map[string]time.Time{"box\x00codex": now, "box\x00claude": now}
	if !ValidPickEffort(mode) {
		t.Error("chat pick dropped persistent")
	}
	var seen bool
	for _, mc := range c.LaunchCatalog(ctx, "box") {
		for _, rt := range mc.Runtimes {
			for _, ch := range rt.Channels {
				for _, m := range ch.Models {
					want := ch.Channel == "native:codex" && m.Canonical == "long-work"
					if want {
						seen = true
						if !slices.Equal(m.Efforts, levels) || m.DefaultEffort != "medium" {
							t.Errorf("catalog = %+v", m)
						}
					}
					if slices.Contains(m.Efforts, mode) != want {
						t.Errorf("unexpected efforts on %s: %v", m.Canonical, m.Efforts)
					}
				}
			}
		}
	}
	if !seen {
		t.Error("missing native model")
	}
	decl := c.ExecDecl(ctx)
	for _, tc := range []struct {
		family, model string
		allowed       bool
	}{
		{"codex", "long-work", true},
		{"codex", "standard", false},
		{"codex", "no-levels", false},
		{"codex", "unlisted", false},
		{"claude", "other", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			spec := proto.ExecutionSpec{Runtime: tc.family, Channel: proto.NativeChannel(tc.family), Model: tc.model, Effort: mode}
			v := decl.Judge(spec, "box")
			if v.Blocked() == tc.allowed || tc.allowed && v.WireEffort != mode {
				t.Errorf("verdict: %+v", v)
			}
			if tc.allowed {
				out, ok := decl.ExecTurnOn(spec, "box")
				if !ok || out.Turn.WireEffort != mode || out.Turn.WireModel != tc.model {
					t.Errorf("wire: %+v", out)
				}
			}
			draft := assistantwire.LaunchDraftInput{Machine: "box", Launcher: tc.family, Model: tc.model, Effort: mode}
			resolved, _, err := c.ResolveLaunch(ctx, LaunchResolveReq{Draft: draft, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true})
			if tc.allowed && (err != nil || resolved.WireEffort != mode) || !tc.allowed && err == nil {
				t.Errorf("launch effort=%q err=%v", resolved.WireEffort, err)
			}
		})
	}
}

func TestNativeCodexPersistentOptions(t *testing.T) {
	c, h := newGatewaySyncTest(t, nil)
	h.agent = "codex"
	h.agentModels = []proto.AgentModel{
		{ID: "long-work", Name: "Long work", Efforts: []string{"medium", "ultra", "persistent", "unknown"}},
		{ID: "standard", Name: "Standard", Efforts: []string{"medium", "ultra"}},
	}
	res, err := c.AskLauncherModels(t.Context(), "devbox", "codex", true)
	if err != nil {
		t.Fatal(err)
	}
	want := []proto.ModelEffortOption{{ID: "medium"}, {ID: "ultra"}, {ID: "persistent"}}
	if len(res.Models) != 2 || !slices.Equal(res.Models[0].EffortOptions, want) || len(res.Models[1].EffortOptions) != 0 {
		t.Fatalf("per-model options: %+v", res.Models)
	}
}

func TestNativeCodexPersistentPickRoundTrip(t *testing.T) {
	c, _ := newPickTestComponent(t)
	sess := proto.Session{MachineID: "box", SessionID: "chat", Launcher: "codex", Model: "long-work"}
	c.KeepStartPick(t.Context(), &sess, "codex", sess.Model, "persistent", "codex", "native:codex", false)
	pick, ok := c.ModelPickOf(t.Context(), sess.MachineID, sess.SessionID)
	if !ok || pick.Effort != "persistent" || pick.Channel != "native:codex" || pick.Model != sess.Model {
		t.Fatalf("stored pick %+v ok=%v", pick, ok)
	}
}
