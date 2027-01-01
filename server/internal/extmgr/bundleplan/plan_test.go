package bundleplan

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

func depending(id string, on ...string) *extension.Manifest {
	m := &extension.Manifest{ID: id, Version: "1.0.0"}
	for _, dep := range on {
		m.Depends = append(m.Depends, extension.Dependency{ID: dep})
	}
	return m
}

func packOf(id string, members ...string) *extension.Manifest {
	m := &extension.Manifest{ID: id, Version: "1.0.0"}
	for _, member := range members {
		m.ExtensionPack = append(m.ExtensionPack, extension.PackMember{ID: member})
	}
	return m
}

// A member that can't run here is left out, and so is a pack it leaves with nothing. What an extension depends on is
// never left out, and a root that would bring nothing says why for every member (#52245).
func TestChooseLeavesOutOnlyMembersNothingNeeds(t *testing.T) {
	cantRun := errors.New("can't run here")
	offered := map[string]*extension.Manifest{"plain": depending("plain"), "needs-source": depending("needs-source", "source"),
		"needs-inner": depending("needs-inner", "inner"), "inner": packOf("inner", "source"), "middle": packOf("middle", "inner")}
	find := func(id string, _ Requirements) (Choice, error) {
		if id == "source" {
			return CantRun(cantRun), cantRun
		}
		if m := offered[id]; m != nil {
			return Offer(extension.MarketRecord{ID: "market"}, &extension.MarketEntry{Parsed: m}), nil
		}
		return Choice{}, errors.New("not offered")
	}
	for _, tc := range []struct {
		root                        *extension.Manifest
		chosen, skipped, unresolved string
	}{
		{packOf("pack", "plain", "source"), "pack plain", "source", ""},
		{packOf("pack", "plain", "middle"), "pack plain", "inner middle source", ""},
		{packOf("pack", "plain", "missing"), "pack plain", "", "missing"},
		{packOf("pack", "plain", "source", "needs-source"), "needs-source pack plain", "", "source"},
		{packOf("pack", "plain", "inner", "needs-inner"), "needs-inner pack plain", "source", "inner"},
		{packOf("pack", "source"), "pack", "", "source"},
		{packOf("pack", "source", "middle"), "pack", "", "inner middle source"},
	} {
		var members []string
		for _, m := range tc.root.ExtensionPack {
			members = append(members, m.ID)
		}
		t.Run(strings.Join(members, "+"), func(t *testing.T) {
			plan := Choose(t.Context(), i18n.En, tc.root, "market", nil, find)
			var ids []string
			for _, m := range plan.Candidates() {
				ids = append(ids, m.ID)
			}
			failures, skipped := plan.Unresolved(), plan.Skipped()
			if got := strings.Join(ids, " "); got != tc.chosen {
				t.Errorf("chosen %q, want %q", got, tc.chosen)
			}
			if got := strings.Join(slices.Sorted(maps.Keys(skipped)), " "); got != tc.skipped {
				t.Errorf("skipped %q, want %q", got, tc.skipped)
			}
			want := strings.Fields(tc.unresolved)
			if len(failures) != len(want) {
				t.Fatalf("unresolved %q, want %q", failures, want)
			}
			for i, id := range want {
				if !strings.Contains(failures[i], id) {
					t.Errorf("unresolved %q, want %s", failures[i], id)
				}
			}
		})
	}
}

// An owner's one-package confirmation is not offered when a member would be left out.
func TestPlanWithSkippedMemberIsNotAlone(t *testing.T) {
	offers := func(id string, _ Requirements) (Choice, error) {
		if id == "source" {
			why := errors.New("can't run here")
			return CantRun(why), why
		}
		return Choice{}, errors.New("not offered")
	}
	if !Choose(t.Context(), i18n.En, depending("plain"), "market", nil, offers).Alone() {
		t.Fatal("a package by itself is not alone")
	}
	installed := []*extension.Extension{{Record: extension.Record{ID: "plain", Version: "1.0.0"}, Full: depending("plain")}}
	if !Choose(t.Context(), i18n.En, packOf("pack", "plain"), "market", installed, offers).Alone() {
		t.Fatal("a pack of installed members is not alone")
	}
	plan := Choose(t.Context(), i18n.En, packOf("pack", "plain", "source"), "market", installed, offers)
	if len(plan.Candidates()) != 1 || len(plan.Unresolved()) != 0 || plan.Skipped()["source"] == nil || plan.Alone() {
		t.Fatalf("alone with a member left out: %+v", plan)
	}
}

