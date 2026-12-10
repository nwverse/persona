package models

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A managed Claude provider is a substitute of the same kind; one whose list is known and lacks the model runs its own
// default, and the note says the model was dropped (a list that can't be read counts as having it, launcherHasModel).
func TestMainChatFallbackToAManagedLauncherDropsAModelItLacks(t *testing.T) {
	ctx := context.Background()
	s, f := kindFixture(t)
	fastLauncherRecovery(t)
	f.hello.Models.LauncherRecovery = map[string]LauncherRecovery{"server": {WaitSeconds: 1, Fallbacks: map[string][]string{"wrap": {"gw"}}}}
	f.devices[0].ClaudeVersion = ""
	f.launcherList = []proto.Launcher{{Name: "cx", Agent: "codex"}}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw", BaseURL: "https://gw.example", Model: "m1"}})
	f.agentModels["gw"] = []proto.AgentModel{{ID: "m1"}} // its list is known, without the model
	params := map[string]any{"launcher": "wrap", "model": "claude-opus-5-5"}
	note, err := s.models().FinishMainChatModel(ctx, "server", "assistant", params, false)
	if err != nil || params["launcher"] != "gw" || params["model"] == "claude-opus-5-5" ||
		note != i18n.T(s.lang(ctx), "assistant-start.launcher_swapped_model", i18n.Args{"launcher": "wrap", "machine": "box", "to": "gw", "model": "claude-opus-5-5"}) {
		t.Fatalf("%v %q %v", params, note, err)
	}
}

// A new Agent's default launcher that is hidden still starts (#4659): hiding takes it out of the pickers only.
func TestAgentStartKeepsAHiddenDefault(t *testing.T) {
	ctx := context.Background()
	s, _ := launcherFitHub(t)
	if err := s.models().PutSetting(ctx, models.LaunchersHiddenKey, []string{"gateway"}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"launcher": "gateway"}
	note, _, err := s.models().FitLauncher(ctx, Device{ID: "box", Name: "box", ClaudeVersion: "2.1.0"}, models.StartPick{}, params)
	if err != nil || note != "" || params["launcher"] != "gateway" {
		t.Fatalf("hidden default: %v %q %v", params, note, err)
	}
}
