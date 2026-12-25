package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeletingManagedLauncherPrunesStaleModelPicksAndPins(t *testing.T) {
	s, f := pickFixtureM8(t)
	ctx := t.Context()
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-old", Agent: "claude", BaseURL: "https://old.example", APIKey: "sk-old"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
	)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})
	f.setSessions("server",
		proto.Session{SessionID: "main", Assistant: true, Agent: "claude", Launcher: "gw-old"},
		proto.Session{SessionID: "side-old", Assistant: true, Agent: "claude", Launcher: "gw-old"},
		proto.Session{SessionID: "side-keep", Assistant: true, Agent: "claude", Launcher: "gw-new"},
	)

	now := time.Now().UTC()
	if err := s.SetModelPick(ctx, "main", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-old", &ModelPick{MachineID: "server", Launcher: "gw-old", Model: "m-old", At: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConversationPin(ctx, "side-old", ModelPick{MachineID: "server", Launcher: "gw-old"}, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-keep", &ModelPick{MachineID: "server", Launcher: "gw-new", Model: "m-new", At: now}); err != nil {
		t.Fatal(err)
	}

	r := appRequestM8(t, s, http.MethodDelete, "/api/v1/launchers/gw-old", "", "en")
	if r.Code != http.StatusOK {
		t.Fatalf("DELETE gw-old: %d %s", r.Code, r.Body.String())
	}

	if p, ok := s.ModelPickOf(ctx, "server", "main"); ok {
		t.Fatalf("main still holds deleted launcher pick: %+v", p)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-old"); ok {
		t.Fatalf("side-old still holds deleted launcher pick: %+v", p)
	}
	if s.ConversationPinned(ctx, "server", "side-old") {
		t.Fatal("side-old pin was not cleared with its pruned pick")
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-keep"); !ok || p.Launcher != "gw-new" {
		t.Fatalf("unrelated pick changed: %+v ok=%v", p, ok)
	}
}

type revMemStore struct {
	*platformtest.MemStore
	revs map[string]int64
}

func (s *revMemStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	found, err := s.Setting(ctx, key, out)
	return s.revs[key], found, err
}

func (s *revMemStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	for k, rev := range expected {
		if s.revs[k] != rev {
			return s.revs, false, nil
		}
	}
	for k, v := range values {
		if err := s.PutSetting(ctx, k, v); err != nil {
			return nil, false, err
		}
		if s.revs == nil {
			s.revs = map[string]int64{}
		}
		s.revs[k]++
	}
	return s.revs, true, nil
}

type dirLeadHost struct {
	Host
	leads map[string]bool
}

func (h dirLeadHost) IsDirectionLead(_ context.Context, sid string) bool { return h.leads[sid] }

