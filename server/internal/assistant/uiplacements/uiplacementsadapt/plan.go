package uiplacementsadapt

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// UIPlacementPlanCatalog supplies plan-specific catalog metadata (preset global targets, protected/locked entries,
// and legacy fold target). Frozen released behavior is supplied through ReleasedSource.
type UIPlacementPlanCatalog interface {
	PresetGlobalTargets(id assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementTarget
	ProtectedEntries() []assistantwire.UIPlacementTarget
	VisibilityLockedEntries() []assistantwire.UIPlacementTarget
	LegacyFoldTarget() *assistantwire.UIPlacementTarget
}

// Plan computes a stateless diff plan for one client scope (<host>:compact|regular) against the recommendation or a
// named preset, reusing ReleasedSource for frozen released defaults.
func Plan(
	current Record,
	recommendation assistantwire.UIPlacementRecommendation,
	released ReleasedSource,
	catalogSource UIPlacementPlanCatalog,
	scope assistantwire.UIPlacementScope,
	source assistantwire.UIPlacementPlanSource,
) (assistantwire.UIPlacementPlan, *assistantwire.UIPlacementRejection, error) {
	if released == nil || catalogSource == nil {
		return assistantwire.UIPlacementPlan{}, nil, errors.New("UI placements: plan catalog unavailable")
	}
	host, ok := planScopeHost(scope)
	if !ok {
		return assistantwire.UIPlacementPlan{}, &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}, nil
	}
	row, layout, err := decodeRow(current)
	if err != nil {
		return assistantwire.UIPlacementPlan{}, nil, err
	}
	rec, err := readRecommendation(recommendation)
	if err != nil {
		return assistantwire.UIPlacementPlan{}, nil, err
	}
	releasedCatalog, err := decodeReleasedCatalog(released.ReleasedForHost(host))
	if err != nil {
		return assistantwire.UIPlacementPlan{}, nil, err
	}
	catalog, err := buildPlanCatalog(current, recommendation, catalogSource)
	if err != nil {
		return assistantwire.UIPlacementPlan{}, nil, err
	}
	domainSource, rej := parsePlanSource(source)
	if rej != nil {
		return assistantwire.UIPlacementPlan{}, rej, nil
	}
	input, rej := buildPlanInput(current, scope, domainSource, catalog)
	if rej != nil {
		return assistantwire.UIPlacementPlan{}, rej, nil
	}

	computed, failure := outcome.Unpack(uiplacements.ProjectPlan(layout, rec, releasedCatalog, input))
	if failure != nil {
		return assistantwire.UIPlacementPlan{}, rejection(failure), nil
	}

	wirePlan := planToWire(computed, row.Value().Owner.Value(), current.EntryPresentation && !current.ComposerSlots)
	return wirePlan, nil, nil
}

