package uiplacements_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

type capturedPlanValue struct {
	vis         opt.Option[uiplacements.Visibility]
	slot        opt.Option[uiplacements.Slot]
	entryVar    opt.Option[uiplacements.EntryVariant]
	order       []uiplacements.Key
	limit       opt.Option[uiplacements.Limit]
	variant     opt.Option[uiplacements.Label]
	indent      opt.Option[uiplacements.Indent]
	timelinePos opt.Option[uiplacements.TimelinePosition]
}

func (v *capturedPlanValue) VisitPlanPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], ev opt.Option[uiplacements.EntryVariant]) {
	v.vis = vis
	v.slot = slot
	v.entryVar = ev
}

func (v *capturedPlanValue) VisitPlanOrder(id uiplacements.Key) {
	v.order = append(v.order, id)
}

func (v *capturedPlanValue) VisitPlanStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label], indent opt.Option[uiplacements.Indent]) {
	v.limit = limit
	v.variant = variant
	v.indent = indent
}

func (v *capturedPlanValue) VisitPlanTimelinePosition(pos opt.Option[uiplacements.TimelinePosition]) {
	v.timelinePos = pos
}

type capturedChange struct {
	key        uiplacements.PlanKey
	region     uiplacements.Key
	entry      opt.Option[uiplacements.Key]
	leaf       uiplacements.Leaf
	writeScope uiplacements.Scope
	state      uiplacements.PlanState
	current    capturedPlanValue
	target     capturedPlanValue
}

func (c *capturedChange) VisitPlanChangeMeta(key uiplacements.PlanKey, region uiplacements.Key, entry opt.Option[uiplacements.Key], leaf uiplacements.Leaf) {
	c.key = key
	c.region = region
	c.entry = entry
	c.leaf = leaf
}

func (c *capturedChange) VisitPlanChangeEffect(writeScope uiplacements.Scope, state uiplacements.PlanState, current, target uiplacements.PlanValue) {
	c.writeScope = writeScope
	c.state = state
	current.Accept(&c.current)
	target.Accept(&c.target)
}

type capturedPlan struct {
	revision uiplacements.Revision
	scope    uiplacements.Scope
	digest   uiplacements.PlanDigest
	changes  []capturedChange
}

func (p *capturedPlan) VisitPlanHeader(_ uiplacements.Owner, rev uiplacements.Revision, scope uiplacements.Scope, _ uiplacements.PlanSource) {
	p.revision = rev
	p.scope = scope
}

func (p *capturedPlan) VisitPlanDigest(d uiplacements.PlanDigest) {
	p.digest = d
}

func (p *capturedPlan) VisitPlanChange(change uiplacements.PlanChange) {
	var c capturedChange
	change.Accept(&c)
	p.changes = append(p.changes, c)
}

func readPlan(plan uiplacements.Plan) capturedPlan {
	var out capturedPlan
	plan.Accept(&out)
	return out
}

func (p capturedPlan) find(t *testing.T, rawKey string) (capturedChange, bool) {
	t.Helper()
	want := domaintest.Ok(t, uiplacements.ParsePlanKey(rawKey))
	for _, c := range p.changes {
		if c.key == want {
			return c, true
		}
	}
	return capturedChange{}, false
}

type capturedApplied struct {
	layout uiplacements.Layout
	scopes []uiplacements.Scope
	preset opt.Option[uiplacements.Label]
}

func (a *capturedApplied) VisitAppliedLayout(l uiplacements.Layout)            { a.layout = l }
func (a *capturedApplied) VisitAppliedScope(s uiplacements.Scope)              { a.scopes = append(a.scopes, s) }
func (a *capturedApplied) VisitAppliedPreset(p opt.Option[uiplacements.Label]) { a.preset = p }

func readApplied(applied uiplacements.AppliedPlan) capturedApplied {
	var out capturedApplied
	applied.Accept(&out)
	return out
}

type sheetCollector struct {
	buckets []bucketView
}

type bucketView struct {
	scope   uiplacements.Scope
	region  uiplacements.Key
	limit   opt.Option[uiplacements.Limit]
	variant opt.Option[uiplacements.Label]
	order   []uiplacements.Key
	entries []entryView
}

type entryView struct {
	id         uiplacements.Key
	bound      bool
	group      uiplacements.Label
	hosts      []uiplacements.Label
	visibility opt.Option[uiplacements.Visibility]
	slot       opt.Option[uiplacements.Slot]
	variant    opt.Option[uiplacements.EntryVariant]
}

func (s *sheetCollector) VisitBucket(b uiplacements.Bucket) {
	var bv bucketView
	b.Accept(&bv)
	s.buckets = append(s.buckets, bv)
}

