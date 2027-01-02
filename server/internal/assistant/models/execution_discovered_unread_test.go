package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadHost is a computer whose store cannot read one setting for a while. It notes whose picks were to be cleared.
type unreadHost struct {
	*healthCleanupHost
	unread   string // a setting
	unsaved  string // a setting that cannot be written
	prefixes bool   // the store reads settings by prefix
	cleared  []string
}

// SavedLauncher is false while the assistant's settings cannot be read.
func (h *unreadHost) SavedLauncher(context.Context) (string, bool) {
	return "", h.unread != "assistant.settings"
}

func newUnreadTestComponent(h *unreadHost) *Component {
	return New(h,
		WithRuntimeConfig(nil, h.Standalone, nil, nil, nil, nil, h.SavedLauncher, nil),
		WithLogicalHistory(func() LogicalHistoryCollaborator { return h }, nil),
	)
}

func (h *unreadHost) LogicalIndex() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error) {
	return nil, nil, nil
}
func (h *unreadHost) LogicalLiveTarget(string) (string, string, bool) { return "", "", false }
func (h *unreadHost) SameConversationMachine(_, a, b string) bool     { return a == b }
func (h *unreadHost) LogicalAdapterPick(context.Context, string, proto.Session, string) error {
	return nil
}
func (h *unreadHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}

func (h *unreadHost) LogicalUpdatePick(_ context.Context, sid string, _ func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	h.cleared = append(h.cleared, sid)
	return true, errors.New("noted, not cleared")
}

func (h *unreadHost) Store() platform.Store {
	st := unsavedSetting{unreadSetting{h.healthCleanupHost.Store(), h.unread}, h.unsaved}
	if h.prefixes {
		return prefixStore{st}
	}
	return st
}

type unsavedSetting struct {
	unreadSetting
	unsaved string
}

func (s unsavedSetting) PutSetting(ctx context.Context, key string, value any) error {
	if key == s.unsaved {
		return errors.New("the setting cannot be written")
	}
	return s.unreadSetting.PutSetting(ctx, key, value)
}

// prefixStore reads the model settings in one go, as the database does.
type prefixStore struct{ unsavedSetting }

func (s prefixStore) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	if s.key == prefix {
		return nil, errors.New("the settings cannot be read")
	}
	out := map[string]json.RawMessage{}
	for _, id := range ModelConfigIDs {
		var raw json.RawMessage
		if found, err := s.Setting(ctx, ModelRecordKey(id), &raw); err != nil {
			return nil, err
		} else if found {
			out[ModelRecordKey(id)] = raw
		}
	}
	return out, nil
}