// A dependency's id may now belong to a package that replaces it: the plan keeps the id that was asked for, which the
// manager upgrades and reports by, beside the manifest of the package that goes in.
func TestPlanKeepsTheIDAskedForOfAReplacement(t *testing.T) {
	plan := Choose(t.Context(), i18n.En, depending("root", "old"), "market", nil, func(string, Requirements) (Choice, error) {
		return Offer(extension.MarketRecord{ID: "market"}, &extension.MarketEntry{Parsed: depending("new"), Replaces: "old"}), nil
	})
	if got := plan.Installs(); !slices.Equal(got, []string{"old", "root"}) {
		t.Fatalf("installs %v", got)
	}
	if got := plan.Downloads(); len(got) != 1 || got[0].ID() != "old" || got[0].Manifest().ID != "new" {
		t.Fatalf("downloads %+v", got)
	}
}

// A pack that is installed stays as it is when no member of it can run here: only the member is left out.
func TestChooseKeepsInstalledPackWithNoCompatibleMember(t *testing.T) {
	installed := []*extension.Extension{{Full: packOf("inner", "source"),
		Record: extension.Record{ID: "inner", Version: "1.0.0", Source: extension.SourceInstalled}}}
	plan := Choose(t.Context(), i18n.En, packOf("pack", "plain", "inner"), "market", installed, func(id string, _ Requirements) (Choice, error) {
		if id == "source" {
			why := errors.New("can't run here")
			return CantRun(why), why
		}
		return Offer(extension.MarketRecord{ID: "market"}, &extension.MarketEntry{Parsed: depending(id)}), nil
	})
	if got := plan.Installs(); !slices.Equal(got, []string{"pack", "plain"}) || len(plan.Unresolved()) != 0 {
		t.Fatalf("installs %v, unresolved %q", got, plan.Unresolved())
	}
	if got := slices.Sorted(maps.Keys(plan.Skipped())); !slices.Equal(got, []string{"source"}) {
		t.Fatalf("skipped %v", got)
	}
}

// What only the replaced version of a dependency needed does not block the plan, though an early round looked it up.
func TestChooseDropsFailuresOfEarlierRounds(t *testing.T) {
	installed := []*extension.Extension{{Full: depending("dep", "gone"),
		Record: extension.Record{ID: "dep", Version: "1.0.0", Source: extension.SourceInstalled}}}
	root := depending("root")
	root.Depends = []extension.Dependency{{ID: "dep", Version: ">=2.0.0"}}
	lookedUp := false
	plan := Choose(t.Context(), i18n.En, root, "market", installed, func(id string, _ Requirements) (Choice, error) {
		if id == "gone" {
			lookedUp = true
			return Choice{}, errors.New("not offered")
		}
		newer := depending(id)
		newer.Version = "2.0.0"
		return Offer(extension.MarketRecord{ID: "market"}, &extension.MarketEntry{Parsed: newer}), nil
	})
	if !lookedUp {
		t.Fatal("no round looked up what the installed version needs")
	}
	if got := plan.Installs(); !slices.Equal(got, []string{"dep", "root"}) || len(plan.Unresolved()) != 0 || len(plan.Skipped()) != 0 {
		t.Fatalf("installs %v, unresolved %q, skipped %v", got, plan.Unresolved(), plan.Skipped())
	}
	if got := plan.Downloads(); len(got) != 1 || got[0].Manifest().Version != "2.0.0" {
		t.Fatalf("downloads %+v", got)
	}
}