func (b *bucketView) VisitLocation(scope uiplacements.Scope, region uiplacements.Key) {
	b.scope, b.region = scope, region
}

func (b *bucketView) VisitStyle(limit opt.Option[uiplacements.Limit], variant opt.Option[uiplacements.Label]) {
	b.limit = limit
	b.variant = variant
}

func (b *bucketView) VisitIndent(_ opt.Option[uiplacements.HeadingUnits], _ opt.Option[uiplacements.RowUnits], _ uiplacements.IndentAnchor) {
}

func (b *bucketView) VisitEntry(e uiplacements.Entry) {
	var ev entryView
	e.Accept(&ev)
	b.entries = append(b.entries, ev)
}

func (b *bucketView) VisitOrder(id uiplacements.Key) { b.order = append(b.order, id) }

func (e *entryView) VisitEntry(id uiplacements.Key, binding opt.Option[uiplacements.Binding]) {
	e.id = id
	binding.Match(func(b uiplacements.Binding) {
		e.bound = true
		b.Accept(e)
	}, func() {})
}

func (e *entryView) VisitPresentation(vis opt.Option[uiplacements.Visibility], slot opt.Option[uiplacements.Slot], variant opt.Option[uiplacements.EntryVariant]) {
	e.visibility = vis
	e.slot = slot
	e.variant = variant
}

func (e *entryView) VisitGroup(g uiplacements.Label) { e.group = g }
func (e *entryView) VisitHost(h uiplacements.Label)  { e.hosts = append(e.hosts, h) }

type layoutSnapshot struct {
	revision  uiplacements.Revision
	baseline  []bucketView
	overrides []bucketView
}

func (l *layoutSnapshot) VisitLayout(_ uiplacements.Owner, rev uiplacements.Revision, base, over uiplacements.Sheet) {
	l.revision = rev
	var bc, oc sheetCollector
	base.Accept(&bc)
	over.Accept(&oc)
	l.baseline, l.overrides = bc.buckets, oc.buckets
}

func inspectLayout(l uiplacements.Layout) layoutSnapshot {
	var snap layoutSnapshot
	l.Accept(&snap)
	return snap
}

func projectBucket(t *testing.T, l uiplacements.Layout, rec uiplacements.Recommendation, scope, region string) bucketView {
	t.Helper()
	wantScope := uiplacements.ParseScope(scope)
	wantRegion := mustKey(t, region)
	sheet := domaintest.Ok(t, uiplacements.Project(l, rec, wantScope))
	var col sheetCollector
	sheet.Accept(&col)
	for _, b := range col.buckets {
		if b.scope == wantScope && b.region == wantRegion {
			return b
		}
	}
	return bucketView{}
}

func mustKey(t *testing.T, raw string) uiplacements.Key {
	t.Helper()
	return domaintest.Ok(t, uiplacements.ParseKey(raw))
}

func boundEntry(t *testing.T, id, vis, group string, hosts ...string) uiplacements.Entry {
	t.Helper()
	hostLabels := make([]uiplacements.Label, 0, len(hosts))
	for _, h := range hosts {
		hostLabels = append(hostLabels, uiplacements.ParseLabel(h))
	}
	var visOpt opt.Option[uiplacements.Visibility]
	if vis != "" {
		visOpt = opt.Some(uiplacements.ParseVisibility(vis))
	}
	return uiplacements.NewEntry(
		mustKey(t, id),
		opt.Some(uiplacements.NewBinding(uiplacements.ParseLabel(group), hostLabels)),
		uiplacements.NewEntryPresentation(visOpt, opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
	)
}

func unboundEntry(t *testing.T, id, vis string) uiplacements.Entry {
	t.Helper()
	var visOpt opt.Option[uiplacements.Visibility]
	if vis != "" {
		visOpt = opt.Some(uiplacements.ParseVisibility(vis))
	}
	return uiplacements.NewEntry(
		mustKey(t, id),
		opt.None[uiplacements.Binding](),
		uiplacements.NewEntryPresentation(visOpt, opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]()),
	)
}

func mustBucket(t *testing.T, scope, region string, entries []uiplacements.Entry, order []uiplacements.Key, style uiplacements.Style) uiplacements.Bucket {
	t.Helper()
	return domaintest.Ok(t, uiplacements.RestoreBucket(
		uiplacements.NewLocation(uiplacements.ParseScope(scope), mustKey(t, region)),
		entries, order, style,
	))
}

func mustSheet(t *testing.T, buckets ...uiplacements.Bucket) uiplacements.Sheet {
	t.Helper()
	return domaintest.Ok(t, uiplacements.RestoreSheet(buckets))
}

