package models

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestModelPurposeLaunch(t *testing.T) {
	for _, tc := range []struct {
		id, parent, want string
	}{
		{"assistant", "", "headless"},
		{"schedule", "assistant", "headless"},
		{"task.example", "assistant", "headless"},
		{"agent.new", "", "engine"},
		{"inbox.agent", "agent.new", "headless"},
		{"lark.agent", "agent.new", "headless"},
		{purposeMeetingRoom, "assistant", "headless"},
		{"child", "assistant", "headless"},
		{"child", "agent.new", "engine"},
		{"unknown", "", ""},
		{"kb", "", ""},
		{"inbox.triage", "", ""},
		{"agent.delegate", "", ""},
		{"plugin.voice", "", ""},
		{"extension.example", "kb", ""},
		{purposeMeetingMinutes, "kb", ""},
	} {
		for _, kind := range []string{"launcher", "api", "plugin", ""} {
			p := models.ModelPurpose{ID: tc.id, Parent: tc.parent, Kind: kind}
			want := tc.want
			if kind != "launcher" {
				want = ""
			}
			if got := p.LaunchForm(); got != want {
				t.Errorf("%s (%s, parent %s): launch %q, want %q", tc.id, kind, tc.parent, got, want)
			}
		}
	}
}

func TestApplyModelOverwritesCallerLaunchWithoutChangingPicks(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	for id, want := range map[string]string{"assistant": "headless", "schedule": "headless", "inbox.agent": "headless", "agent.new": "engine", "lark.agent": "headless"} {
		params := map[string]any{"launch": "caller", "launcher": "picked", "model": "picked-model", "effort": "high"}
		if err := s.models().ApplyModel(ctx, id, params); err != nil {
			t.Fatal(err)
		}
		if params["launch"] != want || params["launcher"] != "picked" || params["model"] != "picked-model" || params["effort"] != "high" {
			t.Fatalf("%s: %v", id, params)
		}
	}
	f.voice = []assistantwire.VoicePlugin{{ID: "voice", Name: "Voice", Default: "v1", Models: []models.ModelChoice{{ID: "v1"}}}}
	setModel(t, s, "plugin.voice", ModelBinding{Model: "v1"})
	params := map[string]any{"launch": "engine"}
	if err := s.models().ApplyModel(ctx, "plugin.voice", params); err != nil || params["launch"] != "" || params["model"] != "v1" {
		t.Fatalf("plugin took caller launch: %v %v", params, err)
	}
}
