package uiplacementsadapt

import (
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// ReleasedSource supplies the frozen released behavior for a host across all of its form factors.
// Catalog task C implements this seam; before it lands, callers leave it nil or inject test catalogs.
type ReleasedSource interface {
	ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket
}

type releasedCacheKey struct {
	source ReleasedSource
	host   assistantwire.UIPlacementHost
}

var (
	releasedCatalogMu    sync.RWMutex
	releasedCatalogCache = map[releasedCacheKey]uiplacements.ReleasedCatalog{}
)

func comparableReleasedKey(released ReleasedSource, host assistantwire.UIPlacementHost) (key releasedCacheKey, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	key = releasedCacheKey{source: released, host: host}
	_ = key == key
	return key, true
}

func cachedReleasedCatalog(released ReleasedSource, host assistantwire.UIPlacementHost) (catalog uiplacements.ReleasedCatalog, err error) {
	key, comparable := comparableReleasedKey(released, host)
	if !comparable {
		return decodeReleasedCatalog(released.ReleasedForHost(host))
	}
	releasedCatalogMu.RLock()
	catalog, ok := releasedCatalogCache[key]
	releasedCatalogMu.RUnlock()
	if ok {
		return catalog, nil
	}
	decoded, err := decodeReleasedCatalog(released.ReleasedForHost(host))
	if err != nil {
		return catalog, err
	}
	releasedCatalogMu.Lock()
	if existing, exists := releasedCatalogCache[key]; exists {
		decoded = existing
	} else {
		releasedCatalogCache[key] = decoded
	}
	releasedCatalogMu.Unlock()
	return decoded, nil
}

// ReadResolved extends Read with the server-resolved effective layout for every form factor of host.
// It fails closed if the released catalog seam is nil or the host is invalid.
func ReadResolved(current Record, recommendation assistantwire.UIPlacementRecommendation, host assistantwire.UIPlacementHost, released ReleasedSource) (assistantwire.UIPlacementState, error) {
	if released == nil {
		return assistantwire.UIPlacementState{}, errors.New("UI placements: released catalog unavailable")
	}
	parsedHost, failure := outcome.Unpack(uiplacements.ParseHost(string(host)))
	if failure != nil {
		return assistantwire.UIPlacementState{}, failureError("host", failure)
	}
	state, layout, rec, err := readDecoded(current, recommendation)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	catalog, err := cachedReleasedCatalog(released, host)
	if err != nil {
		return assistantwire.UIPlacementState{}, err
	}
	view, failure := outcome.Unpack(uiplacements.Resolve(layout, rec, catalog, parsedHost))
	if failure != nil {
		return assistantwire.UIPlacementState{}, failureError("resolve", failure)
	}
	resolved := resolvedViewToWire(view)
	if current.EntryPresentation && !current.ComposerSlots {
		resolved = legacyResolvedComposerSlots(resolved)
	}
	state.Resolved = resolved
	return state, nil
}

func decodeReleasedCatalog(rows []assistantwire.UIPlacementResolvedBucket) (catalog uiplacements.ReleasedCatalog, err error) {
	d := decoder{}
	regions := make([]uiplacements.ReleasedRegion, 0, len(rows))
	for _, row := range rows {
		where := d.location(row.Scope, row.RegionID)
		mount := opt.None[uiplacements.Label]()
		if row.Mount != "" {
			mount = opt.Some(uiplacements.ParseLabel(row.Mount.String()))
		}
		rule := read(&d, uiplacements.ParseCountRule(string(row.CountRule)))
		if d.err != nil {
			return catalog, d.err
		}
		target := read(&d, uiplacements.NewReleasedTarget(where, mount, rule))
		limit := opt.None[uiplacements.Limit]()
		if row.Limit != nil {
			limit = opt.Some(read(&d, uiplacements.ParseLimit(*row.Limit)))
		}
		variant := opt.None[uiplacements.Label]()
		if row.Variant != "" {
			variant = opt.Some(uiplacements.ParseLabel(row.Variant.String()))
		}
		style := uiplacements.NewStyle(limit, variant, d.indent(row.Indent))
		entries := make([]uiplacements.ReleasedEntry, 0, len(row.Entries))
		for _, entry := range row.Entries {
			id := read(&d, uiplacements.ParseKey(entry.ID.String()))
			if d.err != nil {
				return catalog, d.err
			}
			vis := opt.None[uiplacements.Visibility]()
			if entry.Visibility != "" {
				vis = opt.Some(uiplacements.ParseVisibility(string(entry.Visibility)))
			}
			slot := opt.None[uiplacements.Slot]()
			if entry.Slot != "" {
				slot = opt.Some(read(&d, uiplacements.ParseSlot(canonicalComposerSlot(row.RegionID, entry.ID, entry.Slot).String())))
			}
			ev := opt.None[uiplacements.EntryVariant]()
			if entry.Variant != "" {
				ev = opt.Some(read(&d, uiplacements.ParseEntryVariant(entry.Variant.String())))
			}
			if d.err != nil {
				return catalog, d.err
			}
			entries = append(entries, read(&d, uiplacements.NewReleasedEntry(id, uiplacements.NewEntryPresentation(vis, slot, ev))))
			if d.err != nil {
				return catalog, d.err
			}
		}
		regions = append(regions, read(&d, uiplacements.RestoreReleasedRegion(target, style, entries)))
		if d.err != nil {
			return catalog, d.err
		}
	}
	catalog = read(&d, uiplacements.RestoreReleasedCatalog(regions))
	if d.err != nil {
		return catalog, d.err
	}
	return catalog, nil
}

func legacyResolvedComposerSlots(buckets []assistantwire.UIPlacementResolvedBucket) []assistantwire.UIPlacementResolvedBucket {
	for i := range buckets {
		switch buckets[i].RegionID {
		case composerActions, composerStatus, composerTrailing:
		default:
			continue
		}
		for j := range buckets[i].Entries {
			if slot := buckets[i].Entries[j].Slot; slot == composerLeftSlot || slot == composerRightSlot {
				buckets[i].Entries[j].Slot = legacyComposerSlot
			}
		}
	}
	return buckets
}

// Read prepares the canonical layout and its effective buckets from one committed setting.
func Read(current Record, recommendation assistantwire.UIPlacementRecommendation) (assistantwire.UIPlacementState, error) {
	state, _, _, err := readDecoded(current, recommendation)
	return state, err
}

func readDecoded(current Record, recommendation assistantwire.UIPlacementRecommendation) (state assistantwire.UIPlacementState, layout uiplacements.Layout, rec uiplacements.Recommendation, err error) {
	row, layout, err := decodeRow(current)
	if err != nil {
		return state, layout, rec, err
	}
	rec, err = readRecommendation(recommendation)
	if err != nil {
		return state, layout, rec, err
	}
	state = assistantwire.UIPlacementState{
		Layout: row.Value().receipt(current.EntryPresentation, current.ComposerSlots), Recommendation: recommendation, Effective: []assistantwire.UIPlacementBucket{},
		ProtectedUndo: ProtectedUndoProjection(row.Value()),
	}
	projectTimelineMembership(&state.Layout, current.IncludeTimeline)
	scopes := projectionScopes(state.Layout, recommendation)
	if current.IncludeTimeline {
		scopes = timelineProjectionScopes(scopes, state.Layout.Timeline, recommendation.Timeline)
	}
	for _, scope := range scopes {
		view, failure := outcome.Unpack(uiplacements.Project(layout, rec, uiplacements.ParseScope(string(scope))))
		if failure == nil {
			state.Effective = append(state.Effective, sheetToWire(view)...)
		}
		// Scopes this domain version cannot project remain in the accepted layout and stored row.
		if !current.IncludeTimeline {
			continue
		}
		timelineView, failure := outcome.Unpack(uiplacements.ProjectLayoutTimeline(layout, rec, uiplacements.ParseScope(string(scope))))
		if failure != nil {
			continue
		}
		visitor := effectiveTimelineVisitor{value: assistantwire.UIPlacementTimelineBucket{Scope: scope}}
		timelineView.Accept(&visitor)
		state.EffectiveTimeline = append(state.EffectiveTimeline, visitor.value)
	}
	row.Value().effectiveComposer(state.Effective, current.EntryPresentation)
	if current.EntryPresentation && !current.ComposerSlots {
		state.Recommendation.Baseline = legacyComposerSlots(state.Recommendation.Baseline)
		state.Effective = legacyComposerSlots(state.Effective)
	}
	return state, layout, rec, nil
}

// timelineProjectionScopes adds every scope named by accepted or recommended timeline buckets without changing the
// inherited global, form-factor and client order already produced by projectionScopes.
func timelineProjectionScopes(scopes []assistantwire.UIPlacementScope, section *assistantwire.UIPlacementTimelineSection, recommendation *assistantwire.UIPlacementTimelineRecommendation) []assistantwire.UIPlacementScope {
	seen := make(map[assistantwire.UIPlacementScope]bool, len(scopes))
	for _, scope := range scopes {
		seen[scope] = true
	}
	add := func(buckets []assistantwire.UIPlacementTimelineBucket) {
		for _, bucket := range buckets {
			if bucket.Scope == "" || seen[bucket.Scope] {
				continue
			}
			seen[bucket.Scope] = true
			scopes = append(scopes, bucket.Scope)
		}
	}
	if section != nil {
		add(section.Baseline)
		add(section.Overrides)
	}
	if recommendation != nil {
		add(recommendation.Baseline)
	}
	return scopes
}

type effectiveTimelineVisitor struct {
	value assistantwire.UIPlacementTimelineBucket
}

func (v *effectiveTimelineVisitor) VisitTimelinePosition(class uiplacements.TimelineClass, position uiplacements.TimelinePosition, _ uiplacements.Scope) {
	entry := assistantwire.UIPlacementTimelineEntry{ClassID: assistantwire.UIPlacementTimelineClassID(class.Wire())}
	if raw := position.Wire(); raw != "" {
		entry.Position = assistantwire.UIPlacementTimelinePosition(raw)
	}
	v.value.Entries = append(v.value.Entries, entry)
}

func (v *effectiveTimelineVisitor) VisitTimelineDisclosure(_ uiplacements.TimelineClass, value uiplacements.TimelineDisclosure, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.InitialDisclosure = assistantwire.UIPlacementTimelineDisclosure(raw)
	}
}

