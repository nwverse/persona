package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLauncherInstead(t *testing.T) {
	runtime := proto.Launcher{Name: "dsh", Source: "dsh"}
	codex := proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"}
	codexApp := proto.Launcher{Name: "codex-app", Agent: "codex", Source: "codex_app"}
	for _, c := range []struct {
		m    Device
		list []proto.Launcher
		want string
	}{
		{Device{ClaudeVersion: "2.1.0"}, []proto.Launcher{codex}, "claude"},
		{Device{}, []proto.Launcher{{Name: "claude", Source: "zshrc"}, codex}, "claude"},
		{Device{}, []proto.Launcher{runtime, codex}, "codex"}, // no Claude Code there: the first that takes a prompt
		{Device{}, []proto.Launcher{runtime}, "claude"},
		{Device{}, nil, "claude"},
		// the Codex App's launcher is only ever an explicit pick: a default gives way to plain codex, never to it (#10437)
		{Device{}, []proto.Launcher{codexApp, codex}, "codex"},
		{Device{}, []proto.Launcher{codexApp}, "claude"},
	} {
		if got := models.LauncherInstead(c.m, c.list); got != c.want {
			t.Errorf("launcherInstead(%+v, %v) = %q, want %q", c.m, c.list, got, c.want)
		}
	}
	if got := strings.Join(models.LauncherNamesOn(Device{ClaudeVersion: "2.1.0"}, []proto.Launcher{codex, {Name: "claude"}}), ", "); got != "claude, codex" {
		t.Errorf("names: %s", got)
	}
}

func TestFitLauncherPrefersConfiguredDefaultFamily(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.sessions["mac"], f.sessions["linux"] = nil, nil
	f.devices = []Device{
		{ID: "mac", Name: "mac", Home: "/Users/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		{ID: "linux", Name: "linux", Home: "/home/me", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	}
	f.zshrc = map[string][]proto.Launcher{
		"mac": {
			{Name: "agy", Agent: "agy", Source: "agy", Assistant: true},
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: models.ClaudeDesktopLauncher, Agent: "claude", Source: proto.SourceClaudeDesktop},
		},
		"linux": {
			{Name: "agy", Agent: "agy", Source: "agy", Assistant: true},
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: "custom-wrap", Source: "zshrc"},
		},
	}
	s := newServiceOn(t, f, &memStore{})
	putLaunchers(t, s, models.StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{Name: "cc-work", Agent: "claude", Model: "sonnet"},
		Share:           "selected",
		ScopeMachines:   []string{"linux"},
	})

	t.Run("managed Claude launcher out of scope falls back to plain claude before agy", func(t *testing.T) {
		params := map[string]any{"launcher": "cc-work", "model": "sonnet"}
		note, agent, err := s.models().FitLauncher(ctx, f.devices[0], models.StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher: %v", err)
		}
		if params["launcher"] != "claude" || agent.Agent != "claude" || note == "" {
			t.Fatalf("got launcher=%v agent=%+v note=%q, want claude", params["launcher"], agent, note)
		}
	})

	t.Run("claude-desktop fallback prefers plain claude before agy", func(t *testing.T) {
		params := map[string]any{"launcher": models.ClaudeDesktopLauncher}
		_, _, err := s.models().FitLauncher(ctx, f.devices[0], models.StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher claude-desktop: %v", err)
		}
		if params["launcher"] != "claude" {
			t.Fatalf("fitLauncher claude-desktop launcher=%v, want claude", params["launcher"])
		}
		got := s.models().DesktopDefaultHere(ctx, f.devices[0], map[string]any{"provider": models.ClaudeDesktopLauncher}, []ConfiguredLauncher{
			{Launcher: proto.Launcher{Name: "agy", Agent: "agy", Source: "agy"}},
			{Launcher: proto.Launcher{Name: "claude", Agent: "claude", Source: "builtin"}},
		})
		if got["provider"] != "claude" {
			t.Fatalf("desktopDefaultHere=%v, want claude", got["provider"])
		}
	})

	t.Run("unknown custom wrapper without agent metadata still falls back via launcherInstead", func(t *testing.T) {
		params := map[string]any{"launcher": "mystery-wrap"}
		_, _, err := s.models().FitLauncher(ctx, f.devices[1], models.StartPick{}, params)
		if err != nil {
			t.Fatalf("fitLauncher unknown wrapper: %v", err)
		}
		if params["launcher"] != "agy" {
			t.Fatalf("unknown wrapper fallback launcher=%v, want agy", params["launcher"])
		}
	})
}
