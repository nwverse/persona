//go:build unix

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestDirectMainReadsLocalWorkingRules(t *testing.T) {
	const rule = "Run only the named tests."
	dir := t.TempDir()
	file := filepath.Join(dir, "main-rules.md")
	if err := os.WriteFile(file, []byte("- "+rule+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, machine, session, origin string
		standard, guest, outward, want bool
	}{
		{name: "owner with no rulebook or extension", machine: "server", session: "main-1", origin: "user", want: true},
		{name: "standard", machine: "server", session: "main-1", origin: "user", standard: true},
		{name: "side chat", machine: "server", session: "side-1", origin: "user"},
		{name: "another computer", machine: "other", session: "main-1", origin: "user"},
		{name: "guest", machine: "server", session: "main-1", origin: "user", guest: true},
		{name: "external origin", machine: "server", session: "main-1", origin: assistant.OriginInbox},
		{name: "outward context", machine: "server", session: "main-1", origin: "user", outward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := &platformtest.MemStore{}
			if err := store.PutSetting(ctx, "assistant", map[string]any{
				"main": "main-1", "machine_id": "server", "prompt_direct": !tc.standard,
				"orchestration_policy": "autonomous",
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.PutSetting(ctx, "assistant.origins", map[string]db.ConversationOrigin{
				tc.session: {MachineID: tc.machine, Origin: tc.origin},
			}); err != nil {
				t.Fatal(err)
			}
			if tc.guest {
				if err := store.PutSetting(ctx, "assistant.guests", map[string]any{
					tc.session: map[string]any{"machine_id": tc.machine, "kind": "bot_group"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			hub := newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})
			svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store },
				RepositoryConfig: filepath.Join(dir, "manager.json"), Modules: []modapi.Module{}, Logf: t.Logf})
			t.Cleanup(svc.Close)
			if tc.outward {
				ctx = requestrole.WithOutward(ctx)
			}
			p := assistant.ContextParams{MachineID: tc.machine, SessionID: tc.session}
			if got := strings.Contains(svc.Context(ctx, p).Text, rule); got != tc.want {
				t.Fatalf("local rule present = %v, want %v", got, tc.want)
			}
		})
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "- "+rule+"\n" {
		t.Fatalf("working rules changed during their read: %v", err)
	}
}