func TestPlanDigestBindsAllInputsAndEffects(t *testing.T) {
	owner1 := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-a", "mgr-a"))
	owner2 := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub-b", "mgr-a"))
	rev1 := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	rev2 := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest1 := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	recDigest2 := domaintest.Ok(t, uiplacements.ParseDigest("rec-2"))

	region := "core/conversation.header"
	itemA := "core/conversation.files"
	itemB := "core/conversation.new-chat"
	var emptyStyle uiplacements.Style

	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "pinned", "", "web", "ios"),
		boundEntry(t, itemB, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "more", "", "web", "ios"),
		boundEntry(t, itemB, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	presetSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		unboundEntry(t, itemA, "hidden"),
	}, nil, emptyStyle))

	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	preset1 := domaintest.Ok(t, uiplacements.NewPreset(uiplacements.ParseLabel("compact_focus"), presetSheet, nil))
	preset2 := domaintest.Ok(t, uiplacements.NewPreset(uiplacements.ParseLabel("alt_focus"), presetSheet, nil))
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog(emptySheet, []uiplacements.Preset{preset1, preset2}, nil))

	layout1 := uiplacements.NewLayout(owner1, rev1, baseSheet, emptySheet)
	rec1 := uiplacements.NewRecommendation(recDigest1, recSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	webCompact := uiplacements.ParseScope("web:compact")
	foldIn := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))
	foldOut := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))

	baseInput := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())
	pBase := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout1, rec1, catalog, baseInput)))
	var zeroDigest uiplacements.PlanDigest
	if pBase.digest == zeroDigest {
		t.Fatalf("expected non-zero plan digest")
	}
	// Determinism: identical inputs produce identical digest.
	pRepeat := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout1, rec1, catalog, baseInput)))
	if pBase.digest != pRepeat.digest {
		t.Fatalf("plan digest is not deterministic")
	}

	variants := []struct {
		name   string
		layout uiplacements.Layout
		rec    uiplacements.Recommendation
		input  uiplacements.PlanInput
	}{
		{"different owner", uiplacements.NewLayout(owner2, rev1, baseSheet, emptySheet), rec1, baseInput},
		{"different revision", uiplacements.NewLayout(owner1, rev2, baseSheet, emptySheet), rec1, baseInput},
		{"different recommendation digest", layout1, uiplacements.NewRecommendation(recDigest2, recSheet, emptyChoices), baseInput},
		{"different scope", layout1, rec1, uiplacements.NewPlanInput(webCompact, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())},
		{"entry presentation view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]())},
		{"composer slots view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation().WithComposerSlots(), opt.None[uiplacements.TimelinePosition]())},
		{"timeline view", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithTimeline(), opt.None[uiplacements.TimelinePosition]())},
		{"legacy fold inside", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.Some(foldIn))},
		{"legacy fold outside", layout1, rec1, uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.Some(foldOut))},
		{"preset compact_focus", layout1, rec1, uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("compact_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())},
		{"preset alt_focus", layout1, rec1, uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("alt_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())},
	}

	seen := map[uiplacements.PlanDigest]string{pBase.digest: "base"}
	for _, tc := range variants {
		got := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(tc.layout, tc.rec, catalog, tc.input)))
		if prev, dup := seen[got.digest]; dup {
			t.Errorf("digest collision between %q and %q", prev, tc.name)
		}
		seen[got.digest] = tc.name
	}
}