// ApplyPlan recomputes the plan inside the caller's locked transaction, verifies the digest and selected keys,
// applies only selected changes in one write, and records single-slot undo on actual changes only.
func ApplyPlan(
	current Record,
	recommendation assistantwire.UIPlacementRecommendation,
	released ReleasedSource,
	catalogSource UIPlacementPlanCatalog,
	request assistantwire.UIPlacementPatch,
	next assistantwire.UIPlacementRevision,
) (Record, error) {
	if released == nil || catalogSource == nil {
		return Record{}, errors.New("UI placements: plan catalog unavailable")
	}
	row, layout, err := decodeRow(current)
	if err != nil {
		return Record{}, err
	}
	currentOwner := row.Value().Owner.Value()
	if request.Owner != currentOwner {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeOwnerMismatch}}, nil
	}
	if len(request.Operations) != 1 || request.Operations[0].Op != assistantwire.UIPlacementOpApplyPlan || request.PresetID != "" {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}
	op := request.Operations[0]
	if op.Source == nil || op.Scope == "" || op.PlanDigest == "" || len(op.Selected) == 0 || op.Revision == "" {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}
	if request.Revision != "" && op.Revision != request.Revision {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}
	host, ok := planScopeHost(op.Scope)
	if !ok {
		return Record{Rejection: &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}}, nil
	}

	rec, err := readRecommendation(recommendation)
	if err != nil {
		return Record{}, err
	}
	releasedCatalog, err := decodeReleasedCatalog(released.ReleasedForHost(host))
	if err != nil {
		return Record{}, err
	}
	catalog, err := buildPlanCatalog(current, recommendation, catalogSource)
	if err != nil {
		return Record{}, err
	}

	domainOwner, ownerFail := outcome.Unpack(uiplacements.ParseOwner(string(request.Owner.Kind), request.Owner.HubScope, request.Owner.ManagerID.String()))
	if ownerFail != nil {
		return Record{Rejection: rejection(ownerFail)}, nil
	}
	revRaw := request.Revision.String()
	if revRaw == "" {
		revRaw = op.Revision.String()
	}
	domainRev, revFail := outcome.Unpack(uiplacements.ParseRevision(revRaw))
	if revFail != nil {
		return Record{Rejection: rejection(revFail)}, nil
	}
	domainDigest, digFail := outcome.Unpack(uiplacements.ParsePlanDigest(op.PlanDigest))
	if digFail != nil {
		return Record{Rejection: rejection(digFail)}, nil
	}
	domainSource, rej := parsePlanSource(*op.Source)
	if rej != nil {
		return Record{Rejection: rej}, nil
	}
	input, rej := buildPlanInput(current, op.Scope, domainSource, catalog)
	if rej != nil {
		return Record{Rejection: rej}, nil
	}
	keys := make([]uiplacements.PlanKey, 0, len(op.Selected))
	for _, rawKey := range op.Selected {
		parsed, keyFail := outcome.Unpack(uiplacements.ParsePlanKey(rawKey))
		if keyFail != nil {
			return Record{Rejection: rejection(keyFail)}, nil
		}
		keys = append(keys, parsed)
	}
	selection, selFail := outcome.Unpack(uiplacements.NewPlanSelection(keys))
	if selFail != nil {
		return Record{Rejection: rejection(selFail)}, nil
	}
	fresh, freshFail := outcome.Unpack(uiplacements.ParseRevision(next.String()))
	if freshFail != nil {
		return Record{}, failureError("next revision", freshFail)
	}

	applyReq := uiplacements.NewApplyPlanRequest(domainOwner, domainRev, domainDigest, input).
		WithSelected(selection).
		WithFreshRevision(fresh)

	applied, failure := outcome.Unpack(uiplacements.DecidePlan(layout, rec, releasedCatalog, applyReq))
	if failure != nil {
		return Record{Rejection: rejection(failure)}, nil
	}

	if !applied.IsChanged() {
		receipt := &assistantwire.UIPlacementReceipt{
			Layout:        row.Value().receipt(current.EntryPresentation, current.ComposerSlots),
			ProtectedUndo: ProtectedUndoProjection(row.Value()),
		}
		projectTimelineMembership(&receipt.Layout, current.IncludeTimeline)
		return Record{
			EntryPresentation: current.EntryPresentation,
			ComposerSlots:     current.ComposerSlots,
			IncludeTimeline:   current.IncludeTimeline,
			Receipt:           receipt,
		}, nil
	}

	av := appliedPlanWire{}
	applied.Accept(&av)

	wire := layoutWire{value: assistantwire.UIPlacementLayout{Owner: currentOwner}}
	av.layout.Accept(&wire)

	var stored storedLayout
	if current.EntryPresentation {
		stored = row.Value().mergeComposer(wire.value)
	} else {
		stored = row.Value().merge(wire.value)
	}
	if applied.IsTimelineTouched() {
		tv := newTimelineWireVisitor()
		av.layout.AcceptTimeline(tv)
		stored.Timeline = mergeTimeline(stored.Timeline, tv.value)
	}
	if err := recordPlanProtectedUndo(&stored, current.Stored, av.scopes, av.presetID, applied.IsTimelineOnly(), true, next); err != nil {
		return Record{}, err
	}
	encoded, err := json.Marshal(row.With(stored))
	if err != nil {
		return Record{}, err
	}
	receipt := &assistantwire.UIPlacementReceipt{
		Layout:        stored.receipt(current.EntryPresentation, current.ComposerSlots),
		ProtectedUndo: ProtectedUndoProjection(stored),
	}
	projectTimelineMembership(&receipt.Layout, current.IncludeTimeline)
	return Record{
		EntryPresentation: current.EntryPresentation,
		ComposerSlots:     current.ComposerSlots,
		IncludeTimeline:   current.IncludeTimeline,
		Stored:            encoded,
		Receipt:           receipt,
		Scopes:            av.scopes,
		TimelineOnly:      applied.IsTimelineOnly(),
	}, nil
}

