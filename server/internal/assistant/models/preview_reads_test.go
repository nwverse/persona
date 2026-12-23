package models

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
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
	for range 3 { // a request's own memo does not stand in the way, and one started below it is this one
		ctx := WithSettingsMemo(reads.In(WithSettingsMemo(t.Context())))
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

// A refresh that goes on after the view it began in reads the store, not what that view had read.
func TestDetachedWorkReadsTheStore(t *testing.T) {
	st := newBatchStore()
	ctx := NewPreviewReads().In(t.Context())
	var hidden []string
	if _, err := MemoSetting(ctx, st, LaunchersHiddenKey, &hidden); err != nil {
		t.Fatal(err)
	}
	st.values[LaunchersHiddenKey] = `["home"]`
	detached := withoutSettingsMemo(ctx)
	for range 2 {
		hidden = nil
		if _, err := MemoSetting(detached, st, LaunchersHiddenKey, &hidden); err != nil || !slices.Equal(hidden, []string{"home"}) {
			t.Fatalf("%v %v", hidden, err)
		}
	}
	if st.single[LaunchersHiddenKey] != 2 || withoutSettingsMemo(detached) != detached || WithSettingsMemo(detached) == detached {
		t.Fatalf("single reads %v", st.single)
	}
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