func TestPlanRegionOrderInGroupPermutationAndProtection(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))

	region := "core/composer.actions"
	aKey := "core/composer.a"
	bKey := "core/composer.b"
	cKey := "core/composer.c"
	dKey := "core/composer.d"
	protKey := "core/composer.protected-x"
	lockKey := "core/composer.vis-locked"
	unkKey := "core/composer.unknown-future"
	unadoptedKey := "core/composer.unadopted"

	slotLeft := domaintest.Ok(t, uiplacements.ParseSlot("in-composer-left"))
	slotRight := domaintest.Ok(t, uiplacements.ParseSlot("in-composer-right"))
	webHost := uiplacements.ParseLabel("web")
	var emptyLabel uiplacements.Label
	mkSlotted := func(id, vis string, slot uiplacements.Slot) uiplacements.Entry {
		return uiplacements.NewEntry(
			mustKey(t, id),
			opt.Some(uiplacements.NewBinding(emptyLabel, []uiplacements.Label{webHost})),
			uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility(vis)), opt.Some(slot), opt.None[uiplacements.EntryVariant]()),
		)
	}

	var emptyStyle uiplacements.Style
	// Left group current:  [A, lockKey, B] -> recommended: [B, A, lockKey]
	// Right group current: [C, D]          -> recommended: [D, C]
	// Unknown U and Protected P stay fixed at their exact occupied indices.
	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		mkSlotted(aKey, "pinned", slotLeft),
		boundEntry(t, unkKey, "pinned", "", "web"),
		mkSlotted(cKey, "pinned", slotRight),
		mkSlotted(lockKey, "pinned", slotLeft),
		mkSlotted(protKey, "pinned", slotLeft),
		mkSlotted(bKey, "pinned", slotLeft),
		mkSlotted(dKey, "pinned", slotRight),
	}, nil, emptyStyle))

	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		mkSlotted(bKey, "pinned", slotLeft),
		mkSlotted(dKey, "pinned", slotRight),
		mkSlotted(aKey, "pinned", slotLeft),
		mkSlotted(cKey, "pinned", slotRight),
		mkSlotted(lockKey, "hidden", slotLeft), // visibility-locked: visibility diff suppressed, order allowed
		mkSlotted(protKey, "hidden", slotLeft), // protected: neither visibility nor order may touch it
		mkSlotted(unadoptedKey, "more", slotLeft),
	}, nil, emptyStyle))

	webRegular := uiplacements.ParseScope("web:regular")
	loc := uiplacements.NewLocation(webRegular, mustKey(t, region))
	rules := []uiplacements.PlanEntryRule{
		domaintest.Ok(t, uiplacements.NewPlanEntryRule(uiplacements.NewTarget(loc, opt.Some(mustKey(t, protKey))), uiplacements.PlanEntryPolicyProtected(), opt.None[uiplacements.Label]())),
		domaintest.Ok(t, uiplacements.NewPlanEntryRule(uiplacements.NewTarget(loc, opt.Some(mustKey(t, lockKey))), uiplacements.PlanEntryPolicyVisibilityLocked(), opt.None[uiplacements.Label]())),
	}
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog(emptySheet, nil, rules))
	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)

	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithEntryPresentation(), opt.None[uiplacements.TimelinePosition]())
	plan := domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, catalog, input))
	cp := readPlan(plan)

	if _, found := cp.find(t, region+":"+protKey+":visibility"); found {
		t.Fatalf("protected entry must not emit a visibility change")
	}
	if _, found := cp.find(t, region+":"+lockKey+":visibility"); found {
		t.Fatalf("visibility-locked entry must not emit a visibility change")
	}
	orderChange, ok := cp.find(t, region+"::order")
	if !ok {
		t.Fatalf("expected single region order change %s::order", region)
	}
	if !orderChange.entry.IsNone() || orderChange.state != uiplacements.PlanStateUpdate() || orderChange.writeScope != webRegular {
		t.Fatalf("unexpected order change metadata: %+v", orderChange)
	}
	wantAcceptedBefore := []uiplacements.Key{mustKey(t, aKey), mustKey(t, cKey), mustKey(t, lockKey), mustKey(t, protKey), mustKey(t, bKey), mustKey(t, dKey)}
	wantAcceptedAfter := []uiplacements.Key{mustKey(t, bKey), mustKey(t, dKey), mustKey(t, aKey), mustKey(t, protKey), mustKey(t, lockKey), mustKey(t, cKey)}
	if !slices.Equal(orderChange.current.order, wantAcceptedBefore) {
		t.Fatalf("current order mismatch")
	}
	if !slices.Equal(orderChange.target.order, wantAcceptedAfter) {
		t.Fatalf("target order mismatch")
	}

	// Unselected order change: select ONLY unadoptedKey binding; order must stay completely untouched!
	unadoptedChange, ok := cp.find(t, region+":"+unadoptedKey+":binding")
	if !ok {
		t.Fatalf("expected unadopted binding change")
	}
	selOnlyBind := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{unadoptedChange.key}))
	appliedUnselected := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, catalog,
		uiplacements.NewApplyPlanRequest(owner, rev, cp.digest, input).WithSelected(selOnlyBind).WithFreshRevision(fresh)))
	effUnselected := projectBucket(t, readApplied(appliedUnselected).layout, rec, "web:regular", region)
	var gotIDs []uiplacements.Key
	for _, e := range effUnselected.entries {
		gotIDs = append(gotIDs, e.id)
	}
	if !slices.Equal(gotIDs[:len(wantAcceptedBefore)], wantAcceptedBefore) {
		t.Fatalf("unselected order changed")
	}

	// Select ONLY the region order change: unadopted stays unadopted, unknown U and protected P stay fixed!
	selOrder := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{orderChange.key}))
	appliedOrder := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, catalog,
		uiplacements.NewApplyPlanRequest(owner, rev, cp.digest, input).WithSelected(selOrder).WithFreshRevision(fresh)))
	if !appliedOrder.IsChanged() {
		t.Fatalf("expected order apply to change layout")
	}
	nextLayout := readApplied(appliedOrder).layout
	effAfter := projectBucket(t, nextLayout, rec, "web:regular", region)
	gotIDs = nil
	for _, e := range effAfter.entries {
		gotIDs = append(gotIDs, e.id)
	}
	if !slices.Equal(gotIDs, wantAcceptedAfter) {
		t.Fatalf("applied accepted order mismatch")
	}
	regionKey := mustKey(t, region)
	for _, b := range inspectLayout(nextLayout).baseline {
		if b.scope == webRegular && b.region == regionKey {
			if slices.Contains(b.order, mustKey(t, unkKey)) || slices.Contains(b.order, mustKey(t, protKey)) || slices.Contains(b.order, mustKey(t, unadoptedKey)) {
				t.Fatalf("non-participant leaked into baseline order")
			}
		}
	}
	nextPlan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(nextLayout, rec, catalog, input)))
	if _, stillHasOrder := nextPlan.find(t, region+"::order"); stillHasOrder {
		t.Fatalf("order change remained after apply")
	}
}

