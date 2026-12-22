package models

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsBuiltinAgyLauncher(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {
		{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true, Assistant: true},
		{Name: "ext-agy", Source: "agy", Agent: "agy", BuiltinCompanion: false, Assistant: true},
		{Name: "remote-agy", Source: "agy", Agent: "agy", BuiltinCompanion: true, RemoteAgent: true, Assistant: true},
		{Name: "codex", Source: "builtin", Agent: "codex"},
		{Name: "claude", Source: "builtin", Agent: "claude"},
	}}
	f.mu.Unlock()

	cases := []struct {
		name string
		want bool
	}{
		{"agy", true},
		{"ext-agy", false},
		{"remote-agy", false},
		{"codex", false},
		{"claude", false},
		{"ext:custom", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := s.IsBuiltinAgyLauncher(ctx, "server", tc.name); got != tc.want {
			t.Errorf("IsBuiltinAgyLauncher(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