func planScopeHost(scope assistantwire.UIPlacementScope) (assistantwire.UIPlacementHost, bool) {
	rawHost, formFactor, ok := strings.Cut(scope.String(), ":")
	if !ok || (formFactor != "compact" && formFactor != "regular") {
		return "", false
	}
	host := assistantwire.UIPlacementHost(rawHost)
	if !host.Valid() {
		return "", false
	}
	return host, true
}

func buildPlanCatalog(current Record, recommendation assistantwire.UIPlacementRecommendation, source UIPlacementPlanCatalog) (uiplacements.PlanCatalog, error) {
	d := decoder{presentation: current.EntryPresentation}
	presets := make([]uiplacements.Preset, 0, len(recommendation.Presets))
	for _, wirePreset := range recommendation.Presets {
		buckets := wirePreset.Overrides
		if current.EntryPresentation {
			buckets = CanonicalComposerSlots(buckets)
		}
		sheet := d.sheet(buckets)
		if d.err != nil {
			return emptyPlanCatalog(), d.err
		}
		var globals []uiplacements.Key
		for _, target := range source.PresetGlobalTargets(wirePreset.ID) {
			if target.ID != "" {
				globals = append(globals, read(&d, uiplacements.ParseKey(target.ID.String())))
			}
		}
		if d.err != nil {
			return emptyPlanCatalog(), d.err
		}
		preset, fail := outcome.Unpack(uiplacements.NewPreset(uiplacements.ParseLabel(wirePreset.ID.String()), sheet, globals))
		if fail != nil {
			return emptyPlanCatalog(), failureError("preset", fail)
		}
		presets = append(presets, preset)
	}

	var rules []uiplacements.PlanEntryRule
	appendRules := func(targets []assistantwire.UIPlacementTarget, policy uiplacements.PlanEntryPolicy) error {
		for _, wireTarget := range targets {
			target := d.target(wireTarget)
			if d.err != nil {
				return d.err
			}
			rule, fail := outcome.Unpack(uiplacements.NewPlanEntryRule(target, policy, opt.None[uiplacements.Label]()))
			if fail != nil {
				return failureError("entryRule", fail)
			}
			rules = append(rules, rule)
		}
		return nil
	}
	if err := appendRules(source.ProtectedEntries(), uiplacements.PlanEntryPolicyProtected()); err != nil {
		return emptyPlanCatalog(), err
	}
	if err := appendRules(source.VisibilityLockedEntries(), uiplacements.PlanEntryPolicyVisibilityLocked()); err != nil {
		return emptyPlanCatalog(), err
	}

	catalog, fail := outcome.Unpack(uiplacements.NewPlanCatalog(presets, rules))
	if fail != nil {
		return emptyPlanCatalog(), failureError("planCatalog", fail)
	}
	if legacyTarget := source.LegacyFoldTarget(); legacyTarget != nil {
		target := d.target(*legacyTarget)
		if d.err != nil {
			return emptyPlanCatalog(), d.err
		}
		catalog, fail = outcome.Unpack(catalog.WithLegacyFoldTarget(target))
		if fail != nil {
			return emptyPlanCatalog(), failureError("legacyFoldTarget", fail)
		}
	}
	return catalog, nil
}

