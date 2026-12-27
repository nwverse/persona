package curate

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func (c *Curator) sealedPersonCard(person, today string) sealedKBCard {
	in, _, cleanup := c.cardInputWithClaims(today, nil)
	defer cleanup()
	return sealKBCard(newSealedKBCardIndex(c.St.S, in), person)
}

// TestDomainReconciliation_NeverDowngradesLifeOrHealth catches M8:
// mergeSighting, reconcileMemberCategories, File, Merge, and cardDerive MUST preserve
// the strictest domain (health > life > work) and never silently downgrade to work.
func TestDomainReconciliation_NeverDowngradesLifeOrHealth(t *testing.T) {
	// 1. mergeSighting: work sighting into health or life entry must NOT downgrade.
	healthEntry := &entry.Entry{ID: "h-1", Facet: entry.World, Status: entry.Stable, Domain: entry.Health, Text: "Synthetic recovery plan"}
	workSighting := &entry.Entry{ID: "w-1", Facet: entry.World, Status: entry.Candidate, Domain: entry.Work, Text: "Synthetic recovery plan update"}
	mergeSighting(healthEntry, workSighting, "2026-12-20", nil)
	if healthEntry.Domain != entry.Health {
		t.Fatalf("M8 mergeSighting downgraded health to %q", healthEntry.Domain)
	}

	lifeEntry := &entry.Entry{ID: "l-1", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Synthetic family trip"}
	mergeSighting(lifeEntry, workSighting, "2026-12-20", nil)
	if lifeEntry.Domain != entry.Life {
		t.Fatalf("M8 mergeSighting downgraded life to %q", lifeEntry.Domain)
	}

	// 2. File + reconcileMemberCategories: filing a health member into a work class upgrades class to health.
	c, _ := newCurator(t, nil, "shadow")
	s := c.St.S
	s.Entries["cls-work"] = &entry.Entry{ID: "cls-work", Facet: entry.World, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic class"}
	s.Entries["act-health"] = &entry.Entry{ID: "act-health", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health, Text: "Synthetic health action"}
	if err := c.File("act-health", "cls-work", "r1"); err != nil {
		t.Fatalf("File: %v", err)
	}
	if s.Entries["cls-work"].Domain != entry.Health {
		t.Fatalf("M8 File/reconcileMemberCategories failed to preserve health domain: got %q", s.Entries["cls-work"].Domain)
	}

	// 3. Merge: merging a health entry into a work entry must upgrade into.Domain to health (never downgrade).
	s.Entries["into-work"] = &entry.Entry{ID: "into-work", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic target"}
	s.Entries["from-health"] = &entry.Entry{ID: "from-health", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health, Text: "Synthetic health source"}
	if err := c.Merge("from-health", "into-work", "dup", "r2"); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if s.Entries["into-work"].Domain != entry.Health {
		t.Fatalf("M8 Merge downgraded/dropped health domain: got %q", s.Entries["into-work"].Domain)
	}

	// 4. cardDerive: member health/life domain must not be overwritten to work.
	s.Entries["m-work"] = &entry.Entry{ID: "m-work", Facet: entry.People, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic work fact"}
	s.Entries["m-life"] = &entry.Entry{ID: "m-life", Facet: entry.People, Status: entry.Stable, Domain: entry.Life, Text: "Synthetic life fact"}
	derived := &entry.Entry{ID: "card-line", Facet: entry.People, Members: []string{"m-work", "m-life"}}
	c.cardDerive(derived)
	if derived.Domain != entry.Life {
		t.Fatalf("M8 cardDerive downgraded life member to %q", derived.Domain)
	}
}

// TestKBPersonCardWriteback_ExcludesLifeAndHealth proves KB person pages (shared across all scenes)
// pre-filter all life and health entries before synthesizing the card via sealKBCardInput -> cardProfile
// (even when K22 switches are enabled), while retaining legitimate work entries (including engineering
// terms like "healthcheck" / "diagnosis") and rejecting an unsealed sealedKBCard{} fail-closed.
func TestKBPersonCardWriteback_ExcludesLifeAndHealth(t *testing.T) {
	ev := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g1/messages/2026-12-20.md", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "direct note"}}
	c, _ := newCurator(t, nil, "shadow")
	s := c.St.S
	s.Switches["K22"] = entry.SwitchSetting{Value: "on", By: "user"}
	s.Switches["K22.health"] = entry.SwitchSetting{Value: "on", By: "user"}
	s.Switches["K22.relationships"] = entry.SwitchSetting{Value: "on", By: "user"}

	s.Entries["p-work"] = &entry.Entry{ID: "p-work", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Work, Text: "Leads service healthcheck diagnosis rollout tokenkbwork", Evidence: ev, Count: 1, Last: "2026-12-20"}
	s.Entries["p-life"] = &entry.Entry{ID: "p-life", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Life, Text: "Attends family dinner tokenkblife", Evidence: ev, Count: 1, Last: "2026-12-20"}
	s.Entries["p-health"] = &entry.Entry{ID: "p-health", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Health, Text: "Synthetic clinic follow-up tokenkbhealth", Evidence: ev, Count: 1, Last: "2026-12-20"}

	prof, _ := c.cardProfile(c.sealedPersonCard("person:alice", "2026-12-20"), true)
	if len(prof.Facts) != 1 || !strings.Contains(prof.Facts[0].Text, "tokenkbwork") {
		t.Fatalf("KB cardProfile leaked or dropped facts: %+v", prof.Facts)
	}
	// Unsealed zero-value sealedKBCard must fail closed even if card pointer is populated.
	if unsealed, _ := c.cardProfile(sealedKBCard{card: c.PersonCard("person:alice", "2026-12-20")}, true); !unsealed.Empty() {
		t.Fatalf("unsealed sealedKBCard was not rejected fail-closed: %+v", unsealed)
	}
}

// TestR3M3_ColdForPersonFilteredBySealedKBCard catches R3-M3: cold person entries
// loaded via ColdForPerson MUST be filtered through SceneOutward before entering KB cards.
func TestR3M3_ColdForPersonFilteredBySealedKBCard(t *testing.T) {
	ev := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g1/messages/2026-12-20.md", Day: "2026-12-20", Who: entry.WhoSelf, Quote: "direct"}}
	c, _ := newCurator(t, nil, "shadow")
	in, _, cleanup := c.cardInputWithClaims("2026-12-20", nil)
	defer cleanup()
	in.ColdForPerson = func(persons []string, aliasTokens map[string]bool) []*entry.Entry {
		return []*entry.Entry{
			{ID: "cold-work", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Work, Text: "Cold work fact tokcoldwork", Evidence: ev, Count: 1, Last: "2026-12-20"},
			{ID: "cold-health", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Health, Text: "Cold health fact tokcoldhealth", Evidence: ev, Count: 1, Last: "2026-12-20"},
			{ID: "cold-life", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice", Status: entry.Stable, Domain: entry.Life, Text: "Cold life fact tokcoldlife", Evidence: ev, Count: 1, Last: "2026-12-20"},
		}
	}
	idx := newSealedKBCardIndex(c.St.S, in)
	sc := sealKBCard(idx, idx.Key("person:alice"))
	if sc.card == nil {
		t.Fatal("R3-M3: expected non-nil sealed card")
	}
	var gotIDs []string
	for _, lines := range sc.card.Parts {
		for _, l := range lines {
			gotIDs = append(gotIDs, l.ID)
		}
	}
	if len(gotIDs) != 1 || gotIDs[0] != "cold-work" {
		t.Fatalf("R3-M3 ColdForPerson filter failed: got IDs=%v want [cold-work]", gotIDs)
	}
}

type fakeAbsModel struct{}

func (fakeAbsModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	if req.Step == "abstract" {
		return model.Response{Text: `{"abstracts":[{"text":"Synthetic abstracted principle","default":"keep notes","situations":[{"name":"sit_a","members":["c1","c2"]},{"name":"sit_b","members":["c3"]}]}]}`}, nil
	}
	return model.Response{Text: `{"answers":[{"id":"q1","holds_for_anyone":false}]}`}, nil
}

// TestR3M6_AbstractPropagatesStrictestDomain catches R3-M6: runLiftAbstracts must
// propagate the strictest member domain (health/life) via ReconcileDomain.
func TestR3M6_AbstractPropagatesStrictestDomain(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	s := c.St.S
	for _, spec := range []struct {
		id, dom, txt, sit, day string
	}{
		{"m-w1", entry.Work, "Synthetic work class one", "planning", "2026-12-18"},
		{"m-w2", entry.Work, "Synthetic work class two", "review", "2026-12-19"},
		{"m-h3", entry.Health, "Synthetic health class three", "recovery", "2026-12-20"},
	} {
		s.Entries[spec.id] = &entry.Entry{
			ID: spec.id, Facet: entry.World, Grain: entry.Class, Status: entry.Stable,
			Domain: spec.dom, Text: spec.txt, Situation: spec.sit, Count: 3, Sessions: 2,
			ActiveDays: []string{"2026-12-18", spec.day}, Last: spec.day,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/g1/" + spec.day + ".md", Day: spec.day, Who: entry.WhoSelf, Quote: spec.txt}},
		}
	}
	run := &store.Run{ID: "r-abs", Counts: map[string]int{}}
	if err := c.runLiftAbstracts(context.Background(), fakeAbsModel{}, "2026-12-20", run, nil, false); err != nil {
		t.Fatalf("R3-M6 runLiftAbstracts: %v", err)
	}
	var found *entry.Entry
	for _, e := range s.Entries {
		if e.Grain == entry.Abstract && e.Text == "Synthetic abstracted principle" {
			found = e
			break
		}
	}
	if found == nil || found.Domain != entry.Health {
		t.Fatalf("R3-M6 runLiftAbstracts failed to propagate health domain: %+v", found)
	}
}

// TestASTGuard_OnlySealKBCardConstructsSealedKBCard enforces C4: in production Go files
// of package curate, ONLY sealKBCard may construct a sealedKBCard composite literal.
func TestASTGuard_OnlySealKBCardConstructsSealedKBCard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	fset := token.NewFileSet()
	var callers []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "sealedKBCard" {
					callers = append(callers, fn.Name.Name)
				}
				return true
			})
		}
	}
	for _, fn := range callers {
		if fn != "sealKBCard" {
			t.Fatalf("C4 AST guard: sealedKBCard constructed outside sealKBCard in %q", fn)
		}
	}
	if len(callers) == 0 {
		t.Fatal("C4 AST guard: expected sealKBCard to construct sealedKBCard")
	}
}
