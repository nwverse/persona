// Compiled only by counts_differential.mjs with go test -overlay. The hub is a relay,
// not a client reducer: verify every payload through the real transport helpers.
package hub

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestNativeCountsReaders(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PERSONA_COUNTS_REQUESTS"))
	if err != nil {
		t.Fatal(err)
	}
	var requests struct {
		Views  []viewsCase `json:"views"`
		Tokens []int64     `json:"tokens"`
	}
	if err := json.Unmarshal(data, &requests); err != nil {
		t.Fatal(err)
	}
	relayed := 0
	check := func(manager string, view json.RawMessage) {
		var raw json.RawMessage
		if string(view) != "null" {
			var ok bool
			raw, ok = keptCountsView(view)
			if !ok {
				t.Fatalf("rejected payload %d", relayed)
			}
		}
		// On disconnect the actual hub sends countsMessage(manager, nil).
		var frame countsRelay
		if err := json.Unmarshal(countsMessage(manager, raw), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type != "counts" || frame.Manager != manager || string(frame.View) != compactJSON(t, view) {
			t.Fatalf("changed payload %d", relayed)
		}
		relayed++
	}
	for _, r := range requests.Views {
		for _, row := range r.Given.Kept {
			check(row.Manager, row.View)
		}
		if r.When.Event == "arrived" {
			check(r.When.Manager, r.When.View)
		}
	}
	labels := make([]string, len(requests.Tokens))
	for i, n := range requests.Tokens {
		labels[i] = i18n.TokenCount(n)
	}
	out, err := json.Marshal(struct {
		Relayed int      `json:"relayed"`
		Labels  []string `json:"labels"`
	}{relayed, labels})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PERSONA_COUNTS_RESULTS"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