// Reading the health records removes those of launchers that are not allowed any more, and switching a discovered tool off
// the conversations' picks of it. What is allowed is known only when the settings that say it were read: until then nothing
// is removed, neither in memory nor in the store. One that was read and is empty allows nothing, as before.
func TestUnreadSettingsRemoveNothing(t *testing.T) {
	all := []string{"managed-omp", "not-allowed", "opted-in"}
	for _, tc := range []struct {
		name    string
		unread  string
		empty   map[string]any // settings that are read, and empty
		records []string       // that stay
		cleared []string       // conversations' picks
	}{
		{name: "everything is read", records: []string{"managed-omp", "opted-in"}, cleared: []string{"s-not-allowed"}},
		{name: "the managed providers are unread", unread: LaunchersManagedKey, records: all},
		{name: "there are no managed providers", empty: map[string]any{LaunchersManagedKey: []StoredLauncher{}},
			records: []string{"opted-in"}, cleared: []string{"s-managed", "s-not-allowed"}},
		{name: "the opted-in tools are unread", unread: discoveredOptInKey, records: all},
		{name: "there are no opted-in tools", empty: map[string]any{discoveredOptInKey: discoveredOptInStore{Version: discoveredOptInVersion, Initialized: true}},
			records: []string{"managed-omp"}, cleared: []string{"s-not-allowed", "s-opted-in"}},
		{name: "the launchers last seen are unread", unread: LaunchersZshrcKey, records: all},
		{name: "no launcher was seen", empty: map[string]any{LaunchersZshrcKey: map[string][]proto.Launcher{}}, records: []string{"managed-omp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &unreadHost{healthCleanupHost: newHealthCleanupHost(t)}
			failing := func(launcher, agent string) LauncherHealth {
				return LauncherHealth{Machine: "box", Launcher: launcher, Agent: agent, State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()}
			}
			for key, value := range map[string]any{
				LaunchersManagedKey: []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "managed-omp", Agent: "omp", BaseURL: "https://gw.example.com", APIKey: "example-key"}}},
				discoveredOptInKey: discoveredOptInStore{Version: discoveredOptInVersion, Initialized: true, Enabled: []discoveredOptInEntry{
					{Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, "dsh", "opted-in"), Machine: "box", Source: "dsh", Launcher: "opted-in", Enabled: true}}},
				LaunchersZshrcKey: map[string][]proto.Launcher{"box": {{Name: "opted-in", Agent: "dsh", Source: "dsh"}, {Name: "not-allowed", Agent: "dsh", Source: "dsh"},
					{Name: "managed-omp", Agent: "omp", Source: "zshrc"}}},
				ModelPicksKey: map[string]ModelPick{"s-managed": {MachineID: "box", Launcher: "managed-omp"}, "s-opted-in": {MachineID: "box", Launcher: "opted-in"},
					"s-not-allowed": {MachineID: "box", Launcher: "not-allowed"}},
				LaunchersHealthKey: HealthStore{Records: []LauncherHealth{failing("managed-omp", "omp"), failing("opted-in", "dsh"), failing("not-allowed", "dsh")}},
			} {
				if empty, ok := tc.empty[key]; ok {
					value = empty
				}
				if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			h.unread = tc.unread
			names := func(records []LauncherHealth) (out []string) {
				for _, r := range records {
					out = append(out, r.Launcher)
				}
				slices.Sort(out)
				return out
			}
			c := newUnreadTestComponent(h)
			if got := names(c.HealthRecords(t.Context(), "", "")); !slices.Equal(got, tc.records) {
				t.Errorf("records = %v, want %v", got, tc.records)
			}
			var stored HealthStore
			if _, err := h.MemStore().Setting(context.Background(), LaunchersHealthKey, &stored); err != nil || !slices.Equal(names(stored.Records), tc.records) {
				t.Errorf("stored = %v, %v; want %v", names(stored.Records), err, tc.records)
			}
			c.pruneDisallowedModelPicks(t.Context(), "*")
			if slices.Sort(h.cleared); !slices.Equal(h.cleared, tc.cleared) {
				t.Errorf("picks cleared = %v, want %v", h.cleared, tc.cleared)
			}
			if tc.unread == "" {
				return
			}
			// Once it is read again, the one that is not allowed goes.
			h.unread = ""
			if got := names(c.HealthRecords(t.Context(), "", "")); !slices.Equal(got, []string{"managed-omp", "opted-in"}) {
				t.Errorf("records once everything is read = %v", got)
			}
		})
	}
}

// The opted-in tools are made up once, from the launchers that the model settings and profiles name. While one of those
// cannot be read nothing is made up, saved or removed; then the tool that is named is on, and only the other one's record goes.
func TestOptInIsMadeUpOnlyFromWhatWasRead(t *testing.T) {
	for _, unread := range []string{LaunchersManagedKey, LaunchersZshrcKey, ModelProfilesKey, ModelRecordKey("agent.new"), ModelKeyPrefix, "assistant.settings"} {
		t.Run(unread, func(t *testing.T) {
			h := &unreadHost{healthCleanupHost: newHealthCleanupHost(t), prefixes: unread == ModelKeyPrefix}
			record := func(launcher string) LauncherHealth {
				return LauncherHealth{Machine: "box", Launcher: launcher, Agent: "dsh", State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()}
			}
			for key, value := range map[string]any{
				ModelRecordKey("agent.new"): ModelRecord{Binding: assistantwire.ModelBinding{Provider: LauncherProvider("named-tool")}},
				LaunchersZshrcKey:           map[string][]proto.Launcher{"box": {{Name: "named-tool", Agent: "dsh", Source: "dsh"}, {Name: "other-tool", Agent: "dsh", Source: "dsh"}}},
				LaunchersHealthKey:          HealthStore{Records: []LauncherHealth{record("named-tool"), record("other-tool")}},
			} {
				if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			c := newUnreadTestComponent(h)
			h.unread = unread
			if got := c.HealthRecords(t.Context(), "", ""); len(got) != 2 {
				t.Errorf("records = %+v while %s is unread", got, unread)
			}
			var saved discoveredOptInStore
			if found, _ := h.MemStore().Setting(t.Context(), discoveredOptInKey, &saved); found {
				t.Errorf("saved %+v for good from half of the settings", saved)
			}
			h.unread = ""
			if got := c.HealthRecords(t.Context(), "", ""); len(got) != 1 || got[0].Launcher != "named-tool" {
				t.Errorf("records = %+v once it is read", got)
			}
		})
	}
}

// Switching a tool saves the list, and that ends the making up for good. So before there is one, a switch while the settings
// are unread changes nothing and says so; tried again, the list is made up and the tool is off on it.
func TestSwitchingAToolBeforeTheListIsMadeUp(t *testing.T) {
	s, f := discoveredTestService(t)
	h := &unreadService{serviceHost: f}
	s.host = h
	for id, launcher := range map[string]string{"agent.new": "provider-a", "assistant": "dsh"} { // both in use
		if err := s.SaveModelRecord(t.Context(), id, 0, assistantwire.ModelBinding{Provider: LauncherProvider(launcher)}); err != nil {
			t.Fatal(err)
		}
	}
	switchOff := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/execution/discovered", strings.NewReader(`{"machine":"box-a","source":"dsh","launcher":"dsh","enabled":false}`)))
		return rec
	}
	h.unread = ModelProfilesKey
	// The apps show the sentence of a 409 as it is, and one of their own for a 5xx.
	if rec := switchOff(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), i18n.T(i18n.Default, "assistant-execution.err_opt_in_unread")) {
		t.Fatalf("PUT while the profiles are unread: %d %s", rec.Code, rec.Body.String())
	}
	var saved discoveredOptInStore
	if found, err := f.Store().Setting(t.Context(), discoveredOptInKey, &saved); err != nil || found {
		t.Fatalf("saved %+v, %v although nothing was to be changed", saved, err)
	}
	h.unread = ""
	if rec := switchOff(); rec.Code != http.StatusOK {
		t.Fatalf("PUT once everything is read: %d %s", rec.Code, rec.Body.String())
	}
	for launcher, on := range map[string]bool{"provider-a": true, "dsh": false} {
		if got := s.IsDiscoveredAllowed(t.Context(), "box-a", proto.Launcher{Name: launcher, Source: "dsh", Agent: "dsh"}); got != on {
			t.Errorf("%s is on: %v, want %v", launcher, got, on)
		}
	}
}

