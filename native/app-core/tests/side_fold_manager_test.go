// Loaded only by side_fold_differential.mjs via go test -overlay in the assistant package.
// Use the same service and snapshot shape as TestSideFoldFollowsTheSharedFixtures.
package assistant

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSideFoldNativeReference(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PERSONA_SIDE_FOLD_INPUT"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []sideFoldCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(os.Getenv("PERSONA_SIDE_FOLD_OUTPUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	enc := json.NewEncoder(out)
	for _, c := range cases {
		s := withKnowledge(&Service{})
		list := c.Input.Sessions
		if !c.Input.Paged {
			byMachine := map[string][]int{}
			for i, r := range list {
				byMachine[r.MachineID] = append(byMachine[r.MachineID], i)
			}
			for machine, indices := range byMachine {
				rows := make([]proto.Session, len(indices))
				for j, i := range indices {
					rows[j] = list[i]
				}
				s.foldInventory(machine, rows)
				for j, i := range indices {
					list[i] = rows[j]
				}
			}
		}
		var result struct {
			Fold  map[string]proto.SessionHierarchy `json:"fold"`
			Rows  []map[string]string               `json:"rows"`
			Cards []map[string]string               `json:"cards"`
		}
		result.Fold = make(map[string]proto.SessionHierarchy)
		result.Rows = []map[string]string{}
		result.Cards = []map[string]string{}
		for i := range list {
			r := &list[i]
			id := r.MachineID + "/" + r.SessionID
			if !c.Input.Paged && (r.FoldedUnder() != "" || r.Children().Total > 0) {
				result.Fold[id] = proto.SessionHierarchy{
					FoldedUnder: r.FoldedUnder(), FoldedAs: r.FoldedAs(), FoldedSide: r.FoldedSide(), Children: r.Hierarchy.Children,
				}
			}
			if r.FoldedUnder() == "" && (!r.Archived || r.Assistant) {
				result.Rows = append(result.Rows, map[string]string{"id": id, "state": r.FoldedState()})
			}
		}
		for _, ask := range c.Input.Interactions {
			ix := s.withTask(ask)
			home := ix.FoldedUnder
			if home == "" {
				home = ix.SessionID
			}
			chat := home
			if ix.FoldedSide != "" {
				chat = ix.FoldedSide
			} else if ix.FoldedAs == proto.FoldedAsSide {
				chat = ix.SessionID
			}
			result.Cards = append(result.Cards, map[string]string{"id": ix.ID, "home": ix.MachineID + "/" + home, "chat": ix.MachineID + "/" + chat})
		}
		if err := enc.Encode(result); err != nil {
			t.Fatal(err)
		}
	}
}
