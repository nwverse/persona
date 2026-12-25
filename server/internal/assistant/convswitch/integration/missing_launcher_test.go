package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// recoveryHub is the handoff tests' hub, with the substitutes its owner configured on "server".
type recoveryHub struct {
	*handoffTestHub
	substitutes map[string][]string
}

func (h recoveryHub) Hello(ctx context.Context) (assistant.Hello, error) {
	v, err := h.handoffTestHub.Hello(ctx)
	v.Models.LauncherRecovery = map[string]assistantwire.LauncherRecovery{"server": {WaitSeconds: 1, Fallbacks: h.substitutes}}
	return v, err
}

// missingLauncherService has conversation "chat" on "server", whose second segment runs launcher. The default is claude,
// and the computer lists claude, codex and agy only.
func missingLauncherService(t *testing.T, launcher string, substitutes map[string][]string) (*assistant.Service, *handoffTestStore) {
	t.Helper()
	poll, second := models.LauncherRecoveryWaits()
	oldPoll, oldSecond := *poll, *second
	*poll, *second = time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { *poll, *second = oldPoll, oldSecond })
	hub := newHandoffTestHub()
	hub.launchers = slices.DeleteFunc(hub.launchers, func(l proto.Launcher) bool { return l.Name == "claude-work" })
	for i := range hub.launchers {
		if hub.launchers[i].Name == "codex" {
			hub.launchers[i].Source = "zshrc" // the computer's own list came
		}
	}
	hub.engines["gw"] = "claude"
	hub.sessions[[2]string{"server", "chat"}] = proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Agent: "claude", Launcher: "claude"}
	hub.sessions[[2]string{"server", "active"}] = proto.Session{MachineID: "server", SessionID: "active", Assistant: true, Agent: "claude", Launcher: launcher}
	st := newHandoffTestStore()
	must(t, st.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"machine_id": "server", "main": "main-chat", "main_machine_id": "server"}))
	must(t, st.PutSetting(t.Context(), models.ModelRecordKey("assistant"), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}}))
	conv := switchedAliasRoot("server")
	conv.Segments[1].Launcher = launcher
	st.putConv(conv)
	return assistant.New(assistant.Options{Hub: recoveryHub{hub, substitutes}, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf}), st
}

func segmentLauncher(t *testing.T, st *handoffTestStore) string {
	t.Helper()
	c, err := st.LogicalConversation(t.Context(), "server", "chat")
	must(t, err)
	a, _ := c.Active()
	return a.Launcher
}

// A message to a switched conversation whose launcher the computer doesn't list goes to the owner's substitute. With none
// it is not sent, and says why: the default is another account, which nobody chose for it.
func TestSwitchedConversationMissingLauncher(t *testing.T) {
	for name, substitutes := range map[string]map[string][]string{
		"a substitute":              {"claude-work": {"codex", "claude"}},
		"one of another agent only": {"claude-work": {"codex"}},
		"none":                      nil,
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := missingLauncherService(t, "claude-work", substitutes)
			for range 2 { // the second message as the first
				p, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "chat", Params: map[string]any{"text": "continue"}})
				if name == "a substitute" {
					if err != nil || p["launcher"] != "claude" {
						t.Fatalf("sent with %v (%v), want the substitute claude", p, err)
					}
					continue
				}
				if want := i18n.T(i18n.Default, "assistant-start.launcher_no_substitute", i18n.Args{"launcher": "claude-work", "machine": "Server"}); err == nil || err.Error() != want {
					t.Fatalf("sent with %v (%v), want the refusal %q", p, err, want)
				}
			}
			if got := segmentLauncher(t, st); got != "claude-work" {
				t.Fatalf("the conversation moved to %s", got)
			}
		})
	}
}

// Deleting a managed launcher moves its switched conversations to a default of the same agent, unless the owner
// configured substitutes for it: their next message takes those.
func TestSwitchedConversationAfterItsLauncherIsDeleted(t *testing.T) {
	for name, tc := range map[string]struct {
		substitutes map[string][]string
		want        string
	}{
		"no substitutes": {want: "claude"},
		"substitutes":    {substitutes: map[string][]string{"gw": {"claude"}}, want: "gw"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, st := missingLauncherService(t, "gw", tc.substitutes)
			must(t, st.PutSetting(t.Context(), models.LaunchersManagedKey, []models.StoredLauncher{
				{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example"}},
			}))
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodDelete, "/api/v1/launchers/gw", nil)
			r.Header.Set(assistantwire.RoleHeader, "full")
			svc.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("delete gw: %d %s", w.Code, w.Body)
			}
			if got := segmentLauncher(t, st); got != tc.want {
				t.Fatalf("the conversation is on %s, want %s", got, tc.want)
			}
			p, err := svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "chat", Params: map[string]any{"text": "continue"}})
			if err != nil || p["launcher"] != "claude" {
				t.Fatalf("the next message is sent with %v (%v), want claude", p, err)
			}
		})
	}
}
