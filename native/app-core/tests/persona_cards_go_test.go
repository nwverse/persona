// Loaded into the real counts adapter's test package by handoff_differential.mjs.
package fleetcountadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativePersonaCards(t *testing.T) {
	dir := os.Getenv("PERSONA_HANDOFF_TEST_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "cards.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []personaCardsCase
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	var replies []map[string][]string
	for i, row := range rows {
		view := badgeView(row.fleet(t))
		count := view.Counts.PersonaCards
		if count == nil || count.More != 0 || count.N != len(count.Keys) || *view.Totals.PersonaCards != count.N {
			t.Fatalf("case %d: need an untruncated counts view", i)
		}
		ids := make([]string, 0, count.N)
		for _, key := range count.Keys {
			if len(key.Cards) != 1 || string(key.ID) != "card:"+string(key.Cards[0]) {
				t.Fatalf("case %d: unexpected card row", i)
			}
			ids = append(ids, string(key.Cards[0]))
		}
		replies = append(replies, map[string][]string{"card_ids": ids})
	}
	out, err := json.Marshal(replies)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "counted.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
