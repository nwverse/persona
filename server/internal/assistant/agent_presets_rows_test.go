//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The refusals are agent_start's own coded errors. A launcher the caller names that is not the tier's takes nothing
// from it and is not checked here; the tier's launcher is, and an agent that takes no effort drops the tier's.
func TestAgentStartTierResolvesAsAgentStart(t *testing.T) {
	s, h, _, _ := presetsA2AFixture(t)
	ctx := t.Context()
	h.mu.Lock()
	h.zshrc["box"] = append(h.zshrc["box"], proto.Launcher{Name: "worker", Source: "zshrc", Agent: "pi"})
	h.mu.Unlock()
	saveTiers(t, s, map[string]models.ModelTier{
		"review": {Launcher: "gateway", Model: "gw-big", Effort: "max", Speed: "fast", PermissionMode: "bypassPermissions"},
		"light":  {Launcher: "worker", Effort: "high"},
	})
	box, ok := s.machineByName(ctx, "box")
	if !ok {
		t.Fatal("no box")
	}
	resolveTier := func(tier, launcher string) (assistantwire.ResolvedLaunchWire, error) {
		r, _, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
			Draft: assistantwire.LaunchDraftInput{Machine: box.ID, Preset: tier, Launcher: launcher, Capability: "full"}, DraftFn: launchadapt.DraftFromA2ASend,
			Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}, IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true,
		})
		return r, err
	}
	var m *i18n.Message
	if _, err := resolveTier("nope", ""); !errors.As(err, &m) || m.Key != "assistant-model_profiles.err_tier_not_found" {
		t.Fatalf("an unknown tier: %v", err)
	}
	if r, err := resolveTier(" review ", ""); err != nil || r.LegacyLauncher != "gateway" || r.Model != "gw-big" || r.Effort != "max" || r.Speed != "fast" {
		t.Fatalf("review on box: %+v %v", r, err)
	}
	if r, err := resolveTier("review", "codex"); err != nil || r.LegacyLauncher != "codex" || r.Preset != "" {
		t.Fatalf("a launcher of the caller's own took from the tier: %+v %v", r, err)
	}
	if r, err := resolveTier("light", ""); err != nil || r.LegacyLauncher != "worker" || r.Effort != "" {
		t.Fatalf("an agent that takes no effort: %+v %v", r, err)
	}
	h.mu.Lock()
	h.zshrc["box"] = []proto.Launcher{{Name: "other", Source: "zshrc"}}
	h.mu.Unlock()
	s.models().InvalidateLauncherListCache("box")
	if _, err := resolveTier("review", "gateway"); err == nil {
		t.Fatal("a tier whose launcher box lacks was accepted")
	}
}

// A pre-resolution row can be read and deduplicated, but has no grant to execute.
func TestA2ALaunchWithoutResolvedAuthorityStops(t *testing.T) {
	s, h, st, parent := presetsA2AFixture(t)
	ctx := t.Context()
	body := `{"wake":true,"events":[{"seq":1,"message_id":"old-1","kind":"message","text":"Inspect the build.","state":"submitted",` +
		`"at":"2026-11-20T00:00:00Z","delivery":"queued"}],"launch":{"cwd":"/code/app","launcher":"codex","pending":true,"subagent":true}}`
	if _, err := st.A2ACreate(ctx, db.A2ARow{ID: "t-old", Owner: parent.Owner, Request: "old-1", Context: "c-old",
		TargetMachine: "box", TargetSession: newStartSessionID(), SourceMachine: parent.Ref.Machine, SourceSession: parent.Ref.Session,
		State: "submitted", Body: json.RawMessage(body)}); err != nil {
		t.Fatal(err)
	}
	task, err := a2ahop.DecodeA2A(st.A2AGet(ctx, "t-old"))
	if err != nil || task == nil || task.Launch == nil || task.Launch.Launcher != "codex" || task.Launch.Tier != "" || task.Launch.Resolved != nil {
		t.Fatalf("an old launch row: %+v %v", task, err)
	}
	raw, err := json.Marshal(task.TaskBody)
	if err != nil || strings.Contains(string(raw), `"tier"`) || strings.Contains(string(raw), `"run"`) {
		t.Fatalf("a launch without a tier is written differently: %s %v", raw, err)
	}
	retry := presetsCall(ctx, s, parent, "a2a_send", `{"machine_id":"box","cwd":"/code/app","launcher":"codex","message_id":"old-1","text":"Inspect the build."}`)
	if id := presetsTaskID(t, retry); id != "t-old" {
		t.Fatalf("the old launch's retry made task %s", id)
	}
	processMemA2A(t, s, st, s.a2aHop.A2AConfig(ctx), "t-old")
	waitFor(t, "refused old launch", func() bool {
		task, _ = a2ahop.DecodeA2A(st.A2AGet(ctx, "t-old"))
		return task != nil && !task.Launch.Pending
	})
	if len(h.started()) != 0 || task.State != "failed" || !strings.Contains(failedWith(task), "original admitted launch") || !strings.Contains(failedWith(task), "new message ID") {
		t.Fatalf("unresolved launch started or gave no reason: %v %s", h.started(), failedWith(task))
	}
}