func parsePlanSource(source assistantwire.UIPlacementPlanSource) (uiplacements.PlanSource, *assistantwire.UIPlacementRejection) {
	switch source.Kind {
	case assistantwire.UIPlacementPlanSourceKindRecommendation:
		if source.PresetID != "" {
			return emptyPlanSource(), &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}
		}
		return uiplacements.NewRecommendationSource(), nil
	case assistantwire.UIPlacementPlanSourceKindPreset:
		if source.PresetID == "" {
			return emptyPlanSource(), &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}
		}
		parsed, fail := outcome.Unpack(uiplacements.NewPresetSource(uiplacements.ParseLabel(source.PresetID.String())))
		if fail != nil {
			return emptyPlanSource(), rejection(fail)
		}
		return parsed, nil
	default:
		return emptyPlanSource(), &assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation}
	}
}

func buildPlanInput(current Record, scope assistantwire.UIPlacementScope, source uiplacements.PlanSource, catalog uiplacements.PlanCatalog) (uiplacements.PlanInput, *assistantwire.UIPlacementRejection) {
	view := uiplacements.NewPlanView()
	if current.EntryPresentation {
		view = view.WithEntryPresentation()
	}
	if current.ComposerSlots {
		view = view.WithComposerSlots()
	}
	if current.IncludeTimeline {
		view = view.WithTimeline()
	}
	legacyFold := opt.None[uiplacements.TimelinePosition]()
	if current.TimelineFold != nil {
		raw := "outside"
		if *current.TimelineFold {
			raw = "inside"
		}
		pos, fail := outcome.Unpack(uiplacements.ParseTimelinePosition(raw))
		if fail != nil {
			return emptyPlanInput(), rejection(fail)
		}
		legacyFold = opt.Some(pos)
	}
	return uiplacements.NewPlanInput(uiplacements.ParseScope(scope.String()), source, view, legacyFold).WithCatalog(catalog), nil
}

func planToWire(plan uiplacements.Plan, owner assistantwire.UIPlacementOwnerRef, downgradeComposerSlots bool) assistantwire.UIPlacementPlan {
	v := planWireVisitor{
		downgradeComposerSlots: downgradeComposerSlots,
		value: assistantwire.UIPlacementPlan{
			Owner:   owner,
			Changes: []assistantwire.UIPlacementPlanChange{},
		},
	}
	plan.Accept(&v)
	return v.value
}

type planWireVisitor struct {
	downgradeComposerSlots bool
	value                  assistantwire.UIPlacementPlan
}

func (v *planWireVisitor) VisitPlanHeader(_ uiplacements.Owner, rev uiplacements.Revision, scope uiplacements.Scope, source uiplacements.PlanSource) {
	v.value.Revision = assistantwire.UIPlacementRevision(rev.Wire())
	v.value.Scope = assistantwire.UIPlacementScope(scope.Wire())
	sv := planSourceWireVisitor{}
	source.Accept(&sv)
	v.value.Source = sv.value
}

func (v *planWireVisitor) VisitPlanDigest(digest uiplacements.PlanDigest) {
	v.value.PlanDigest = digest.Wire()
}

func (v *planWireVisitor) VisitPlanChange(change uiplacements.PlanChange) {
	cv := planChangeWireVisitor{downgradeComposerSlots: v.downgradeComposerSlots}
	change.Accept(&cv)
	v.value.Changes = append(v.value.Changes, cv.value)
}

func (v *planWireVisitor) VisitPlanTimelineChange(change uiplacements.TimelinePlanChange) {
	tv := timelinePlanChangeWireVisitor{}
	change.Accept(&tv)
	v.value.TimelineChanges = append(v.value.TimelineChanges, tv.value)
}

type timelinePlanChangeWireVisitor struct {
	value assistantwire.UIPlacementTimelinePlanChange
}

func (v *timelinePlanChangeWireVisitor) VisitTimelinePlanChangeMeta(key uiplacements.PlanKey, class uiplacements.TimelineClass) {
	v.value.Key = key.Wire()
	v.value.ClassID = assistantwire.UIPlacementTimelineClassID(class.Wire())
}