// TestPlanScopeRules41353_41420_41474 turns the three historical Web scope/dormant bugs into server domain tests.
func TestPlanScopeRules41353_41420_41474(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/navigation.sidebar-conversations"
	regionKey := mustKey(t, region)
	createBtn := "core/navigation.conversation-create"
	createKey := mustKey(t, createBtn)
	pinned := opt.Some(uiplacements.ParseVisibility("pinned"))
	hidden := opt.Some(uiplacements.ParseVisibility("hidden"))
	globalScope := uiplacements.ParseScope("global")
	webRegular := uiplacements.ParseScope("web:regular")
	var emptyStyle uiplacements.Style
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	var emptyCatalog uiplacements.PlanCatalog

	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, createBtn, "pinned", "", "web", "ios"),
	}, nil, emptyStyle))
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())

	t.Run("41353 exact-scope dormant hidden override stays dormant until selected and then projects pinned", func(t *testing.T) {
		overSheet := mustSheet(t, mustBucket(t, "web:regular", region, []uiplacements.Entry{
			unboundEntry(t, createBtn, "hidden"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyCatalog, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		if change.state != uiplacements.PlanStateDormant() || change.current.vis != hidden || change.target.vis != pinned || change.writeScope != webRegular {
			t.Fatalf("unexpected 41353 change: %+v", change)
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyCatalog,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		eff := projectBucket(t, next, rec, "web:regular", region)
		if len(eff.entries) != 1 || eff.entries[0].visibility != pinned {
			t.Fatalf("expected pinned after 41353 apply")
		}
		for _, b := range inspectLayout(next).overrides {
			if b.scope == webRegular && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && !e.visibility.IsNone() {
						t.Fatalf("expected exact override cleared")
					}
				}
			}
		}
	})

	t.Run("41420 ancestor dormant hidden override writes selected-scope override and never mutates global", func(t *testing.T) {
		overSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			unboundEntry(t, createBtn, "hidden"),
		}, nil, emptyStyle))
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyCatalog, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		if change.state != uiplacements.PlanStateDormant() || change.current.vis != hidden || change.target.vis != pinned || change.writeScope != webRegular {
			t.Fatalf("unexpected 41420 change")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyCatalog,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		res := readApplied(applied)
		if !slices.Equal(res.scopes, []uiplacements.Scope{webRegular}) {
			t.Fatalf("expected only web:regular in written scopes")
		}
		effWeb := projectBucket(t, res.layout, rec, "web:regular", region)
		if len(effWeb.entries) != 1 || effWeb.entries[0].visibility != pinned {
			t.Fatalf("expected web:regular pinned")
		}
		effIOS := projectBucket(t, res.layout, rec, "ios:compact", region)
		if len(effIOS.entries) != 0 {
			t.Fatalf("ios:compact must remain unbound")
		}
		var globalStillHidden bool
		for _, b := range inspectLayout(res.layout).overrides {
			if b.scope == globalScope && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && e.visibility == hidden {
						globalStillHidden = true
					}
				}
			}
		}
		if !globalStillHidden {
			t.Fatalf("global ancestor override must remain untouched")
		}
	})

	t.Run("41474 matching surviving ancestor skips redundant exact-scope visibility override", func(t *testing.T) {
		overSheet := mustSheet(t,
			mustBucket(t, "global", region, []uiplacements.Entry{unboundEntry(t, createBtn, "pinned")}, nil, emptyStyle),
			mustBucket(t, "web:regular", region, []uiplacements.Entry{unboundEntry(t, createBtn, "hidden")}, nil, emptyStyle),
		)
		layout := uiplacements.NewLayout(owner, rev, emptySheet, overSheet)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyCatalog, input)))
		change, ok := plan.find(t, region+":"+createBtn+":binding")
		if !ok {
			t.Fatalf("expected dormant binding change")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, emptyCatalog,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		effWeb := projectBucket(t, next, rec, "web:regular", region)
		if len(effWeb.entries) != 1 || effWeb.entries[0].visibility != pinned {
			t.Fatalf("expected web:regular pinned")
		}
		for _, b := range inspectLayout(next).overrides {
			if b.scope == webRegular && b.region == regionKey {
				for _, e := range b.entries {
					if e.id == createKey && !e.visibility.IsNone() {
						t.Fatalf("41474: must not write redundant web:regular override when global already matches pinned")
					}
				}
			}
		}
	})

	t.Run("ancestor order override writes scope-local order override without mutating ancestor", func(t *testing.T) {
		itemA := "core/navigation.item-a"
		itemB := "core/navigation.item-b"
		unknownU := "core/navigation.unknown-u"
		keyA, keyB := mustKey(t, itemA), mustKey(t, itemB)
		base := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			boundEntry(t, itemA, "pinned", "", "web", "ios"),
			boundEntry(t, unknownU, "pinned", "", "web", "ios"),
			boundEntry(t, itemB, "pinned", "", "web", "ios"),
		}, nil, emptyStyle))
		over := mustSheet(t, mustBucket(t, "global", region, nil, []uiplacements.Key{keyA, keyB}, emptyStyle))
		recOrderSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
			boundEntry(t, itemB, "pinned", "", "web", "ios"),
			boundEntry(t, itemA, "pinned", "", "web", "ios"),
		}, nil, emptyStyle))
		recOrd := uiplacements.NewRecommendation(recDigest, recOrderSheet, emptyChoices)
		layout := uiplacements.NewLayout(owner, rev, base, over)
		plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, recOrd, emptyCatalog, input)))
		change, ok := plan.find(t, region+"::order")
		if !ok || change.state != uiplacements.PlanStateOverrides() || change.writeScope != webRegular {
			t.Fatalf("expected overrides order change at web:regular")
		}
		sel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{change.key}))
		applied := domaintest.Ok(t, uiplacements.DecidePlan(layout, recOrd, emptyCatalog,
			uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(sel).WithFreshRevision(fresh)))
		next := readApplied(applied).layout
		effWeb := projectBucket(t, next, recOrd, "web:regular", region)
		effIOS := projectBucket(t, next, recOrd, "ios:regular", region)
		if effWeb.entries[0].id != keyB || effWeb.entries[1].id != keyA {
			t.Fatalf("web:regular order want [B, A]")
		}
		if effIOS.entries[0].id != keyA || effIOS.entries[1].id != keyB {
			t.Fatalf("ios:regular order must remain [A, B]")
		}
	})
}

