// Loaded into the node's real test package by handoff_differential.mjs with go test -overlay.
package local

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativePreviewHandoff(t *testing.T) {
	dir := os.Getenv("PERSONA_HANDOFF_TEST_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "preview.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []handoffFixtureCase
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	var replies []map[string]any
	for _, row := range rows {
		x := row.Input
		switch x.Kind {
		case "blocked":
			b := classifyBlockedHandoff(x.URL, x.Origin, x.AllowPrivate)
			replies = append(replies, map[string]any{"include_eligible": b.IncludeEligible,
				"handoff_eligible": b.Eligible, "handoff_reason": b.Reason, "handoff_url": b.URL})
		case "page":
			p, ok := classifyPageHandoff(x.URL, x.AllowPrivate)
			replies = append(replies, map[string]any{"handoff_eligible": ok, "handoff_reason": p.Reason,
				"handoff_url": p.URL, "handoff_host": p.Host})
		default:
			t.Fatal("unexpected navigation kind")
		}
	}
	out, err := json.Marshal(replies)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "offers.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
