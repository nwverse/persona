package extmgr

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/bundleplan"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// chooseBundle picks what installs with root from market, before anything is downloaded.
func (h *Manager) chooseBundle(ctx context.Context, root *extension.Manifest, market string) bundleplan.Plan {
	return bundleplan.Choose(ctx, h.contextLang(ctx), root, market, h.extensions.reg.DependencyOrder(),
		func(id string, reqs bundleplan.Requirements) (bundleplan.Choice, error) {
			return h.findBundleChoice(id, reqs, market)
		})
}

func (h *Manager) findBundleChoice(id string, reqs bundleplan.Requirements, rootMarket string) (bundleplan.Choice, error) {
	spec, err := reqs.Spec()
	if err != nil {
		return bundleplan.Choice{}, err
	}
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
		for _, mid := range reqs.Markets() {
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
			return bundleplan.Choice{}, i18n.Err("hub-extension_model.market_not_registered", i18n.Args{"spec": spec})
		}
		return bundleplan.Choice{}, i18n.Err("hub-extension_model.not_in_markets")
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
		if !reqs.Allow(id, entry.Parsed.Version) {
			continue
		}
		if err := h.cantRunHere(entry.Parsed); err != nil {
			last, cantRun = err, err
			continue
		}
		return bundleplan.Offer(rec, entry), nil
	}
	return bundleplan.CantRun(cantRun), errors.Join(i18n.Err("hub-extension_model.all_version_constraints", i18n.Args{"ranges": strings.Join(reqs.Ranges(), " / ")}), last)
}

func (h *Manager) extensionPlanCandidates(ctx context.Context, root *extension.Manifest, market string) []*extension.Manifest {
	if h.marketStore() == nil {
		return nil
	}
	plan := h.chooseBundle(ctx, root, market)
	if len(plan.Unresolved()) > 0 {
		return nil
	}
	return plan.Candidates()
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

// installsAlone reports whether root goes in by itself, with nothing for the owner to see about other packages.
func (h *Manager) installsAlone(ctx context.Context, root *extension.Manifest, market string) bool {
	plan := h.chooseBundle(ctx, root, market)
	return plan.Alone() && h.extensions.reg.ValidateDependencyGraph(plan.Candidates()...) == nil
}

func (h *Manager) stageBundle(ctx context.Context, pv *extension.Preview, market string) {
	reg := h.extensions.reg
	plan := h.chooseBundle(ctx, pv.Manifest, market)
	candidates, skipped := plan.Candidates(), plan.Skipped()
	graphErr := reg.ValidateDependencyGraph(candidates...)
	pv.Unresolved = append(pv.Unresolved, plan.Unresolved()...)
	l := h.contextLang(ctx)
	for _, id := range slices.Sorted(maps.Keys(skipped)) {
		pv.SkippedMembers = append(pv.SkippedMembers, id)
		pv.Warnings = append(pv.Warnings, i18n.T(l, "hub-extension_model.skipped_member", i18n.Args{"id": id, "why": i18n.Localize(skipped[id], l)}))
	}
	if graphErr != nil {
		pv.Unresolved = append(pv.Unresolved, graphErr.Error())
	}
	order := plan.Downloads()
	// Every member is downloaded and checked at the same time (a pack of three took three downloads one after the
	// other, #3277); they join the bundle in dependency order.
	members := make([]*extension.Preview, len(order))
	why := make([]string, len(order))
	var wg sync.WaitGroup
	for i, choice := range order {
		id := choice.ID()
		rec, entry := choice.Offered()
		mk, err := h.market(rec)
		if err != nil {
			why[i] = bundleplan.Unresolved(l, id, err)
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
			member, err := reg.PreviewMarket(ctx, mk, rec.ID, entry, upgrade, extra...)
			switch {
			case err != nil:
				why[i] = bundleplan.Unresolved(l, id, err)
			case !extension.ManifestsEqual(choice.Manifest(), member.Manifest):
				reg.Discard(member.ID)
				why[i] = bundleplan.Unresolved(l, id, i18n.Err("hub-extension_model.download_plan_mismatch"))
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