func TestPlanPresetCompactFocusWriteScopesAndLegacyFold(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))

	headerRegion := "core/conversation.header"
	filesID := "core/conversation.files"
	processRegion := "core/message.process-blocks"
	bgID := "core/message.background-activity"

	limit4 := domaintest.Ok(t, uiplacements.ParseLimit(4))
	limit2 := domaintest.Ok(t, uiplacements.ParseLimit(2))
	var emptyIndent uiplacements.Indent
	var emptyStyle uiplacements.Style

	baseSheet := mustSheet(t,
		mustBucket(t, "global", headerRegion, []uiplacements.Entry{
			boundEntry(t, filesID, "pinned", "", "web", "ios"),
		}, nil, uiplacements.NewStyle(opt.Some(limit4), opt.None[uiplacements.Label](), emptyIndent)),
		mustBucket(t, "global", processRegion, []uiplacements.Entry{
			boundEntry(t, bgID, "hidden", "", "web", "ios"),
		}, nil, emptyStyle),
	)
	presetSheet := mustSheet(t,
		mustBucket(t, "global", headerRegion, []uiplacements.Entry{
			unboundEntry(t, filesID, "more"),
		}, nil, uiplacements.NewStyle(opt.Some(limit2), opt.None[uiplacements.Label](), emptyIndent)),
		mustBucket(t, "global", processRegion, []uiplacements.Entry{
			unboundEntry(t, bgID, "hidden"),
		}, nil, emptyStyle),
	)
	compactFocusLabel := uiplacements.ParseLabel("compact_focus")
	preset := domaintest.Ok(t, uiplacements.NewPreset(
		compactFocusLabel,
		presetSheet,
		[]uiplacements.Key{mustKey(t, bgID)},
	))

	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog(emptySheet, []uiplacements.Preset{preset}, nil))
	catalog = domaintest.Ok(t, catalog.WithLegacyFoldTarget(uiplacements.NewTarget(
		uiplacements.NewLocation(uiplacements.ParseScope("global"), mustKey(t, processRegion)),
		opt.Some(mustKey(t, bgID)),
	)))

	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, baseSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	globalScope := uiplacements.ParseScope("global")
	presetSource := domaintest.Ok(t, uiplacements.NewPresetSource(compactFocusLabel))
	foldExpanded := domaintest.Ok(t, uiplacements.ParseTimelinePosition("outside"))
	foldCollapsed := domaintest.Ok(t, uiplacements.ParseTimelinePosition("inside"))

	inputExpanded := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.Some(foldExpanded))
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, catalog, inputExpanded)))
	bgChange, ok := plan.find(t, processRegion+":"+bgID+":visibility")
	if !ok {
		t.Fatalf("expected global background-activity change when legacy fold is expanded")
	}
	if bgChange.writeScope != globalScope || bgChange.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) || bgChange.target.vis != opt.Some(uiplacements.ParseVisibility("hidden")) {
		t.Fatalf("unexpected bg change")
	}
	filesChange, ok := plan.find(t, headerRegion+":"+filesID+":visibility")
	if !ok || filesChange.writeScope != webRegular {
		t.Fatalf("expected web:regular files change")
	}

	// If legacyFold flips out-of-band before submit, digest verification MUST reject with plan_conflict.
	inputCollapsed := uiplacements.NewPlanInput(webRegular, presetSource, uiplacements.NewPlanView(), opt.Some(foldCollapsed))
	selBoth := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{filesChange.key, bgChange.key}))
	if got := domaintest.Fails(t, uiplacements.DecidePlan(layout, rec, catalog,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputCollapsed).WithSelected(selBoth).WithFreshRevision(fresh))); got != "conflict plan_conflict" {
		t.Fatalf("expected conflict plan_conflict when legacy fold moved, got %q", got)
	}

	// Selecting ONLY web:regular change records ONLY [web:regular] in actual written scopes.
	selLocal := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{filesChange.key}))
	appliedLocal := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, catalog,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputExpanded).WithSelected(selLocal).WithFreshRevision(fresh)))
	if got := readApplied(appliedLocal).scopes; !slices.Equal(got, []uiplacements.Scope{webRegular}) {
		t.Fatalf("expected actual scopes [web:regular]")
	}

	// Selecting BOTH web:regular and global changes records BOTH scopes in actual written scopes.
	appliedBoth := domaintest.Ok(t, uiplacements.DecidePlan(layout, rec, catalog,
		uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, inputExpanded).WithSelected(selBoth).WithFreshRevision(fresh)))
	resBoth := readApplied(appliedBoth)
	if !slices.Equal(resBoth.scopes, []uiplacements.Scope{webRegular, globalScope}) {
		t.Fatalf("expected actual scopes [web:regular global]")
	}
	if resBoth.preset != opt.Some(compactFocusLabel) {
		t.Fatalf("expected preset compact_focus")
	}
}