func (v *timelinePlanChangeWireVisitor) VisitTimelinePlanChangeEffect(writeScope uiplacements.Scope, state uiplacements.PlanState, current opt.Option[uiplacements.TimelinePosition], target uiplacements.TimelinePosition) {
	v.value.WriteScope = assistantwire.UIPlacementScope(writeScope.Wire())
	v.value.State = assistantwire.UIPlacementPlanChangeState(state.Wire())
	current.Match(func(pos uiplacements.TimelinePosition) {
		v.value.Current = assistantwire.UIPlacementTimelinePosition(pos.Wire())
	}, func() {})
	v.value.Target = assistantwire.UIPlacementTimelinePosition(target.Wire())
}

type planSourceWireVisitor struct {
	value assistantwire.UIPlacementPlanSource
}

func (v *planSourceWireVisitor) VisitPlanSource(kind uiplacements.PlanSourceKind, preset opt.Option[uiplacements.Label]) {
	v.value.Kind = assistantwire.UIPlacementPlanSourceKind(kind.Wire())
	preset.Match(func(label uiplacements.Label) {
		v.value.PresetID = assistantwire.UIPlacementPresetID(label.Wire())
	}, func() {})
}

type planChangeWireVisitor struct {
	downgradeComposerSlots bool
	value                  assistantwire.UIPlacementPlanChange
}

func (v *planChangeWireVisitor) VisitPlanChangeMeta(key uiplacements.PlanKey, region uiplacements.Key, entry opt.Option[uiplacements.Key], leaf uiplacements.Leaf) {
	v.value.Key = key.Wire()
	v.value.RegionID = assistantwire.UIPlacementRegionID(region.Wire())
	entry.Match(func(id uiplacements.Key) { v.value.ID = assistantwire.UIPlacementID(id.Wire()) }, func() {})
	v.value.Leaf = planLeafToWire(leaf)
}

func (v *planChangeWireVisitor) VisitPlanChangeEffect(writeScope uiplacements.Scope, state uiplacements.PlanState, current, target uiplacements.PlanValue) {
	v.value.WriteScope = assistantwire.UIPlacementScope(writeScope.Wire())
	v.value.State = assistantwire.UIPlacementPlanChangeState(state.Wire())
	curVal, curPresent := planValueToWire(current, v.value.RegionID, v.downgradeComposerSlots)
	if curPresent {
		v.value.Current = &curVal
	}
	tgtVal, _ := planValueToWire(target, v.value.RegionID, v.downgradeComposerSlots)
	v.value.Target = tgtVal
}

func planLeafToWire(leaf uiplacements.Leaf) assistantwire.UIPlacementLeaf {
	for _, candidate := range assistantwire.UIPlacementLeafs {
		if leaf == uiplacements.ParseLeaf(string(candidate)) {
			return candidate
		}
	}
	return ""
}

func planValueToWire(val uiplacements.PlanValue, region assistantwire.UIPlacementRegionID, downgradeComposerSlots bool) (assistantwire.UIPlacementPlanValue, bool) {
	v := planValueWireVisitor{region: region, downgradeComposerSlots: downgradeComposerSlots}
	val.Accept(&v)
	return v.value, v.present
}

type planValueWireVisitor struct {
	region                 assistantwire.UIPlacementRegionID
	downgradeComposerSlots bool
	value                  assistantwire.UIPlacementPlanValue
	present                bool
}

func (v *planValueWireVisitor) VisitPlanPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], entryVar opt.Option[uiplacements.EntryVariant]) {
	vis.Match(func(x uiplacements.Visibility) {
		v.value.Visibility = assistantwire.UIPlacementVisibility(x.Wire())
		v.present = true
	}, func() {})
	slot.Match(func(x uiplacements.Slot) {
		s := assistantwire.UIPlacementSlotID(x.Wire())
		if v.downgradeComposerSlots && isComposerRegion(v.region) && (s == composerLeftSlot || s == composerRightSlot) {
			s = legacyComposerSlot
		}
		v.value.Slot = s
		v.present = true
	}, func() {})
	entryVar.Match(func(x uiplacements.EntryVariant) {
		v.value.EntryVariant = assistantwire.UIPlacementEntryVariantID(x.Wire())
		v.present = true
	}, func() {})
}