// When what is made up cannot be saved, as when the request was cancelled, it says nothing about what is allowed.
func TestUnsavedOptInRemovesNoHealthRecord(t *testing.T) {
	h := &unreadHost{healthCleanupHost: newHealthCleanupHost(t)}
	if err := h.MemStore().PutSetting(t.Context(), LaunchersHealthKey, HealthStore{Records: []LauncherHealth{
		{Machine: "box", Launcher: "a-tool", Agent: "dsh", State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()}}}); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	h.unsaved = discoveredOptInKey
	if got := c.HealthRecords(t.Context(), "", ""); len(got) != 1 {
		t.Fatalf("records = %+v while nothing could be saved", got)
	}
	h.unsaved = ""
	if got := c.HealthRecords(t.Context(), "", ""); len(got) != 0 {
		t.Fatalf("records = %+v once it is saved that nothing is opted in", got)
	}
}

// A check of a computer drops the records of launchers it no longer lists. The list leaves out what the settings do not
// allow, so while they are unread a launcher that is missing from it is not gone.
func TestCheckKeepsRecordsWhileSettingsAreUnread(t *testing.T) {
	for _, unread := range []string{LaunchersManagedKey, discoveredOptInKey} {
		t.Run(unread, func(t *testing.T) {
			h := &unreadHost{healthCleanupHost: newHealthCleanupHost(t)}
			h.standalone = true
			dev := assistantwire.Device{ID: "box", Name: "box", Reachable: true}
			h.SetDevices(dev)
			h.HandleCalls(launchersOnly([]proto.Launcher{{Name: "codex", Agent: "codex", Source: "path"}, {Name: "opted-in", Agent: "dsh", Source: "dsh"}}))
			for key, value := range map[string]any{
				LaunchersManagedKey: []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "managed", Agent: "claude", BaseURL: "https://gw.example.com"}, Share: "all"}},
				discoveredOptInKey: discoveredOptInStore{Version: discoveredOptInVersion, Initialized: true, Enabled: []discoveredOptInEntry{
					{Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, "dsh", "opted-in"), Machine: "box", Source: "dsh", Launcher: "opted-in", Enabled: true}}},
			} {
				if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			c := newUnreadTestComponent(h)
			for _, launcher := range []string{"managed", "opted-in", "uninstalled"} {
				c.RecordHealth(t.Context(), "box", launcher, HealthResult{Kind: ErrKindAuth, Err: "refused", Source: HealthSourceCheck})
			}
			kept := func() (out []string) {
				records, _ := c.LauncherHealthSnapshot(t.Context())
				for _, r := range records {
					out = append(out, r.Launcher)
				}
				slices.Sort(out)
				return out
			}
			h.unread = unread
			c.invalidateManagedLaunchersCache()
			c.CheckMachine(t.Context(), dev, HealthConfig{}, false, "")
			if got := kept(); !slices.Equal(got, []string{"managed", "opted-in", "uninstalled"}) {
				t.Errorf("records = %v while %s is unread", got, unread)
			}
			h.unread = ""
			c.CheckMachine(t.Context(), dev, HealthConfig{}, false, "")
			if got := kept(); !slices.Equal(got, []string{"managed", "opted-in"}) {
				t.Errorf("records = %v once it is read; want those the computer still lists", got)
			}
		})
	}
}

