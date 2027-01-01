package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func TestAssistantSpaceMDRPCBinding(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	relDir := filepath.Join(".persona", "tracks", "qa-plain")
	dir := filepath.Join(home, relDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	initial := "# QA plain\n"
	if _, err := nodeassistant.PrepareSpaceDir(dir, nodeassistant.SpacePrepare{Slug: "qa-plain", InitialSpaceMD: initial}); err != nil {
		t.Fatal(err)
	}
	res := n.call(assistantwire.DeviceAssistantSpaceMD, assistantwire.SpaceMDCall{
		Dir:  relDir,
		Slug: "qa-plain",
		Op:   assistantwire.SpaceMDGet,
	})
	if res.result == "" {
		t.Fatalf("assistant.space_md get failed: %+v", res)
	}
	var got assistantwire.SpaceMD
	if err := json.Unmarshal([]byte(res.result), &got); err != nil {
		t.Fatal(err)
	}
	if got.Content != initial || got.Digest != spacedocadapt.Read(initial).Digest || got.Refused != "" {
		t.Fatalf("assistant.space_md get = %+v", got)
	}
	bad := n.call(assistantwire.DeviceAssistantSpaceMD, assistantwire.SpaceMDCall{
		Dir:  "../escape",
		Slug: "qa-plain",
		Op:   assistantwire.SpaceMDGet,
	})
	if bad.result != "" {
		t.Fatalf("parent traversal dir accepted: %+v", bad)
	}
}

func TestAssistantSpaceRecordingRPCBinding(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	relDir := filepath.Join(".persona", "tracks", "qa-rec")
	dir := filepath.Join(home, relDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const recName = "2026-12-31-11111111-2222-4333-8444-555555555555.md"
	wrote := n.call(assistantwire.DeviceAssistantSpaceRecording, map[string]any{
		"dir":     relDir,
		"slug":    "qa-rec",
		"name":    recName,
		"content": "# Recording\n",
	})
	if wrote.result == "" {
		t.Fatalf("assistant.space_recording write failed: %+v", wrote)
	}
	b, err := os.ReadFile(filepath.Join(dir, "recordings", recName))
	if err != nil || string(b) != "# Recording\n" {
		t.Fatalf("written recording = %q (%v)", string(b), err)
	}
	removed := n.call(assistantwire.DeviceAssistantSpaceRecording, map[string]any{
		"dir":    relDir,
		"slug":   "qa-rec",
		"name":   recName,
		"remove": true,
	})
	if removed.result == "" {
		t.Fatalf("assistant.space_recording remove failed: %+v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "recordings", recName)); !os.IsNotExist(err) {
		t.Fatalf("recording still exists after remove: %v", err)
	}
	bad := n.call(assistantwire.DeviceAssistantSpaceRecording, map[string]any{
		"dir":  "../escape",
		"slug": "qa-rec",
		"name": recName,
	})
	if bad.result != "" {
		t.Fatalf("parent traversal accepted: %+v", bad)
	}
}
