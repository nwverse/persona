// Loaded only by side_fold_differential.mjs via go test -overlay in the assistant package.
// Use the same service and snapshot shape as TestSideFoldFollowsTheSharedFixtures.
package assistant

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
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
		byMachine := map[string][]int{}
		for i, r := range list {
			byMachine[r.MachineID] = append(byMachine[r.MachineID], i)
		}
		// Ask the hub's real roots filter, including orphan subagents and missing parents.
		// The fixture's order is input order, not the paged index's activity order.
		roots := sessionlist.Options{Roots: true, CrossMachineHierarchy: true}
		visible := map[string]bool{}
		sent := map[string]proto.Session{}
		var book sessioncache.DeletionBook
		for machine, indices := range byMachine {
			rows := make([]proto.Session, len(indices))
			for j, i := range indices {
				rows[j] = list[i]
			}
			if !c.Input.Paged {
				s.foldInventory(machine, rows)
			}
			rows = book.Bind(nil, nil, nil).Shown(machine, rows)
			pass := sessioncache.PlanIndexPass(sessioncache.IndexPass{Mid: machine, List: rows, Encoded: sessioncache.EncodeSessions(rows)})
			if !pass.Aligned {
				t.Fatal("hub did not encode all rows")
			}
			for j, item := range pass.Items {
				r := rows[pass.Rows[j]]
				id := machine + "/" + r.SessionID
				sent[id] = r
				visible[id] = roots.MatchesExact(item, pass.Manager)
			}
		}
		var result struct {
			Fold  map[string]proto.SessionHierarchy `json:"fold"`
			Rows  []map[string]string               `json:"rows"`
			Cards []map[string]string               `json:"cards"`
			Sent  []proto.Session                   `json:"sent"`
			Roots []proto.Session                   `json:"roots"`
		}
		result.Sent = []proto.Session{}
		result.Roots = []proto.Session{}
		result.Fold = make(map[string]proto.SessionHierarchy)
		result.Rows = []map[string]string{}
		result.Cards = []map[string]string{}
		for _, original := range list {
			id := original.MachineID + "/" + original.SessionID
			r, ok := sent[id]
			if !ok {
				continue
			}
			result.Sent = append(result.Sent, r)
			if !c.Input.Paged && (r.FoldedUnder() != "" || r.Children().Total > 0) {
				result.Fold[id] = proto.SessionHierarchy{
					FoldedUnder: r.FoldedUnder(), FoldedAs: r.FoldedAs(), FoldedSide: r.FoldedSide(), Children: r.Hierarchy.Children,
				}
			}
			if visible[id] {
				result.Roots = append(result.Roots, r)
				result.Rows = append(result.Rows, map[string]string{"id": id, "state": r.FoldedState()})
			}
		}
		for _, ask := range c.Input.Interactions {
			var ix proto.Interaction
			if !c.Input.Paged {
				ix = s.withTask(ask)
			} else {
				// A page is already decorated. FileCards preserves a card's own placement,
				// consulting the available rows only if the card has none.
				want := map[string]map[string]bool{ask.MachineID: {ask.SessionID: true}}
				filed := fleetinventory.FileCards([]proto.Interaction{ask}, want, func(m string) string { return m },
					func(m, id string) (string, string, string, string, []string) {
						r := sent[m+"/"+id]
						return r.FoldedUnderMachineID(), r.FoldedUnder(), r.FoldedAs(), r.FoldedSide(), nil
					})
				ix = filed[[2]string{ask.MachineID, ask.SessionID}][0]
			}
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
