package bundleplan

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// planNode is one package of a generated graph. The market offers every package but a missing one at 2.0.0.
type planNode struct {
	kind      string            // "plain", "pack", "source" (this manager can't run it) or "missing" (in no market)
	installed string            // the installed version, "" when it is not
	needs     map[string]string // id to version range: a pack's members, or what an extension depends on
	needed    map[string]string // the same of version 1.0.0, when that is installed
}

func (n planNode) manifest(id, version string) *extension.Manifest {
	m, needs := &extension.Manifest{ID: id, Version: version}, n.needs
	if version == "1.0.0" {
		needs = n.needed
	}
	for _, child := range slices.Sorted(maps.Keys(needs)) {
		if n.kind == "pack" {
			m.ExtensionPack = append(m.ExtensionPack, extension.PackMember{ID: child, Version: needs[child]})
		} else {
			m.Depends = append(m.Depends, extension.Dependency{ID: child, Version: needs[child]})
		}
	}
	return m
}

// drawPlanGraph draws a graph with no cycle, no deeper than maxDepth, and its ids from the root down: a package needs only
// later ones. The names are in no order of depth.
func drawPlanGraph(t *rapid.T) (map[string]planNode, []string) {
	layers := make([][]string, maxDepth+1)
	layers[0] = []string{"root"}
	for i := range rapid.IntRange(1, 12).Draw(t, "packages") {
		layer := rapid.IntRange(1, maxDepth).Draw(t, "layer")
		layers[layer] = append(layers[layer], fmt.Sprintf("p%d", i))
	}
	graph := map[string]planNode{}
	for depth, ids := range layers {
		below := slices.Concat(layers[depth+1:]...)
		for _, id := range ids {
			// Mostly what makes an empty pack.
			kinds := []string{"pack", "pack", "pack", "source", "source", "source", "plain", "plain", "missing", "missing"}
			drawNeeds := func(label string) map[string]string {
				needs := map[string]string{}
				if len(below) > 0 {
					for _, child := range rapid.SliceOfNDistinct(rapid.SampledFrom(below), 1, min(3, len(below)), rapid.ID).Draw(t, id+" "+label) {
						needs[child] = rapid.SampledFrom([]string{"", ">=1.0.0", ">=2.0.0", ">=2.0.0"}).Draw(t, id+" "+label+" range of "+child)
					}
				}
				return needs
			}
			var node planNode
			if id == "root" {
				kinds = []string{"pack", "pack", "pack", "plain"}
			} else {
				node.installed = rapid.SampledFrom([]string{"", "", "", "1.0.0", "1.0.0", "1.0.0", "2.0.0"}).Draw(t, id+" installed")
			}
			node.kind = rapid.SampledFrom(kinds).Draw(t, id+" kind")
			node.needs = drawNeeds("needs")
			if node.installed == "1.0.0" {
				node.needed = drawNeeds("needed")
			}
			if node.kind == "pack" && len(node.needs) == 0 {
				node.kind = "source" // a pack has members
			}
			graph[id] = node
		}
	}
	return graph, slices.Concat(layers...)
}

// planOutcome says by the rules, not by how Choose finds it, what happens to every package the root reaches. Everything
// that asks for a package comes before it in order, so one pass settles which version, and so which needs, each ends with.
func planOutcome(graph map[string]planNode, order []string) (goesIn, leftOut, blocked []string) {
	type state struct{ hard, outdated bool }
	reached := map[string]state{"root": {}}
	needs := map[string]map[string]string{}
	for _, id := range order {
		node, unavailable := graph[id], graph[id].kind == "source" || graph[id].kind == "missing"
		at, ok := reached[id]
		if !ok || node.installed == "" && unavailable {
			continue // nothing asks for it, or nothing says what it would need
		}
		needs[id] = node.needs
		if node.installed == "1.0.0" && (!at.outdated || unavailable) {
			needs[id] = node.needed // it stays, in range or for want of a replacement
		}
		for child, version := range needs[id] {
			s := reached[child]
			s.hard = s.hard || node.kind != "pack"
			s.outdated = s.outdated || version == ">=2.0.0" && graph[child].installed == "1.0.0"
			reached[child] = s
		}
	}
	delete(reached, "root")
	// Nothing comes of a package that can't run here and is not installed, nor of a pack of only such packages.
	var nothing func(string) bool
	nothing = func(id string) bool {
		node := graph[id]
		if node.kind != "pack" {
			return node.kind == "source" && node.installed == ""
		}
		for member := range needs[id] {
			if !nothing(member) || graph[member].kind == "source" && reached[member].hard {
				return false
			}
		}
		return true
	}
	rootBringsNothing := nothing("root")
	goesIn = []string{"root"}
	for id, s := range reached {
		node := graph[id]
		kept := node.installed != "" && !s.outdated
		switch {
		case kept:
		case node.kind == "missing", node.kind == "source" && node.installed != "":
			blocked = append(blocked, id)
		case nothing(id) && (s.hard || node.installed != "" || rootBringsNothing):
			blocked = append(blocked, id)
		case nothing(id):
			leftOut = append(leftOut, id)
		default:
			goesIn = append(goesIn, id)
		}
	}
	slices.Sort(goesIn)
	slices.Sort(leftOut)
	slices.Sort(blocked)
	return goesIn, leftOut, blocked
}

// A plan leaves out exactly the packages nothing comes of here that are not installed and that only packs list. What an
// extension depends on, an installed version out of range and a root that would bring nothing block instead. What only a
// replaced version needed has no part in it (#52245).
func TestRapidChooseLeavesOutOnlyWhatNothingNeeds(t *testing.T) {
	cantRun := errors.New("can't run here")
	rapid.Check(t, func(t *rapid.T) {
		graph, order := drawPlanGraph(t)
		var registered []*extension.Extension
		for id, node := range graph {
			if node.installed != "" {
				registered = append(registered, &extension.Extension{Full: node.manifest(id, node.installed),
					Record: extension.Record{ID: id, Version: node.installed, Source: extension.SourceInstalled}})
			}
		}
		plan := Choose(t.Context(), i18n.En, graph["root"].manifest("root", "2.0.0"), "market", registered, func(id string, reqs Requirements) (Choice, error) {
			switch node := graph[id]; {
			case node.kind == "missing" || !reqs.Allow(id, "2.0.0"):
				return Choice{}, errors.New("not offered")
			case node.kind == "source":
				return CantRun(cantRun), cantRun
			default:
				return Offer(extension.MarketRecord{ID: "market"}, &extension.MarketEntry{Parsed: node.manifest(id, "2.0.0")}), nil
			}
		})
		var blocked []string
		for _, why := range plan.Unresolved() {
			for id := range graph {
				before, _, _ := strings.Cut(i18n.T(i18n.En, "hub-extension_model.unresolved", i18n.Args{"id": id, "why": "\x00"}), "\x00")
				if strings.HasPrefix(why, before) {
					blocked = append(blocked, id)
				}
			}
		}
		slices.Sort(blocked)
		wantIn, wantOut, wantBlocked := planOutcome(graph, order)
		if got := slices.Sorted(maps.Keys(plan.Skipped())); !slices.Equal(got, wantOut) {
			t.Errorf("left out %v, want %v", got, wantOut)
		}
		if len(plan.Unresolved()) != len(blocked) || !slices.Equal(blocked, wantBlocked) {
			t.Errorf("blocked by %q, want %v", plan.Unresolved(), wantBlocked)
		}
		if got := plan.Installs(); !slices.Equal(got, wantIn) {
			t.Errorf("goes in %v, want %v", got, wantIn)
		}
	})
}
