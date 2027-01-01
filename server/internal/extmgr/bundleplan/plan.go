// Package bundleplan picks what installs together with one package: its missing dependencies and, for a pack, the members
// this manager can run (docs/extensions/extensions.md "Dependencies, exports and packs"). It reads no market and holds
// no state: the extension manager passes in what is installed and how to find a package, so the rules run without one.
//
//persona:layer library
package bundleplan

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// maxDepth is how deep dependencies of dependencies are followed.
const maxDepth = 4

const planningRounds = 128

type requirement struct {
	version, spec, prefer string
	depth                 int
	member                bool // a pack lists it, rather than an extension depending on it
}

// Requirements are what the packages of a plan ask of one package. Nil asks nothing.
type Requirements []requirement

// Spec is the one market they name, "" when none does.
func (reqs Requirements) Spec() (string, error) {
	var spec string
	for _, req := range reqs {
		if req.spec == "" {
			continue
		}
		parsed, err := extension.ParseMarket(req.spec)
		if err != nil {
			return "", err
		}
		if spec != "" && spec != parsed.String() {
			return "", i18n.Err("hub-extension_model.conflicting_markets")
		}
		spec = parsed.String()
	}
	return spec, nil
}

// Markets are the ids of the markets the packages asking come from, sorted.
func (reqs Requirements) Markets() []string {
	return reqs.distinct(func(req requirement) string { return req.prefer })
}

// Ranges are the version ranges, sorted.
func (reqs Requirements) Ranges() []string {
	return reqs.distinct(func(req requirement) string { return req.version })
}

