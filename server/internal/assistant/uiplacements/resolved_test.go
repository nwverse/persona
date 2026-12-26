package uiplacements_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

func TestResolveDomainConstructorsAndGuards(t *testing.T) {
	for _, host := range []string{"web", "ios", "macos", "android", "harmony"} {
		domaintest.Ok(t, uiplacements.ParseHost(host))
	}
	for _, invalid := range []string{"", "desktop", "web:regular"} {
		domaintest.Fails(t, uiplacements.ParseHost(invalid))
	}

	for _, rule := range []string{"overflow", "content", "truncate", "protected_total", "none"} {
		domaintest.Ok(t, uiplacements.ParseCountRule(rule))
	}
	for _, invalid := range []string{"", "unknown", "limit"} {
		domaintest.Fails(t, uiplacements.ParseCountRule(invalid))
	}

	region := domaintest.Ok(t, uiplacements.ParseKey("core/agents.history-actions"))
	entryID := domaintest.Ok(t, uiplacements.ParseKey("core/agents.history-filter"))
	rule := domaintest.Ok(t, uiplacements.ParseCountRule("overflow"))
	loc := uiplacements.NewLocation(uiplacements.ParseScope("web:regular"), region)

	// Invalid visibility rejected for released entry.
	badVis := uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("future")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())
	domaintest.Fails(t, uiplacements.NewReleasedEntry(entryID, badVis))

	goodVis := uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())
	entry := domaintest.Ok(t, uiplacements.NewReleasedEntry(entryID, goodVis))

	// Invalid scope or zero count rule rejected for released target.
	var zeroRule uiplacements.CountRule
	domaintest.Fails(t, uiplacements.NewReleasedTarget(loc, opt.None[uiplacements.Label](), zeroRule))
	domaintest.Fails(t, uiplacements.NewReleasedTarget(
		uiplacements.NewLocation(uiplacements.ParseScope("bad scope"), region),
		opt.None[uiplacements.Label](),
		rule,
	))

	target := domaintest.Ok(t, uiplacements.NewReleasedTarget(loc, opt.None[uiplacements.Label](), rule))
	var emptyStyle uiplacements.Style

	// Duplicate entry in one released region is rejected.
	domaintest.Fails(t, uiplacements.RestoreReleasedRegion(target, emptyStyle, []uiplacements.ReleasedEntry{entry, entry}))
	releasedRegion := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(target, emptyStyle, []uiplacements.ReleasedEntry{entry}))

	// Duplicate (scope, region, mount) in catalog is rejected; distinct mounts on same (scope, region) are accepted.
	domaintest.Fails(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{releasedRegion, releasedRegion}))
	menuTarget := domaintest.Ok(t, uiplacements.NewReleasedTarget(loc, opt.Some(uiplacements.ParseLabel("context_menu")), rule))
	menuRegion := domaintest.Ok(t, uiplacements.RestoreReleasedRegion(menuTarget, emptyStyle, []uiplacements.ReleasedEntry{entry}))
	catalog := domaintest.Ok(t, uiplacements.RestoreReleasedCatalog([]uiplacements.ReleasedRegion{releasedRegion, menuRegion}))

	// Zero host fails Resolve; valid host succeeds.
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-1", "mgr-1"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("r1"))
	digest := domaintest.Ok(t, uiplacements.ParseDigest("d1"))
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	layout := uiplacements.NewLayout(owner, rev, emptySheet, emptySheet)
	rec := uiplacements.NewRecommendation(digest, emptySheet, emptyChoices)

	var zeroHost uiplacements.Host
	domaintest.Fails(t, uiplacements.Resolve(layout, rec, catalog, zeroHost))
	domaintest.Ok(t, uiplacements.Resolve(layout, rec, catalog, domaintest.Ok(t, uiplacements.ParseHost("web"))))
}
