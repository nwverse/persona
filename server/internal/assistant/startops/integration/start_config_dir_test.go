package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestStartPassesExplicitConfigDir(t *testing.T) {
	for _, dir := range []string{"", "~/.config/claude-assistant", "default", "legacy"} {
		t.Run(dir, func(t *testing.T) {
			var mu sync.Mutex
			var sends []map[string]any
			node := grouptest.Inventory("server")
			h := peer{Node: node, call: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				if p.Method != assistantwire.DeviceAssistantSend {
					return json.RawMessage(`{"cwd":"/home/me/.persona/assistant"}`), nil
				}
				var params map[string]any
				if err := json.Unmarshal(p.Params, &params); err != nil {
					return nil, err
				}
				mu.Lock()
				sends = append(sends, params)
				mu.Unlock()
				return json.RawMessage(`{"session_id":"s1"}`), nil
			}}
			store := &platformtest.MemStore{}
			if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "server"}); err != nil {
				t.Fatal(err)
			}
			s := assistant.New(assistant.Options{
				Hub:     h,
				Devices: node.Fleet(),
				Store:   func() assistant.Store { return store },
				Modules: []modapi.Module{},
			})
			t.Cleanup(s.Close)
			if _, err := s.Start(context.Background(), assistant.StartParams{Text: "hello", ConfigDir: dir, Untitled: true}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(sends) == 0 {
				t.Fatal("no assistant.send recorded")
			}
			got, set := sends[0]["config_dir"]
			if dir == "" && set || dir != "" && got != dir {
				t.Fatalf("config_dir = %v (set=%v), want %q (omitted when empty)", got, set, dir)
			}
		})
	}
}