func TestPlanReleasedBehaviorSuppressesUnchangedUnadoptedEntries(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/navigation.sidebar-conversations"
	sameID := "core/navigation.conversation-create"
	diffID := "core/navigation.conversation-filter"
	var emptyStyle uiplacements.Style
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices

	released := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, sameID, "pinned", "", "web"),
		boundEntry(t, diffID, "pinned", "", "web"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, sameID, "pinned", "", "web"),
		boundEntry(t, diffID, "more", "", "web"),
	}, nil, emptyStyle))

	catalog := domaintest.Ok(t, uiplacements.NewPlanCatalog(released, nil, nil))
	layout := uiplacements.NewLayout(owner, rev, emptySheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	input := uiplacements.NewPlanInput(uiplacements.ParseScope("web:regular"), uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())

	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, catalog, input)))
	if _, found := plan.find(t, region+":"+sameID+":binding"); found {
		t.Fatalf("unadopted entry matching released behavior must not emit a change")
	}
	change, ok := plan.find(t, region+":"+diffID+":binding")
	if !ok {
		t.Fatalf("expected diff change for %s", diffID)
	}
	if change.state != uiplacements.PlanStateNew() || change.current.vis != opt.Some(uiplacements.ParseVisibility("pinned")) || change.target.vis != opt.Some(uiplacements.ParseVisibility("more")) {
		t.Fatalf("unexpected released->recommended diff")
	}
}