func (reqs Requirements) distinct(of func(requirement) string) []string {
	var out []string
	for _, req := range reqs {
		if v := of(req); v != "" {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Allow reports whether version of id is in every range.
func (reqs Requirements) Allow(id, version string) bool {
	for _, req := range reqs {
		if !(extension.Dependency{ID: id, Version: req.version}).Allows(version) {
			return false
		}
	}
	return true
}

// Choice is the package picked for one id. The zero Choice is none.
type Choice struct {
	id        string // the one asked for: a market may answer with the package that replaces it
	manifest  *extension.Manifest
	installed bool
	market    extension.MarketRecord
	entry     *extension.MarketEntry
	cantRun   error
}

// Offer is entry of market.
func Offer(market extension.MarketRecord, entry *extension.MarketEntry) Choice {
	return Choice{manifest: entry.Parsed, market: market, entry: entry}
}

// CantRun is no package, because this manager can't run the version in range that exists, or none when why is nil.
func CantRun(why error) Choice { return Choice{cantRun: why} }

// ID is the id the plan asked for. The package that replaces it has another in its manifest.
func (c Choice) ID() string { return c.id }

// Manifest is the package's.
func (c Choice) Manifest() *extension.Manifest { return c.manifest }

// Offered is the market the package comes from and its entry there.
func (c Choice) Offered() (extension.MarketRecord, *extension.MarketEntry) { return c.market, c.entry }

// Plan is what installing one package takes, before anything is downloaded.
type Plan struct {
	root       *extension.Manifest
	choices    map[string]Choice
	unresolved []string
	skipped    map[string]error
}

// Unresolved says what keeps the package from installing.
func (p Plan) Unresolved() []string { return p.unresolved }

// Skipped are the pack members left out because this manager can't run them, by id, with the reason (#52245).
func (p Plan) Skipped() map[string]error { return p.skipped }

// Installs are the ids asked for of what goes in, the package's own included, sorted.
func (p Plan) Installs() []string {
	ids := slices.Sorted(maps.Keys(p.choices))
	return slices.DeleteFunc(ids, func(id string) bool { return p.choices[id].installed })
}

// Candidates are the manifests of Installs, in its order.
func (p Plan) Candidates() []*extension.Manifest {
	var candidates []*extension.Manifest
	for _, id := range p.Installs() {
		candidates = append(candidates, p.choices[id].manifest)
	}
	return candidates
}

// Alone reports whether the package goes in by itself: its preview will have no bundle, nothing unresolved and no member
// left out.
func (p Plan) Alone() bool {
	return len(p.Installs()) == 1 && len(p.unresolved) == 0 && len(p.skipped) == 0
}

// Downloads are what goes in with the package, each after what it needs.
func (p Plan) Downloads() []Choice {
	seen := map[string]bool{}
	var order []Choice
	var walk func(string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		choice, ok := p.choices[id]
		if !ok {
			return
		}
		for _, dep := range choice.manifest.Depends {
			walk(dep.ID)
		}
		for _, member := range choice.manifest.ExtensionPack {
			walk(member.ID)
		}
		if id == p.root.ID || choice.installed {
			return
		}
		order = append(order, choice)
	}
	walk(p.root.ID)
	return order
}

func choiceSignature(choices map[string]Choice) string {
	stable := map[string]string{}
	for id, choice := range choices {
		raw, _ := json.Marshal(choice.manifest)
		stable[id] = fmt.Sprintf("%t/%s/%x", choice.installed, choice.market.ID, sha256.Sum256(raw))
	}
	raw, _ := json.Marshal(stable)
	return string(raw)
}

// Unresolved says in l why id can't install.
func Unresolved(l i18n.Lang, id string, why error) string {
	text := i18n.Localize(why, l)
	if joined, ok := why.(interface{ Unwrap() []error }); ok {
		var parts []string
		for _, err := range joined.Unwrap() {
			parts = append(parts, i18n.Localize(err, l))
		}
		text = strings.Join(parts, i18n.T(l, "hub-extension_model.list_separator"))
	}
	return i18n.T(l, "hub-extension_model.unresolved", i18n.Args{"id": id, "why": text})
}

// emptyPacks are the packs in choices that bring nothing: each member is in skipped or is such a pack itself.
func emptyPacks(choices map[string]Choice, skipped map[string]error) map[string]bool {
	empty := map[string]bool{}
	for found := true; found; {
		found = false
		for id, choice := range choices {
			if empty[id] || !choice.manifest.IsPack() || slices.ContainsFunc(choice.manifest.ExtensionPack, func(m extension.PackMember) bool {
				return skipped[m.ID] == nil && !empty[m.ID]
			}) {
				continue
			}
			empty[id], found = true, true
		}
	}
	return empty
}

// Choose picks what installs with root and says what is unresolved. Only a member that is not installed and that no
// extension depends on can be left out; any other is unresolved, and so is everything skipped when root would bring
// nothing. market is the one root comes from, and find picks a version of id that meets every requirement.
//
// It picks the whole reachable graph before anything is downloaded. When a version changes, it collects the constraints
// again and drops the old candidate's dependencies.
func Choose(ctx context.Context, l i18n.Lang, root *extension.Manifest, market string, registered []*extension.Extension,
	find func(id string, reqs Requirements) (Choice, error)) Plan {
	installed := map[string]*extension.Extension{}
	for _, p := range registered {
		installed[p.Record.ID] = p
	}
	var unresolved []string // of the last round
	choices := map[string]Choice{root.ID: {manifest: root}}
	for round := 0; round < planningRounds; round++ {
		if err := ctx.Err(); err != nil {
			return Plan{root: root, choices: choices, unresolved: []string{err.Error()}}
		}
		requirements := map[string]Requirements{}
		visited := map[string]int{}
		var walk func(string, int)
		walk = func(id string, depth int) {
			if old, ok := visited[id]; ok && old <= depth {
				return
			}
			visited[id] = depth
			choice, ok := choices[id]
			if !ok {
				if p := installed[id]; p != nil {
					choice = Choice{manifest: p.Full, installed: true}
				} else {
					return
				}
			}
			prefer := choice.market.ID
			if id == root.ID {
				prefer = market
			} else if choice.installed {
				prefer = extension.FromMarket(installed[id].Record.Origin)
			}
			add := func(child, version, spec string, member bool) {
				requirements[child] = append(requirements[child], requirement{version, spec, prefer, depth + 1, member})
				walk(child, depth+1)
			}
			for _, dep := range choice.manifest.Depends {
				add(dep.ID, dep.Version, "", false)
			}
			for _, member := range choice.manifest.ExtensionPack {
				add(member.ID, member.Version, member.Market, true)
			}
		}
		walk(root.ID, 0)
		next := map[string]Choice{root.ID: {manifest: root}}
		skipped := map[string]error{}
		// Starts empty each round: what an earlier round could not resolve may no longer be needed.
		var failures []string
		fail := func(id string, why error) { failures = append(failures, Unresolved(l, id, why)) }
		leaveOut := func(id string, why error) {
			if installed[id] != nil || slices.ContainsFunc(requirements[id], func(req requirement) bool { return !req.member }) {
				fail(id, why)
			} else {
				skipped[id] = why
			}
		}
		for _, id := range slices.Sorted(maps.Keys(requirements)) {
			reqs := requirements[id]
			if _, err := reqs.Spec(); err != nil {
				fail(id, err)
				continue
			}
			if id == root.ID {
				if !reqs.Allow(id, root.Version) {
					fail(id, i18n.Err("hub-extension_model.root_version_constraint"))
				}
				continue
			}
			if p := installed[id]; p != nil && (p.Record.Source != extension.SourceInstalled || reqs.Allow(id, p.Record.Version)) {
				next[id] = Choice{manifest: p.Full, installed: true}
				continue
			}
			if !slices.ContainsFunc(reqs, func(req requirement) bool { return req.depth <= maxDepth }) {
				fail(id, i18n.Err("hub-extension_model.too_deep"))
				continue
			}
			choice, err := find(id, reqs)
			if choice.cantRun != nil {
				leaveOut(id, choice.cantRun)
				continue
			}
			if err != nil {
				fail(id, err)
				continue
			}
			choice.id = id
			next[id] = choice
		}
		if choiceSignature(next) == choiceSignature(choices) {
			empty := emptyPacks(next, skipped)
			for _, id := range slices.Sorted(maps.Keys(empty)) {
				if id != root.ID && !next[id].installed {
					delete(next, id)
					leaveOut(id, i18n.Err("hub-extension_model.empty_pack"))
				}
			}
			if empty[root.ID] {
				for _, id := range slices.Sorted(maps.Keys(skipped)) {
					fail(id, skipped[id])
				}
				skipped = nil
			}
			return Plan{root, next, failures, skipped}
		}
		choices, unresolved = next, failures
	}
	return Plan{root: root, choices: choices, unresolved: append(unresolved, i18n.T(l, "hub-extension_model.unstable_plan"))}
}
