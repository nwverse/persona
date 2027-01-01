package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Pick the whole reachable graph first, then download packages. When a version changes, collect the constraints again
// and drop the old candidate's dependencies.
type bundleRequirement struct {
	version, spec, prefer string
	depth                 int
	member                bool // a pack lists it, rather than an extension depending on it
}
type bundleChoice struct {
	manifest  *extension.Manifest
	installed bool
	market    extension.MarketRecord
	entry     *extension.MarketEntry
	cantRun   error // beside an error: a version in range exists, but this manager can't run it
}

const bundlePlanningRounds = 128

func choiceSignature(choices map[string]bundleChoice) string {
	stable := map[string]string{}
	for id, choice := range choices {
		raw, _ := json.Marshal(choice.manifest)
		stable[id] = fmt.Sprintf("%t/%s/%x", choice.installed, choice.market.ID, sha256.Sum256(raw))
	}
	raw, _ := json.Marshal(stable)
	return string(raw)
}

func (h *Manager) bundleUnresolved(ctx context.Context, id string, why error) string {
	l := h.contextLang(ctx)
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

func bundleMarketSpec(requirements []bundleRequirement) (string, error) {
	var spec string
	for _, req := range requirements {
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

// emptyPacks are the packs in choices that bring nothing: each member is in skipped or is such a pack itself.
func emptyPacks(choices map[string]bundleChoice, skipped map[string]error) map[string]bool {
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

// chooseBundle picks what installs with root and says what is unresolved. skipped are the pack members left out because
// this manager can't run them, with the reason (#52245). Only a member that is not installed and that no extension
// depends on can be left out; any other is unresolved, and so is everything skipped when root would bring nothing.
func (h *Manager) chooseBundle(ctx context.Context, root *extension.Manifest, market string) (_ map[string]bundleChoice, failures []string, skipped map[string]error) {
	installed := map[string]*extension.Extension{}
	for _, p := range h.extensions.reg.DependencyOrder() {
		installed[p.Record.ID] = p
	}
	choices := map[string]bundleChoice{root.ID: {manifest: root}}
	for round := 0; round < bundlePlanningRounds; round++ {
		if err := ctx.Err(); err != nil {
			return choices, []string{err.Error()}, nil
		}
		requirements := map[string][]bundleRequirement{}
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
					choice = bundleChoice{manifest: p.Full, installed: true}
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
				requirements[child] = append(requirements[child], bundleRequirement{version, spec, prefer, depth + 1, member})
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
		next := map[string]bundleChoice{root.ID: {manifest: root}}
		failures, skipped = nil, map[string]error{}
		leaveOut := func(id string, why error) {
			if installed[id] != nil || slices.ContainsFunc(requirements[id], func(req bundleRequirement) bool { return !req.member }) {
				failures = append(failures, h.bundleUnresolved(ctx, id, why))
			} else {
				skipped[id] = why
			}
		}
		for _, id := range slices.Sorted(maps.Keys(requirements)) {
			reqs := requirements[id]
			if _, err := bundleMarketSpec(reqs); err != nil {
				failures = append(failures, h.bundleUnresolved(ctx, id, err))
				continue
			}
			allows := func(version string) bool {
				for _, req := range reqs {
					if !(extension.Dependency{ID: id, Version: req.version}).Allows(version) {
						return false
					}
				}
				return true
			}
			if id == root.ID {
				if !allows(root.Version) {
					failures = append(failures, h.bundleUnresolved(ctx, id, i18n.Err("hub-extension_model.root_version_constraint")))
				}
				continue
			}
			if p := installed[id]; p != nil && (p.Record.Source != extension.SourceInstalled || allows(p.Record.Version)) {
				next[id] = bundleChoice{manifest: p.Full, installed: true}
				continue
			}
			inRange := false
			for _, req := range reqs {
				inRange = inRange || req.depth <= bundleDepth
			}
			if !inRange {
				failures = append(failures, h.bundleUnresolved(ctx, id, i18n.Err("hub-extension_model.too_deep")))
				continue
			}
			choice, err := h.findBundleChoice(id, reqs, market)
			if choice.cantRun != nil {
				leaveOut(id, choice.cantRun)
				continue
			}
			if err != nil {
				failures = append(failures, h.bundleUnresolved(ctx, id, err))
				continue
			}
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
					failures = append(failures, h.bundleUnresolved(ctx, id, skipped[id]))
				}
				skipped = nil
			}
			return next, failures, skipped
		}
		choices = next
	}
	return choices, append(failures, i18n.T(h.contextLang(ctx), "hub-extension_model.unstable_plan")), nil
}

func (h *Manager) findBundleChoice(id string, requirements []bundleRequirement, rootMarket string) (bundleChoice, error) {
	spec, err := bundleMarketSpec(requirements)
	if err != nil {
		return bundleChoice{}, err
	}
	preferences := map[string]bool{}
	var ranges []string
	for _, req := range requirements {
		if req.prefer != "" {
			preferences[req.prefer] = true
		}
		if req.version != "" && !slices.Contains(ranges, req.version) {
			ranges = append(ranges, req.version)
		}
	}
	slices.Sort(ranges)
	ms := h.marketsState()
	ms.mu.Lock()
	var order []string
	if spec != "" {
		if state := ms.withSpec(spec); state != nil {
			order = append(order, state.rec.ID)
		}
	} else {
		if rootMarket != "" && ms.byID[rootMarket] != nil {
			order = append(order, rootMarket)
		}
		for _, mid := range slices.Sorted(maps.Keys(preferences)) {
			if ms.byID[mid] != nil && !slices.Contains(order, mid) {
				order = append(order, mid)
			}
		}
		for _, mid := range slices.Sorted(maps.Keys(ms.byID)) {
			if !slices.Contains(order, mid) {
				order = append(order, mid)
			}
		}
	}
	ms.mu.Unlock()
	if len(order) == 0 {
		if spec != "" {
			return bundleChoice{}, i18n.Err("hub-extension_model.market_not_registered", i18n.Args{"spec": spec})
		}
		return bundleChoice{}, i18n.Err("hub-extension_model.not_in_markets")
	}
	var last, cantRun error
	for _, mid := range order {
		rec, entry, err := h.marketEntry(mid, id)
		if err == nil {
			err = entry.EngineProblem(h.build.Number)
		}
		if err != nil {
			last = err
			continue
		}
		allowed := true
		for _, req := range requirements {
			allowed = allowed && (extension.Dependency{ID: id, Version: req.version}).Allows(entry.Parsed.Version)
		}
		if !allowed {
			continue
		}
		if err := h.cantRunHere(entry.Parsed); err != nil {
			last, cantRun = err, err
			continue
		}
		return bundleChoice{manifest: entry.Parsed, market: rec, entry: entry}, nil
	}
	return bundleChoice{cantRun: cantRun}, errors.Join(i18n.Err("hub-extension_model.all_version_constraints", i18n.Args{"ranges": strings.Join(ranges, " / ")}), last)
}

func (h *Manager) extensionPlanCandidates(ctx context.Context, root *extension.Manifest, market string) []*extension.Manifest {
	if h.marketStore() == nil {
		return nil
	}
	choices, unresolved, _ := h.chooseBundle(ctx, root, market)
	if len(unresolved) > 0 {
		return nil
	}
	var candidates []*extension.Manifest
	for _, id := range slices.Sorted(maps.Keys(choices)) {
		if choice := choices[id]; !choice.installed {
			candidates = append(candidates, choice.manifest)
		}
	}
	return candidates
}

func (h *Manager) guardExtensionPlan(ctx context.Context, previews []*extension.Preview) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, pv := range previews {
		if claimsMail(pv.Manifest) && (pv.Market == "" || !mailHandoff(pv.Manifest)) {
			return nil, extension.ErrIdentity
		}
		if claimsGitHub(pv.Manifest) && (pv.Market == "" || !githubHandoff(pv.Manifest)) {
			return nil, extension.ErrIdentity
		}
		if h.breaksPackageContract(pv.Manifest, pv.Market != "") {
			return nil, extension.ErrIdentity
		}
	}
	if !slices.ContainsFunc(previews, func(pv *extension.Preview) bool { return pv.Market != "" }) {
		return nil, nil
	}
	for _, pv := range previews {
		if pv.RenameFrom != "" {
			if err := h.checkRenameNodeCapabilities(ctx, h.extensions.reg.SnapshotExact(pv.RenameFrom)); err != nil {
				return nil, err
			}
		}
	}
	ms := h.marketsState()
	ms.mu.Lock()
	fail := func(err error) (func(), error) { ms.mu.Unlock(); return nil, err }
	for _, pv := range previews {
		if pv.Market == "" {
			continue
		}
		rec, entry, err := marketEntryLocked(ms, pv.Market, pv.Manifest.ID)
		if err != nil {
			return fail(err)
		}
		if err := entry.EngineProblem(h.build.Number); err != nil {
			return fail(err)
		}
		if old := h.extensions.reg.SnapshotExact(pv.Manifest.ID); old != nil && (h.extensions.reg.CanHandoffBuiltin(pv.Manifest.ID) || old.Record.BuiltinPredecessor) {
			d := h.extensions.handoffDecision(old, entry.Parsed)
			if d.block != nil {
				return fail(d.block)
			}
			if d.revisions != nil {
				pkg := entry.PackageFor(extension.Platform())
				if pkg == nil || pkg.SHA256 != pv.PackageSHA256 || entry.VerifiedProvenance(rec) != extension.OfficialSigned() ||
					!maps.Equal(pv.HandoffSettings, d.revisions) {
					return fail(extension.ErrSettingsMoved)
				}
			}
			if !h.builtinMarketUpgradePolicy(rec, entry, false) || !extension.ManifestsEqual(entry.Parsed, pv.Manifest) {
				return fail(i18n.Err("extension-identity.invalid"))
			}
		}
		if pv.RenameFrom != "" {
			old := h.extensions.reg.SnapshotExact(pv.RenameFrom)
			target := h.extensions.reg.Snapshot(pv.Manifest.ID)
			if entry.Parsed.ID != pv.Manifest.ID || entry.Replaces != pv.RenameFrom || old == nil || old.Record.Source != extension.SourceInstalled || old.Record.Origin != "market:"+pv.Market+"/"+pv.RenameFrom || (target != nil && target.Record.StorageKey() != old.Record.StorageKey()) {
				return fail(i18n.Err("extension-identity.invalid"))
			}
		}
		if (pv.Manifest.ID == githubwire.ID || pv.Manifest.ID == mailID || h.packageContract(pv.Manifest.ID) != nil) && pv.VerifiedProvenance(rec) != extension.OfficialSigned() {
			return fail(extension.ErrIdentity)
		}
		if !pv.VerifiedProvenance(rec).Valid() {
			return fail(i18n.Err("hub-extension_model.market_trust_changed"))
		}
	}
	return ms.mu.Unlock, nil
}

// bundlePlan is what installing one package from a market takes, before anything is downloaded.
type bundlePlan struct {
	choices    map[string]bundleChoice
	candidates []*extension.Manifest // what goes in, the package itself included
	unresolved []string
	skipped    map[string]error // pack members this manager can't run
	graphErr   error
}

// alone reports whether the package goes in by itself: its preview will have no bundle, nothing unresolved and no member
// left out.
func (plan bundlePlan) alone() bool {
	return len(plan.candidates) == 1 && len(plan.unresolved) == 0 && len(plan.skipped) == 0 && plan.graphErr == nil
}

func (h *Manager) planBundle(ctx context.Context, root *extension.Manifest, market string) bundlePlan {
	var plan bundlePlan
	plan.choices, plan.unresolved, plan.skipped = h.chooseBundle(ctx, root, market)
	for _, id := range slices.Sorted(maps.Keys(plan.choices)) {
		if choice := plan.choices[id]; !choice.installed {
			plan.candidates = append(plan.candidates, choice.manifest)
		}
	}
	plan.graphErr = h.extensions.reg.ValidateDependencyGraph(plan.candidates...)
	return plan
}

func (h *Manager) stageBundle(ctx context.Context, pv *extension.Preview, market string) {
	reg := h.extensions.reg
	plan := h.planBundle(ctx, pv.Manifest, market)
	choices, candidates, graphErr := plan.choices, plan.candidates, plan.graphErr
	pv.Unresolved = append(pv.Unresolved, plan.unresolved...)
	l := h.contextLang(ctx)
	for _, id := range slices.Sorted(maps.Keys(plan.skipped)) {
		pv.SkippedMembers = append(pv.SkippedMembers, id)
		pv.Warnings = append(pv.Warnings, i18n.T(l, "hub-extension_model.skipped_member", i18n.Args{"id": id, "why": i18n.Localize(plan.skipped[id], l)}))
	}
	if graphErr != nil {
		pv.Unresolved = append(pv.Unresolved, graphErr.Error())
	}
	seen := map[string]bool{}
	var order []string
	var walk func(string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		choice, ok := choices[id]
		if !ok {
			return
		}
		for _, dep := range choice.manifest.Depends {
			walk(dep.ID)
		}
		for _, member := range choice.manifest.ExtensionPack {
			walk(member.ID)
		}
		if id == pv.Manifest.ID || choice.installed {
			return
		}
		order = append(order, id)
	}
	walk(pv.Manifest.ID)
	// Every member is downloaded and checked at the same time (a pack of three took three downloads one after the
	// other, #3277); they join the bundle in dependency order.
	members := make([]*extension.Preview, len(order))
	why := make([]string, len(order))
	var wg sync.WaitGroup
	for i, id := range order {
		choice := choices[id]
		mk, err := h.market(choice.market)
		if err != nil {
			why[i] = h.bundleUnresolved(ctx, id, err)
			continue
		}
		upgrade := ""
		if old := reg.Snapshot(id); old != nil && old.Record.Source == extension.SourceInstalled {
			upgrade = id
		}
		var extra []*extension.Manifest
		if graphErr == nil {
			extra = candidates
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			member, err := reg.PreviewMarket(ctx, mk, choice.market.ID, choice.entry, upgrade, extra...)
			switch {
			case err != nil:
				why[i] = h.bundleUnresolved(ctx, id, err)
			case !extension.ManifestsEqual(choice.manifest, member.Manifest):
				reg.Discard(member.ID)
				why[i] = h.bundleUnresolved(ctx, id, i18n.Err("hub-extension_model.download_plan_mismatch"))
			default:
				members[i] = member
			}
		}()
	}
	wg.Wait()
	for i := range order {
		if members[i] == nil {
			pv.Unresolved = append(pv.Unresolved, why[i])
			continue
		}
		pv.Bundle = append(pv.Bundle, members[i])
	}
}