func TestDecidePlanRejections(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "mgr"))
	otherOwner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "hub", "other"))
	privateOwner := domaintest.Ok(t, uiplacements.ParseOwner("assistant_private", "hub", "mgr"))
	rev := domaintest.Ok(t, uiplacements.ParseRevision("rev-1"))
	staleRev := domaintest.Ok(t, uiplacements.ParseRevision("rev-0"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("rev-2"))
	recDigest := domaintest.Ok(t, uiplacements.ParseDigest("rec-1"))
	region := "core/conversation.header"
	itemA := "core/conversation.files"
	var emptyStyle uiplacements.Style
	var emptySheet uiplacements.Sheet
	var emptyChoices uiplacements.Choices
	var emptyCatalog uiplacements.PlanCatalog

	baseSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "pinned", "", "web"),
	}, nil, emptyStyle))
	recSheet := mustSheet(t, mustBucket(t, "global", region, []uiplacements.Entry{
		boundEntry(t, itemA, "more", "", "web"),
	}, nil, emptyStyle))
	layout := uiplacements.NewLayout(owner, rev, baseSheet, emptySheet)
	rec := uiplacements.NewRecommendation(recDigest, recSheet, emptyChoices)
	webRegular := uiplacements.ParseScope("web:regular")
	input := uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())
	plan := readPlan(domaintest.Ok(t, uiplacements.ProjectPlan(layout, rec, emptyCatalog, input)))
	validKey := plan.changes[0].key
	validSel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{validKey}))
	unknownKey := domaintest.Ok(t, uiplacements.ParsePlanKey("core/conversation.header:core/conversation.missing:visibility"))
	unknownSel := domaintest.Ok(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{unknownKey}))
	wrongDigest := domaintest.Ok(t, uiplacements.ParsePlanDigest("0000000000000000000000000000000000000000000000000000000000000000"))

	if got := domaintest.Fails(t, uiplacements.NewPlanSelection(nil)); got != "invalid invalid_operation selected" {
		t.Fatalf("empty selection: got %q", got)
	}
	if got := domaintest.Fails(t, uiplacements.NewPlanSelection([]uiplacements.PlanKey{validKey, validKey})); got != "invalid invalid_operation selected" {
		t.Fatalf("duplicate selection: got %q", got)
	}
	if got := domaintest.Fails(t, uiplacements.ParsePlanKey(" ")); got != "invalid invalid_operation selected" {
		t.Fatalf("blank key: got %q", got)
	}

	cases := []struct {
		name   string
		layout uiplacements.Layout
		req    uiplacements.ApplyPlanRequest
		want   string
	}{
		{
			name:   "owner mismatch",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(otherOwner, rev, plan.digest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "refused owner_mismatch",
		},
		{
			name:   "invalid scope",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(uiplacements.ParseScope("bad:scope:extra"), uiplacements.NewRecommendationSource(), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation scope",
		},
		{
			name:   "composer slots without entry presentation",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, uiplacements.NewRecommendationSource(), uiplacements.NewPlanView().WithComposerSlots(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation view",
		},
		{
			name:   "unknown preset",
			layout: layout,
			req: uiplacements.NewApplyPlanRequest(owner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("missing"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation preset",
		},
		{
			name:   "preset on private owner",
			layout: uiplacements.NewLayout(privateOwner, rev, baseSheet, emptySheet),
			req: uiplacements.NewApplyPlanRequest(privateOwner, rev, plan.digest,
				uiplacements.NewPlanInput(webRegular, domaintest.Ok(t, uiplacements.NewPresetSource(uiplacements.ParseLabel("compact_focus"))), uiplacements.NewPlanView(), opt.None[uiplacements.TimelinePosition]())).WithSelected(validSel).WithFreshRevision(fresh),
			want: "invalid invalid_operation preset",
		},
		{
			name:   "empty selection on request",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithFreshRevision(fresh),
			want:   "invalid invalid_operation selected",
		},
		{
			name:   "stale revision",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, staleRev, plan.digest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "conflict revision_conflict",
		},
		{
			name:   "stale digest",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, wrongDigest, input).WithSelected(validSel).WithFreshRevision(fresh),
			want:   "conflict plan_conflict",
		},
		{
			name:   "unknown selected key",
			layout: layout,
			req:    uiplacements.NewApplyPlanRequest(owner, rev, plan.digest, input).WithSelected(unknownSel).WithFreshRevision(fresh),
			want:   "conflict plan_conflict",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := domaintest.Fails(t, uiplacements.DecidePlan(tc.layout, rec, emptyCatalog, tc.req)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