// unreadService is the service's host with a setting that cannot be read for a while.
type unreadService struct {
	*serviceHost
	unread string
}

func (h *unreadService) Store() platform.Store { return unreadSetting{h.serviceHost.Store(), h.unread} }

// LogicalUpdatePick leaves every conversation to the ordinary pick book: none was switched.
func (h *unreadService) LogicalUpdatePick(context.Context, string, func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	return false, nil
}

// switchable is a computer with two discovered tools that are on, provider-a and embedded-rt, each picked by a conversation.
// put switches one of its tools, and picks are the launchers still picked.
func switchable(t *testing.T) (s *Component, h *unreadService, put func(source, launcher string, on bool), picks func() []string) {
	t.Helper()
	s, f := discoveredTestService(t)
	h = &unreadService{serviceHost: f}
	s.host = h
	put = func(source, launcher string, on bool) {
		t.Helper()
		body := fmt.Sprintf(`{"machine":"box-a","source":%q,"launcher":%q,"enabled":%v}`, source, launcher, on)
		rec := httptest.NewRecorder()
		if h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/execution/discovered", strings.NewReader(body))); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	picks = func() (out []string) {
		t.Helper()
		var book map[string]ModelPick
		if _, err := f.Store().Setting(t.Context(), ModelPicksKey, &book); err != nil {
			t.Fatal(err)
		}
		for _, pick := range book {
			out = append(out, pick.Launcher)
		}
		slices.Sort(out)
		return out
	}
	on := func(source, launcher string) discoveredOptInEntry {
		return discoveredOptInEntry{Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, source, launcher), Machine: "box-a", Source: source, Launcher: launcher, Enabled: true}
	}
	for key, value := range map[string]any{
		discoveredOptInKey: discoveredOptInStore{Version: discoveredOptInVersion, Initialized: true, Enabled: []discoveredOptInEntry{on("dsh", "provider-a"), on("embedded-rt", "embedded-rt")}},
		ModelPicksKey:      map[string]ModelPick{"side-a": {MachineID: "box-a", Launcher: "provider-a"}, "side-b": {MachineID: "box-a", Launcher: "embedded-rt"}},
	} {
		if err := f.Store().PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	return s, h, put, picks
}

// Switching a tool off is done when it is saved. A conversation that still picks the tool keeps that pick when what is
// allowed cannot be read just then, and the next switch on the computer clears it.
func TestSwitchingAToolOffWhileSettingsAreUnread(t *testing.T) {
	s, h, put, picks := switchable(t)
	h.unread = LaunchersManagedKey
	s.models.managedCache.invalidate()
	put("dsh", "provider-a", false)
	if s.IsDiscoveredAllowed(t.Context(), "box-a", proto.Launcher{Name: "provider-a", Source: "dsh", Agent: "dsh"}) {
		t.Fatal("the tool is still on")
	}
	if got := picks(); !slices.Equal(got, []string{"embedded-rt", "provider-a"}) {
		t.Fatalf("picks = %v although it was not known what is allowed", got)
	}
	h.unread = ""
	put("dsh", "dsh", false)
	if got := picks(); !slices.Equal(got, []string{"embedded-rt"}) {
		t.Fatalf("picks = %v after the next switch", got)
	}
}

// Hiding a launcher takes it out of the pickers only: switching another tool off leaves the conversations that run it.
func TestSwitchingAToolOffKeepsPicksOfHiddenLaunchers(t *testing.T) {
	_, h, put, picks := switchable(t)
	if err := h.Store().PutSetting(t.Context(), LaunchersHiddenKey, []string{"embedded-rt"}); err != nil {
		t.Fatal(err)
	}
	put("dsh", "provider-a", false)
	if got := picks(); !slices.Equal(got, []string{"embedded-rt"}) {
		t.Fatalf("picks = %v; want the hidden launcher's, and not the one of the tool that was switched off", got)
	}
	// Switched off itself, it goes too.
	put("embedded-rt", "embedded-rt", false)
	if got := picks(); len(got) != 0 {
		t.Fatalf("picks = %v", got)
	}
}