func (v *effectiveTimelineVisitor) VisitTimelineGrouping(_ uiplacements.TimelineClass, value uiplacements.TimelineGrouping, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.Grouping = assistantwire.UIPlacementTimelineGrouping(raw)
	}
}

func (v *effectiveTimelineVisitor) VisitTimelineStyle(_ uiplacements.TimelineClass, value uiplacements.TimelineStyle, _ uiplacements.Scope) {
	if raw := value.Wire(); raw != "" {
		v.value.Style = assistantwire.UIPlacementTimelineStyle(raw)
	}
}

func (row storedLayout) receipt(unified, composerSlots bool) assistantwire.UIPlacementLayout {
	layout := row.layout(unified)
	if !unified {
		legacyPresentation(layout.Baseline)
		legacyPresentation(layout.Overrides)
	} else if !composerSlots {
		layout.Baseline = legacyComposerSlots(layout.Baseline)
		layout.Overrides = legacyComposerSlots(layout.Overrides)
	}
	return layout
}

func projectionScopes(layout assistantwire.UIPlacementLayout, recommendation assistantwire.UIPlacementRecommendation) []assistantwire.UIPlacementScope {
	// Shared projections also serve clients that have yet to edit their own scope. Materialize any other scope
	// named by the layout or recommendation and let the domain decide whether it can be projected.
	scopes := []assistantwire.UIPlacementScope{"global", "compact", "regular"}
	seen := make(map[assistantwire.UIPlacementScope]bool, len(scopes))
	for _, scope := range scopes {
		seen[scope] = true
	}
	add := func(scope assistantwire.UIPlacementScope) {
		if !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
	}
	for _, buckets := range [][]assistantwire.UIPlacementBucket{layout.Baseline, layout.Overrides, recommendation.Baseline} {
		for _, bucket := range buckets {
			add(bucket.Scope)
		}
	}
	for _, choice := range recommendation.VariantChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.EntryChoices {
		add(choice.Scope)
	}
	for _, choice := range recommendation.IndentChoices {
		add(choice.Scope)
	}
	return scopes
}
