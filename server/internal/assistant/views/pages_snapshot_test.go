package views

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestPageDigestNormalization(t *testing.T) {
	digest := func(view string) string {
		t.Helper()
		hash, err := pageDigest(pageViewItems(json.RawMessage(view)))
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	first := digest(`{"sections":[{"items":[{"key":"a","value":9007199254740992},{"key":"b"}]}]}`)
	if first != digest(`{"sections":[{"items":[{ "value":9007199254740992, "key":"a" },{"key":"b"}]}]}`) {
		t.Fatal("object order or whitespace changed the digest")
	}
	for _, changed := range []string{
		`{"sections":[{"items":[{"key":"a","value":9007199254740993},{"key":"b"}]}]}`,
		`{"sections":[{"items":[{"key":"b"},{"key":"a","value":9007199254740992}]}]}`,
		`{"pages":{"detail":{"sections":[{"items":[{"key":"a","value":9007199254740992},{"key":"b"}]}]}}}`,
	} {
		if first == digest(changed) {
			t.Fatalf("lost content or position in %s", changed)
		}
	}
}

func TestPageSnapshotScope(t *testing.T) {
	page := &db.AssistantPageRow{ID: "page", Version: 1, Status: db.AssistantPageActive,
		Watch: json.RawMessage(`{"display":"number","question":"Count"}`)}
	read := func(reading string, want bool) string {
		t.Helper()
		out := map[string]any{"items": map[string]any{}}
		if reading != "" {
			out["watch"] = page.Watch
			out["readings"] = []pageReadingEntry{{Reading: json.RawMessage(reading)}}
		}
		if _, err := pageSnapshotJSON(page, out); err != nil || out["verifiable"] != want {
			t.Fatalf("snapshot %v: %v", out, err)
		}
		return out["snapshot_digest"].(string)
	}
	before := read("", false)
	page.View = json.RawMessage(`{"sections":[{"items":[{"key":"hidden"}]}]}`)
	page.Watch = json.RawMessage(`{"display":"number","question":"Total"}`)
	if before != read("", false) {
		t.Fatal("ungranted content changed the routine digest")
	}
	read(`{"status":"ok"}`, false)
	read(`{"value":1}`, true)
	page.Status = db.AssistantPageRemoved
	read(`{"value":1}`, false)
	page.Status = db.AssistantPageDraft
	read(`{"value":1}`, false)
}
