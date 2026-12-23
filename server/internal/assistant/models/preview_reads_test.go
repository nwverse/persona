package models

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// batchStore is a store that also reads several settings at once; it counts both kinds of read.
type batchStore struct {
	platform.Store
	values  map[string]string
	single  map[string]int
	batches [][]string
	fail    error
}

func (s *batchStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.single[key]++
	raw, ok := s.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal([]byte(raw), out)
}

func (s *batchStore) Settings(_ context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.batches = append(s.batches, keys)
	if s.fail != nil {
		return nil, s.fail
	}
	out := map[string]json.RawMessage{}
	for _, k := range keys {
		if raw, ok := s.values[k]; ok {
			out[k] = json.RawMessage(raw)
		}
	}
	return out, nil
}

func newBatchStore() *batchStore {
	return &batchStore{single: map[string]int{}, values: map[string]string{
		LaunchersHiddenKey: `["work"]`, ModelProfileStateKey: `{"active":"example"}`, "other": `["x"]`}}
}

// However many starts a view works out, their settings are one statement, and one more for a key outside previewKeys.
func TestPreviewReadsAreOneStatement(t *testing.T) {
	st := newBatchStore()
	reads := NewPreviewReads()
	for range 3 { // also under the memos other code starts within the preview
		ctx := WithSettingsMemo(reads.In(t.Context()))
		var hidden, other, missing []string
		var state ModelProfileState
		for key, out := range map[string]any{LaunchersHiddenKey: &hidden, "other": &other, LaunchersMachineKeysKey: &missing} {
			if found, err := MemoSetting(ctx, st, key, out); err != nil || found != (key != LaunchersMachineKeysKey) {
				t.Fatalf("%s: %v %v", key, found, err)
			}
		}
		if _, err := previewSetting(ctx, st, ModelProfileStateKey, &state); err != nil || state.Active != "example" {
			t.Fatalf("state %+v %v", state, err)
		}
		if !slices.Equal(hidden, []string{"work"}) || !slices.Equal(other, []string{"x"}) || missing != nil {
			t.Fatalf("read %v %v %v", hidden, other, missing)
		}
		hidden[0] = "changed" // a caller's own copy
	}
	if len(st.batches) != 1 || !maps.Equal(st.single, map[string]int{"other": 1}) {
		t.Fatalf("%d batches, single reads %v", len(st.batches), st.single)
	}
	ctx := reads.In(t.Context())
	evictMemoSetting(ctx, LaunchersHiddenKey) // written in this ctx: read again
	st.values[LaunchersHiddenKey] = `["home"]`
	var hidden []string
	if _, err := MemoSetting(ctx, st, LaunchersHiddenKey, &hidden); err != nil || !slices.Equal(hidden, []string{"home"}) || len(st.batches) != 1 {
		t.Fatalf("after a write: %v %v", hidden, err)
	}
}