func (v *planValueWireVisitor) VisitPlanOrder(id uiplacements.Key) {
	v.value.Order = append(v.value.Order, assistantwire.UIPlacementID(id.Wire()))
	v.present = true
}

func (v *planValueWireVisitor) VisitPlanStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label], indent opt.Option[uiplacements.Indent]) {
	limit.Match(func(x uiplacements.Limit) {
		n := x.Wire()
		v.value.Limit = &n
		v.present = true
	}, func() {})
	variant.Match(func(x uiplacements.Label) {
		v.value.Variant = assistantwire.UIPlacementVariantID(x.Wire())
		v.present = true
	}, func() {})
	indent.Match(func(ind uiplacements.Indent) {
		v.value.Indent = indentToWire(ind)
		v.present = true
	}, func() {})
}

type indentWireVisitor struct {
	value *assistantwire.UIPlacementIndent
}

func (v *indentWireVisitor) VisitLocation(uiplacements.Scope, uiplacements.Key) {}
func (v *indentWireVisitor) VisitStyle(opt.Option[uiplacements.Limit], opt.Option[uiplacements.Label]) {
}
func (v *indentWireVisitor) VisitEntry(uiplacements.Entry) {}
func (v *indentWireVisitor) VisitOrder(uiplacements.Key)   {}
func (v *indentWireVisitor) VisitIndent(heading opt.Option[uiplacements.HeadingUnits], row opt.Option[uiplacements.RowUnits], anchor uiplacements.IndentAnchor) {
	ind := &assistantwire.UIPlacementIndent{Anchor: assistantwire.UIPlacementIndentAnchor(anchor.Wire())}
	heading.Match(func(u uiplacements.HeadingUnits) { n := u.Wire(); ind.HeadingUnits = &n }, func() {})
	row.Match(func(u uiplacements.RowUnits) { n := u.Wire(); ind.RowUnits = &n }, func() {})
	v.value = ind
}

func indentToWire(ind uiplacements.Indent) *assistantwire.UIPlacementIndent {
	loc := uiplacements.NewLocation(uiplacements.ParseScope("global"), outcome.Must("indent", uiplacements.ParseKey("core/indent")))
	bucket := outcome.Must("indent bucket", uiplacements.RestoreBucket(loc, nil, nil, uiplacements.NewStyle(opt.None[uiplacements.Limit](), opt.None[uiplacements.Label](), ind)))
	v := indentWireVisitor{}
	bucket.Accept(&v)
	return v.value
}

func isComposerRegion(region assistantwire.UIPlacementRegionID) bool {
	return region == composerActions || region == composerStatus || region == composerTrailing
}

type appliedPlanWire struct {
	layout   uiplacements.Layout
	scopes   []assistantwire.UIPlacementScope
	presetID assistantwire.UIPlacementPresetID
}

func (v *appliedPlanWire) VisitAppliedLayout(l uiplacements.Layout) { v.layout = l }
func (v *appliedPlanWire) VisitAppliedScope(s uiplacements.Scope) {
	ws := assistantwire.UIPlacementScope(s.Wire())
	if !slices.Contains(v.scopes, ws) {
		v.scopes = append(v.scopes, ws)
	}
}
func (v *appliedPlanWire) VisitAppliedPreset(p opt.Option[uiplacements.Label]) {
	p.Match(func(l uiplacements.Label) {
		v.presetID = assistantwire.UIPlacementPresetID(l.Wire())
	}, func() {})
}

func emptyPlanCatalog() uiplacements.PlanCatalog {
	var zero uiplacements.PlanCatalog
	return zero
}

func emptyPlanSource() uiplacements.PlanSource {
	var zero uiplacements.PlanSource
	return zero
}

func emptyPlanInput() uiplacements.PlanInput {
	var zero uiplacements.PlanInput
	return zero
}
