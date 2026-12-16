package views

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func callPage(ctx context.Context, service *Component, args map[string]any) (map[string]any, error) {
	var input pageToolInput
	if err := input.decode(PageJSON(args)); err != nil {
		return nil, err
	}
	store, _ := service.PageStore()
	caller := PageCaller{machine: "server", session: "main-1", main: true}
	call := service.pageGet
	if input.Action == "patch" {
		call = service.pagePatchByWriter
	}
	raw, err := call(ctx, store, caller, input)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	err = json.Unmarshal([]byte(raw), &result)
	return result, err
}

func mustCallPage(t *testing.T, service *Component, args map[string]any) map[string]any {
	t.Helper()
	result, err := callPage(t.Context(), service, args)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func snapshotPatch(id string, value int) map[string]any {
	return map[string]any{
		"action": "patch", "id": id,
		"items":   []map[string]any{{"type": "metric", "key": "streak", "label": "Count", "value": strconv.Itoa(value)}},
		"reading": map[string]any{"value": value},
	}
}

func TestPageSnapshotReadback(t *testing.T) {
	service, host, database := pagesTestService(t)
	page := keptWatchPage(t, database, "Count", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	request := map[string]any{"action": "get", "id": page.ID}
	get := func() map[string]any { return mustCallPage(t, service, request) }
	initial := get()
	patch := snapshotPatch(page.ID, 1)
	delete(patch, "reading")
	mustCallPage(t, service, patch)
	invalid := map[string]any{"action": "patch", "id": page.ID, "reading": map[string]any{"value": "bad"}}
	if _, err := callPage(t.Context(), service, invalid); err == nil {
		t.Fatal("invalid reading accepted")
	}
	partial := get()
	if partial["verifiable"] != false || partial["items_digest"] == initial["items_digest"] || partial["readings_digest"] != initial["readings_digest"] {
		t.Fatalf("partial update: %v", partial)
	}
	combined := snapshotPatch(page.ID, 2)
	combined["reading"] = invalid["reading"]
	if _, err := callPage(t.Context(), service, combined); err == nil || get()["snapshot_digest"] != partial["snapshot_digest"] {
		t.Fatal("failed combined patch changed the snapshot")
	}
	previous := partial
	for value := 1; value <= 2; value++ {
		reading := snapshotPatch(page.ID, value)
		delete(reading, "items")
		mustCallPage(t, service, reading)
		current := get()
		if current["verifiable"] != true || current["version"] != previous["version"] || current["items_digest"] != previous["items_digest"] ||
			current["readings_digest"] == previous["readings_digest"] || current["snapshot_digest"] == previous["snapshot_digest"] {
			t.Fatalf("reading only: %v", current)
		}
		checkSnapshotDigests(t, current)
		again := get()
		for _, key := range []string{"items_digest", "readings_digest", "snapshot_digest"} {
			if again[key] != current[key] {
				t.Fatalf("unstable %s", key)
			}
		}
		previous = current
	}
	if _, _, err := database.PauseAssistantPage(t.Context(), page.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if paused := get(); paused["verifiable"] != false || paused["paused"] != true {
		t.Fatal("paused page verified")
	}
	denied := New(slotHost{host, page.ID})
	for id, code := range map[string]string{page.ID: "forbidden", db.NewAssistantPageID(): "not_found"} {
		result, err := service.pageGet(t.Context(), database, PageCaller{}, pageToolInput{ID: id})
		if result != "" || err == nil || !strings.Contains(err.Error(), code) {
			t.Fatalf("expected %s without content, got %v %v", code, result, err)
		}
		result, err = denied.ToolPage(t.Context(), "server", "slot-run", PageJSON(map[string]any{"action": "get", "id": id}))
		if result != "" || err == nil || !strings.Contains(err.Error(), "verifiable=false") {
			t.Fatalf("expected unverifiable denial, got %v %v", result, err)
		}
	}
}

func checkSnapshotDigests(t *testing.T, response map[string]any) {
	t.Helper()
	hash := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	section := func(layout any) any {
		return layout.(map[string]any)["sections"].([]any)[0].(map[string]any)["items"]
	}
	view := response["view"].(map[string]any)
	history := view["pages"].(map[string]any)["history"]
	items := hash(map[string][]any{"": {section(view)}, "history": {section(history)}})
	readings := hash([]any{response["watch"], response["readings"]})
	snapshot := hash([]any{response["id"], response["version"], items, readings, true})
	if response["items_digest"] != items || response["readings_digest"] != readings || response["snapshot_digest"] != snapshot {
		t.Fatalf("cannot reproduce digests from page get: %v", response)
	}
}

func TestPageSnapshotConcurrentPatch(t *testing.T) {
	service, _, database := pagesTestService(t)
	page := keptWatchPage(t, database, "Count", "heart", `{"display":"number","question":"Count"}`, runPageView, false, false, time.Now())
	mustCallPage(t, service, snapshotPatch(page.ID, 1))
	done := make(chan error, 1)
	go func() {
		for value := 2; value <= 12; value++ {
			if _, err := callPage(t.Context(), service, snapshotPatch(page.ID, value)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	defer func() {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for range 30 {
		response := mustCallPage(t, service, map[string]any{"action": "get", "id": page.ID})
		checkSnapshotDigests(t, response)
		version := int(response["version"].(float64)) - int(page.Version)
		sections := response["view"].(map[string]any)["sections"].([]any)
		items := sections[0].(map[string]any)["items"].([]any)
		latest := response["readings"].([]any)[0].(map[string]any)["reading"].(map[string]any)
		if items[0].(map[string]any)["value"] != strconv.Itoa(version) || latest["value"] != float64(version) {
			t.Fatalf("mixed generations: %v", response)
		}
	}
}

func TestPageSnapshotLegacyGet(t *testing.T) {
	service, _, database := pagesTestService(t)
	page := keptPage(t, database, "Checklist", "main", time.Now(), false)
	raw, err := service.pageGet(t.Context(), database, PageCaller{main: true}, pageToolInput{ID: page.ID})
	if err != nil {
		t.Fatal(err)
	}
	var legacy struct {
		ID       string          `json:"id"`
		Version  int64           `json:"version"`
		View     json.RawMessage `json:"view"`
		Actions  []pageTap       `json:"recent_actions"`
		Watch    json.RawMessage `json:"watch"`
		Readings json.RawMessage `json:"readings"`
	}
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.ID != page.ID || legacy.Version != page.Version || legacy.Actions == nil || legacy.Watch != nil ||
		legacy.Readings != nil || !strings.Contains(string(legacy.View), "streak") {
		t.Fatalf("legacy get changed: %s", raw)
	}
}