// What outlasts a preview reads the store, not what the preview had read; an answer other than a setting is read once.
func TestOutsideAPreview(t *testing.T) {
	st := newBatchStore()
	ctx := NewPreviewReads().In(t.Context())
	hidden := func(ctx context.Context) (names []string) {
		t.Helper()
		if _, err := MemoSetting(ctx, st, LaunchersHiddenKey, &names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	hidden(ctx)
	st.values[LaunchersHiddenKey] = `["home"]`
	outside := outsidePreview(ctx)
	if got := hidden(outside); !slices.Equal(got, []string{"home"}) || outsidePreview(outside) != outside || outsidePreview(t.Context()) != t.Context() {
		t.Errorf("outside the preview: %v", got)
	}
	if got := hidden(ctx); !slices.Equal(got, []string{"work"}) {
		t.Errorf("in the preview: %v", got)
	}
	calls, fail := 0, errors.New("unavailable")
	read := func(ctx context.Context) (int, error) {
		return previewOnce(ctx, "example", func() (int, error) {
			calls++
			if calls == 1 {
				return 0, fail
			}
			return calls, nil
		})
	}
	if _, err := read(ctx); err == nil {
		t.Error("the failure was not returned")
	}
	for range 2 {
		if got, err := read(ctx); err != nil || got != 2 {
			t.Errorf("read %d %v, want the first good answer", got, err)
		}
	}
	if got, _ := read(outside); got != 3 {
		t.Errorf("outside the preview: %d", got)
	}
}

// A preview calls code that stores settings and fills what the process keeps for everybody. What these get is stored
// now, not what the preview read before the owner changed it.
func TestNothingReadInAPreviewIsKept(t *testing.T) {
	put := func(t *testing.T, s *Component, key string, v any) {
		t.Helper()
		if err := s.host.Store().PutSetting(t.Context(), key, v); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the first list of allowed launchers", func(t *testing.T) {
		s, _ := discoveredTestService(t)
		ctx := NewPreviewReads().In(t.Context())
		if _, _, err := s.ReadModelProfiles(ctx); err != nil {
			t.Fatal(err)
		}
		put(t, s, ModelProfilesKey, ModelProfiles{Profiles: []ModelProfile{{ID: "mixed", Name: "Mixed", Tiers: map[string]ModelTier{"dev": {Launcher: "pi-web"}}}}})
		for _, ctx := range []context.Context{ctx, ctx, t.Context()} { // it is stored once, and the preview sees it too
			if cfg := s.discoveredOptIn(ctx); !slices.ContainsFunc(cfg.Enabled, func(e discoveredOptInEntry) bool { return e.Launcher == "pi-web" && e.Enabled }) {
				t.Fatalf("the launcher the owner's roles name is not allowed: %+v", cfg)
			}
		}
	})
	t.Run("health records", func(t *testing.T) {
		s, _ := discoveredTestService(t)
		put(t, s, LaunchersHealthKey, HealthStore{Records: []LauncherHealth{{Machine: "box-b", Launcher: "pi", Agent: "pi", State: HealthFailing, Kind: ErrKindAuth, Error: "missing key", CheckedAt: time.Now()}}})
		ctx := NewPreviewReads().In(t.Context())
		for range 2 { // pi is not allowed yet: the first read stores the list, the second is what the preview holds
			s.discoveredOptIn(ctx)
		}
		if r := request(s, http.MethodPut, "/api/v1/execution/discovered", `{"machine":"box-b","source":"zshrc","launcher":"pi","enabled":true}`); r.Code != http.StatusOK {
			t.Fatalf("allow pi: %d %s", r.Code, r.Body)
		}
		s.HealthRecords(ctx, "", "")
		if recs := s.HealthRecords(t.Context(), "", ""); len(recs) != 1 || recs[0].Launcher != "pi" {
			t.Fatalf("the preview removed the record of a launcher that is allowed now: %+v", recs)
		}
	})
	t.Run("runtime declarations", func(t *testing.T) {
		s, _ := discoveredTestService(t)
		ctx := NewPreviewReads().In(t.Context())
		ctx = WithSettingsMemo(ctx) // as a declaration read in the preview does
		s.executionSettings(ctx)
		put(t, s, executionSettingsKey, executionSettings{Runtimes: []proto.RuntimeCapability{{Runtime: "example"}}})
		s.execChannels.Mu.Lock()
		s.execChannels.caps = nil
		s.execChannels.Mu.Unlock()
		s.RuntimeCaps(ctx)
		if _, declared := s.RuntimeCaps(t.Context())["example"]; !declared {
			t.Fatal("everybody got the declarations as they were before the change")
		}
	})
}

// A batch that fails is not the answer: the keys are read, and fail or not, on their own.
func TestPreviewReadsGoOnAfterAFailedBatch(t *testing.T) {
	st := newBatchStore()
	st.fail = errors.New("database unavailable")
	ctx := NewPreviewReads().In(t.Context())
	for range 2 {
		var hidden []string
		if found, err := MemoSetting(ctx, st, LaunchersHiddenKey, &hidden); err != nil || !found || !slices.Equal(hidden, []string{"work"}) {
			t.Fatalf("%v %v %v", hidden, found, err)
		}
	}
	if len(st.batches) != 1 || st.single[LaunchersHiddenKey] != 1 {
		t.Fatalf("%d batches, single reads %v", len(st.batches), st.single)
	}
}

// Outside a preview an edit reads the model profiles before it writes them: each read is the store's own, also in a
// request that keeps its other settings.
func TestModelProfilesAreReadAnewOutsideAPreview(t *testing.T) {
	st := newBatchStore()
	for name, ctx := range map[string]context.Context{"plain": t.Context(), "memo": WithSettingsMemo(t.Context())} {
		clear(st.single)
		for i := range 3 {
			var state ModelProfileState
			if _, err := previewSetting(ctx, st, ModelProfileStateKey, &state); err != nil || st.single[ModelProfileStateKey] != i+1 {
				t.Fatalf("%s: read %d times, %v", name, st.single[ModelProfileStateKey], err)
			}
		}
	}
	if len(st.batches) != 0 {
		t.Fatalf("%d batches outside a preview", len(st.batches))
	}
}
