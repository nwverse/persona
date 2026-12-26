package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PublicOwner returns the public layout owner and its settings key only when manager owns the Hub's public UI
// placements record. Non-public-owner managers return ok=false and never touch the public layout row.
func PublicOwner(hello assistantwire.Hello, manager string) (assistantwire.UIPlacementOwnerRef, string, bool) {
	owner := hello.UIPlacementsOwner
	if owner.Kind != assistantwire.UIPlacementOwnerKindHubPublic || owner.HubScope == "" || owner.ManagerID.String() != manager {
		return assistantwire.UIPlacementOwnerRef{}, "", false
	}
	return owner, settingKey(owner), true
}

// ResolveLegacyFold returns the effective legacy fold boolean for the public owner. Before timeline takeover,
// profileFold wins; after takeover, the boolean is derived from the adopted timeline (with mirrored_fold rollback
// reconciliation applied in memory).
func ResolveLegacyFold(ctx context.Context, st Store, layoutKey string, profileFold bool) bool {
	if st == nil || layoutKey == "" {
		return profileFold
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, layoutKey, &raw)
	if err != nil || !found || len(raw) == 0 {
		return profileFold
	}
	rec, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: raw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil || !rec.TimelineAdopted || rec.TargetFold == nil {
		return profileFold
	}
	return *rec.TargetFold
}

// LegacyFoldPlan is the result of applying the single legacy fold write rule to a stored public layout row.
type LegacyFoldPlan struct {
	Adopted      bool
	Changed      bool
	Diverged     bool
	DerivedFold  bool
	LayoutKey    string
	Stored       json.RawMessage
	Invalidation assistantwire.UIPlacementInvalidation
}

// PlanLegacyFoldWrite applies the unified legacy fold rule to layoutRaw: before takeover Adopted=false; after
// takeover a same-value write leaves the timeline untouched (Changed=false), while a different value moves all seven
// historical fold classes in global scope and keeps narrower scopes intact (Changed=true).
func PlanLegacyFoldWrite(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	targetFold bool,
) (LegacyFoldPlan, error) {
	nextRev := newRevision()
	updated, err := uiplacementsadapt.ApplyLegacyFold(
		uiplacementsadapt.Record{Stored: layoutRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
		targetFold,
		nextRev,
	)
	if err != nil {
		return LegacyFoldPlan{}, err
	}
	derived := targetFold
	if updated.TargetFold != nil {
		derived = *updated.TargetFold
	}
	plan := LegacyFoldPlan{
		Adopted:     updated.TimelineAdopted,
		Changed:     updated.TimelineChanged,
		Diverged:    updated.TimelineDiverged,
		DerivedFold: derived,
		LayoutKey:   settingKey(owner),
		Stored:      updated.Stored,
	}
	if updated.TimelineChanged {
		plan.Invalidation = assistantwire.UIPlacementInvalidation{
			Owner: owner, Revision: nextRev, Scopes: updated.Scopes,
		}
	}
	return plan, nil
}

// LegacyFoldToolPlan describes a validated persona_settings change to assistant.main_background_folded after takeover.
type LegacyFoldToolPlan struct {
	Adopted   bool
	Unchanged bool
	Before    bool
	After     bool
	Layout    LegacyFoldPlan
	LayoutRaw json.RawMessage
}

// PrepareLegacyFoldTool validates a persona_settings write to assistant.main_background_folded against an adopted
// timeline row. When the timeline is unadopted, Adopted=false and the caller falls back to its legacy bool path.
func PrepareLegacyFoldTool(
	layoutRaw json.RawMessage,
	owner assistantwire.UIPlacementOwnerRef,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, error) {
	reconciled, err := uiplacementsadapt.ReconcileTimelineFold(
		uiplacementsadapt.Record{Stored: layoutRaw, EntryPresentation: true, ComposerSlots: true, IncludeTimeline: true},
		PublicTimelineRecommendation(),
		profileFold,
	)
	if err != nil || !reconciled.TimelineAdopted {
		return LegacyFoldToolPlan{Adopted: false}, nil
	}
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return LegacyFoldToolPlan{Adopted: true}, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := true
	if next != nil {
		after = *next
	}
	before := profileFold
	if reconciled.TargetFold != nil {
		before = *reconciled.TargetFold
	}
	if after == before && !reconciled.TimelineDiverged {
		return LegacyFoldToolPlan{Adopted: true, Unchanged: true, Before: before, After: after}, nil
	}
	plan, err := PlanLegacyFoldWrite(layoutRaw, owner, profileFold, after)
	if err != nil {
		return LegacyFoldToolPlan{Adopted: true}, err
	}
	return LegacyFoldToolPlan{
		Adopted:   true,
		Before:    before,
		After:     plan.DerivedFold,
		Layout:    plan,
		LayoutRaw: layoutRaw,
	}, nil
}

// ApplyProfileLegacyFold executes the single unified legacy fold write rule inside a profile edit transaction.
// It updates *currentPtr in place, stages the updated layout row when needed, and returns an optional post-commit
// invalidation callback.
func ApplyProfileLegacyFold(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	readGuarded func(context.Context, string, any) error,
	stage func(string, any),
	publish func(context.Context, assistantwire.UIPlacementInvalidation),
	currentPtr **bool,
	target *bool,
) (func(context.Context), error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || readGuarded == nil {
		*currentPtr = target
		return nil, nil
	}
	var raw json.RawMessage
	if err := readGuarded(ctx, key, &raw); err != nil {
		return nil, err
	}
	profileFold := *currentPtr == nil || **currentPtr
	wantFold := target == nil || *target
	plan, err := PlanLegacyFoldWrite(raw, owner, profileFold, wantFold)
	if err != nil {
		return nil, err
	}
	if !plan.Adopted {
		*currentPtr = target
		return nil, nil
	}
	derived := plan.DerivedFold
	*currentPtr = &derived
	if !plan.Changed {
		return nil, nil
	}
	stage(key, plan.Stored)
	return func(ctx context.Context) { publish(ctx, plan.Invalidation) }, nil
}

// LoadAndPrepareLegacyFoldTool loads the public layout row (preferring a batch snapshot if present) and runs
// PrepareLegacyFoldTool for assistant.main_background_folded.
func LoadAndPrepareLegacyFoldTool(
	ctx context.Context,
	hello assistantwire.Hello,
	manager string,
	st Store,
	snap func(string) json.RawMessage,
	profileFold bool,
	raw json.RawMessage,
	auto bool,
) (LegacyFoldToolPlan, string, error) {
	owner, key, ok := PublicOwner(hello, manager)
	if !ok || st == nil {
		return LegacyFoldToolPlan{}, "", nil
	}
	layoutRaw := snap(key)
	if len(layoutRaw) == 0 {
		_, _ = st.Setting(ctx, key, &layoutRaw)
	}
	plan, err := PrepareLegacyFoldTool(layoutRaw, owner, profileFold, raw, auto)
	return plan, key, err
}