func TestDeletingManagedLauncherPrunesDirectionPins(t *testing.T) {
	f := newFakeHub().withMachine()
	st := &revMemStore{MemStore: &platformtest.MemStore{}}
	s := newServiceOnM8(t, f, st)
	s.host = dirLeadHost{Host: s.host, leads: map[string]bool{"lead-old": true, "lead-keep": true}}
	ctx := t.Context()
	putLaunchers(t, s,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-old", Agent: "claude", BaseURL: "https://old.example", APIKey: "sk-old"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gw-new", Agent: "claude", BaseURL: "https://new.example", APIKey: "sk-new"}},
	)
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-new", Model: "claude-sonnet-5-5"})
	if _, err := s.writeDirectionPin(ctx, "lead-old", &assistantwire.ModelDirectionPin{DirectionID: "lead-old", Provider: "launcher.gw-old", Model: "m-old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writeDirectionPin(ctx, "lead-keep", &assistantwire.ModelDirectionPin{DirectionID: "lead-keep", Provider: "launcher.gw-new", Model: "m-new"}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/launchers/gw-old", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	f.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE gw-old: %d %s", w.Code, w.Body.String())
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-old"); ok {
		t.Fatalf("lead-old still pinned to deleted launcher: %+v", pin)
	}
	if pin, ok := s.DirectionModelPin(ctx, "lead-keep"); !ok || pin.Provider != "launcher.gw-new" {
		t.Fatalf("lead-keep direction pin changed: %+v ok=%v", pin, ok)
	}
}

func TestDisablingDiscoveredLauncherPrunesStaleModelPicks(t *testing.T) {
	s, f := pickFixtureM8(t)
	s.discoveredAllowAll = false
	ctx := t.Context()

	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "builtin"},
		{Name: "cc-disc", Agent: "claude", Source: "zshrc", BaseURL: "https://disc.example"},
		{Name: "cc-keep", Agent: "claude", Source: "zshrc", BaseURL: "https://keep.example"},
	}
	f.mu.Unlock()
	s.models.ZshrcMu.Lock()
	s.models.Zshrc = map[string][]proto.Launcher{
		"server": slices.Clone(f.launcherList),
	}
	s.models.ZshrcMu.Unlock()

	optIn := discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled: []discoveredOptInEntry{
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "cc-disc"), Machine: "server", Source: "zshrc", Launcher: "cc-disc", Enabled: true},
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "cc-keep"), Machine: "server", Source: "zshrc", Launcher: "cc-keep", Enabled: true},
		},
	}
	if err := s.host.Store().PutSetting(ctx, discoveredOptInKey, optIn); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-disc", &ModelPick{MachineID: "server", Launcher: "cc-disc", Model: "m1", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetModelPick(ctx, "side-keep", &ModelPick{MachineID: "server", Launcher: "cc-keep", Model: "m2", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(putDiscoveredRequest{
		Machine:    "server",
		Source:     "zshrc",
		Launcher:   "cc-disc",
		EnabledRaw: json.RawMessage("false"),
	})
	r := appRequestM8(t, s, http.MethodPut, "/api/v1/execution/discovered", string(raw), "en")
	if r.Code != http.StatusOK {
		t.Fatalf("PUT discovered disable: %d %s", r.Code, r.Body.String())
	}

	if p, ok := s.ModelPickOf(ctx, "server", "side-disc"); ok {
		t.Fatalf("disabled discovered launcher pick was not pruned: %+v", p)
	}
	if p, ok := s.ModelPickOf(ctx, "server", "side-keep"); !ok || p.Launcher != "cc-keep" {
		t.Fatalf("enabled discovered launcher pick was affected: %+v ok=%v", p, ok)
	}
}

func TestInheritSendModelFallsBackWhenSideRowLauncherDeleted(t *testing.T) {
	ctx := t.Context()
	s, f := profileFixture(t)
	// Machine has gw-b (API-key Claude gateway) and cx (Codex). "removed-gw" is gone from both managed and shell lists.
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "cx", Agent: "codex", Source: "zshrc"},
	}
	f.mu.Unlock()
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})

	t.Run("same-engine default replaces deleted side row launcher", func(t *testing.T) {
		row := proto.Session{SessionID: "side-deleted", Assistant: true, Agent: "claude", Launcher: "removed-gw", Model: "old-model", Effort: "low"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "" || p["launcher"] != nil {
			t.Fatalf("got l=%q inherited=%v err=%v p=%v, want empty launcher so default applies", l, inherited, err, p)
		}
	})

	t.Run("cross-engine default never silently replaces deleted side row launcher", func(t *testing.T) {
		setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx", Model: "gpt-5"})
		t.Cleanup(func() {
			setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.gw-b", Model: "claude-sonnet-5-5"})
		})
		row := proto.Session{SessionID: "side-deleted", Assistant: true, Agent: "claude", Launcher: "removed-gw", Model: "old-model"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "removed-gw" || p["launcher"] != "removed-gw" {
			t.Fatalf("cross-engine fallback unexpectedly dropped removed-gw: l=%q inherited=%v err=%v p=%v", l, inherited, err, p)
		}
	})

	t.Run("existing managed out-of-scope launcher is still inherited for explicit refusal", func(t *testing.T) {
		// gw-key is still in StoredLaunchers (configured with OwnServiceSkip), not deleted.
		row := proto.Session{SessionID: "side-own", Assistant: true, Agent: "claude", Launcher: "gw-key", Model: "old-model"}
		p := map[string]any{"text": "continue"}
		l, inherited, err := s.InheritSendModel(ctx, "server", s.DefaultOf("assistant"), row, p, false, false)
		if err != nil || inherited || l != "gw-key" || p["launcher"] != "gw-key" {
			t.Fatalf("configured managed launcher was not inherited: l=%q inherited=%v err=%v p=%v", l, inherited, err, p)
		}
	})
}
