package uiplacementshttp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// PublicTimelineRecommendation returns the public entry-presentation recommendation with the timeline catalog attached.
// The assistant composition root shares this with the HTTP and settings tool paths so derived fold evaluation uses one catalog.
func PublicTimelineRecommendation() assistantwire.UIPlacementRecommendation {
	return timelineRecommendation(presentationRecommendation(publicRecommendation(), true))
}

// SettingKey returns the settings row key for one placement owner.
func SettingKey(owner assistantwire.UIPlacementOwnerRef) string {
	return settingKey(owner)
}

// timelineCatalogHosts lists every host that supports public timeline placement settings.
var timelineCatalogHosts = []string{"web", "ios", "macos", "android", "harmony"}

// timelineRecommendation adds the negotiated timeline catalog and baseline to a copy of the selected legacy
// recommendation. The digest is then recomputed over the complete payload; old requests never receive this copy.
func timelineRecommendation(base assistantwire.UIPlacementRecommendation) assistantwire.UIPlacementRecommendation {
	rec := base
	entries := make([]assistantwire.UIPlacementTimelineEntry, 0, len(assistantwire.UIPlacementTimelineClassIDs))
	catalog := make([]assistantwire.UIPlacementTimelineCatalogEntry, 0, len(assistantwire.UIPlacementTimelineClassIDs))
	for _, class := range assistantwire.UIPlacementTimelineClassIDs {
		position := defaultTimelinePosition(class)
		entries = append(entries, assistantwire.UIPlacementTimelineEntry{ClassID: class, Position: position})
		catalog = append(catalog, assistantwire.UIPlacementTimelineCatalogEntry{
			ClassID: class, Hosts: slices.Clone(timelineCatalogHosts), DefaultPosition: position,
		})
	}
	rec.Timeline = &assistantwire.UIPlacementTimelineRecommendation{
		Catalog: catalog,
		Baseline: []assistantwire.UIPlacementTimelineBucket{{
			Scope:             "global",
			Entries:           entries,
			InitialDisclosure: assistantwire.UIPlacementTimelineDisclosureCollapsed,
			Grouping:          assistantwire.UIPlacementTimelineGroupingAdjacent,
			Style:             assistantwire.UIPlacementTimelineStyleCompact,
		}},
		Disclosures: assistantwire.UIPlacementTimelineDisclosures,
		Groupings:   assistantwire.UIPlacementTimelineGroupings,
		Styles:      assistantwire.UIPlacementTimelineStyles,
	}
	rec.Digest = ""
	return withDigest(rec)
}

// The seven classes already produced by the legacy background fold start inside the group. Newer cards, receipts,
// briefings and records start as separate timeline entries; an explicit adoption or edit can change every position.
func defaultTimelinePosition(class assistantwire.UIPlacementTimelineClassID) assistantwire.UIPlacementTimelinePosition {
	switch class {
	case assistantwire.UIPlacementTimelineClassIDSupervision,
		assistantwire.UIPlacementTimelineClassIDConversationRelay,
		assistantwire.UIPlacementTimelineClassIDPatrolFollowup,
		assistantwire.UIPlacementTimelineClassIDScheduledTask,
		assistantwire.UIPlacementTimelineClassIDSettledApproval,
		assistantwire.UIPlacementTimelineClassIDExtensionInfo,
		assistantwire.UIPlacementTimelineClassIDTaskDoneNotice:
		return assistantwire.UIPlacementTimelinePositionInside
	default:
		return assistantwire.UIPlacementTimelinePositionOutside
	}
}

func hasTimelineOperations(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		switch op.Op {
		case assistantwire.UIPlacementOpAdoptTimelineBaseline,
			assistantwire.UIPlacementOpTakeOverTimeline,
			assistantwire.UIPlacementOpSetTimelinePosition,
			assistantwire.UIPlacementOpSetTimelineScene,
			assistantwire.UIPlacementOpClearTimelineOverride:
			return true
		}
	}
	return false
}

func hasTimelineAdoption(operations []assistantwire.UIPlacementOp) bool {
	for _, op := range operations {
		if op.Op == assistantwire.UIPlacementOpAdoptTimelineBaseline || op.Op == assistantwire.UIPlacementOpTakeOverTimeline {
			return true
		}
	}
	return false
}

// timelineAdoptionPending inspects only the stored adoption marker. A missing section is the unadopted zero value;
// malformed JSON reports false so the normal row decode rejects the request before any profile read.
func timelineAdoptionPending(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var row struct {
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return false
	}
	if len(row.Timeline) == 0 || string(row.Timeline) == "null" {
		return true
	}
	var section struct {
		Adopted bool `json:"adopted"`
	}
	if err := json.Unmarshal(row.Timeline, &section); err != nil {
		return false
	}
	return !section.Adopted
}

// readTimelineFold performs the one authoritative legacy read needed by a first adoption. Later adoptions and every
// other timeline edit leave fold nil and therefore never touch the profile store.
func (h handler) readTimelineFold(ctx context.Context, raw json.RawMessage, fold *bool) (*bool, error) {
	if fold != nil || h.backgroundActivity == nil || !timelineAdoptionPending(raw) {
		return fold, nil
	}
	value, err := h.backgroundActivity.Folded(ctx)
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func timelineRecommendationForView(view placementView) assistantwire.UIPlacementRecommendation {
	if view.timeline && view.recommendation.Timeline != nil {
		return view.recommendation
	}
	return timelineRecommendation(view.recommendation)
}

// reconcileReadWithFold resolves adopted timeline rollback divergence (mirrored_fold != profileFold) and returns
// the read record to project plus the effective fold boolean (derived from timeline once adopted, or profileFold before).
func reconcileReadWithFold(raw json.RawMessage, view placementView, profileFold bool) (uiplacementsadapt.Record, bool, bool, error) {
	record := view.record(raw)
	reconciled, err := uiplacementsadapt.ReconcileTimelineFold(record, timelineRecommendationForView(view), profileFold)
	if err != nil {
		return record, profileFold, false, err
	}
	effectiveFold := profileFold
	if reconciled.TargetFold != nil {
		effectiveFold = *reconciled.TargetFold
	}
	return reconciled, effectiveFold, reconciled.TimelineAdopted, nil
}

// applyAdoptedLegacyFoldInBatch applies the unified legacy fold rule to an already-adopted layout batch that also
// touched the legacy core/message.background-activity leaf. It runs the unified handler against workingRaw (so same-value
// writes leave the timeline untouched and different-value writes move all seven global legacy classes while preserving
// narrower scopes), then grafts the resulting timeline onto update.Stored while keeping update's revision, layout edits,
// and protected-undo marker intact.
func applyAdoptedLegacyFoldInBatch(
	bridge *BackgroundActivityBridge,
	workingRaw json.RawMessage,
	update *uiplacementsadapt.Record,
	view placementView,
	ops []assistantwire.UIPlacementOp,
	profileFold bool,
) error {
	applyPlanBG := applyPlanTargetsBackgroundActivity(ops)
	if (!backgroundActivityVisibilityTouched(ops) && !applyPlanBG) || update == nil || update.Rejection != nil || len(update.Stored) == 0 {
		return nil
	}
	var targetVis assistantwire.UIPlacementVisibility
	if requested, ok := backgroundActivityVisibility(ops); ok {
		targetVis = requested
	} else if applyPlanBG {
		synced, ok := applyPlanBackgroundSync(workingRaw, update.Stored, view, ops)
		if !ok {
			return nil
		}
		targetVis = synced
	} else if synced, ok := backgroundCommittedSync(workingRaw, update.Stored, view, ops); ok {
		targetVis = synced
	} else {
		return nil
	}
	targetFold, supported := BackgroundActivityFolded(targetVis)
	if !supported {
		return errUnsupportedBackgroundVisibility
	}
	timelineRec := timelineRecommendationForView(view)
	nextRev := newRevision()
	if update.Receipt != nil && update.Receipt.Layout.Revision != "" {
		nextRev = update.Receipt.Layout.Revision
	}
	foldRecord, err := bridge.ApplyLegacyFold(view.record(workingRaw), timelineRec, profileFold, targetFold, nextRev)
	if err != nil {
		return err
	}
	if !foldRecord.TimelineAdopted {
		return nil
	}
	update.TimelineAdopted = true
	update.TargetFold = foldRecord.TargetFold
	if !foldRecord.TimelineChanged {
		return nil
	}
	merged, err := replaceStoredTimeline(update.Stored, foldRecord.Stored)
	if err != nil {
		return err
	}
	update.Stored = merged
	for _, scope := range foldRecord.Scopes {
		if scope != "" && !slices.Contains(update.Scopes, scope) {
			update.Scopes = append(update.Scopes, scope)
		}
	}
	if update.Receipt != nil && view.timeline {
		state, err := uiplacementsadapt.Read(view.record(update.Stored), view.recommendation)
		if err != nil {
			return err
		}
		update.Receipt.Layout.Timeline = state.Layout.Timeline
	}
	return nil
}

func replaceStoredTimeline(dst, src json.RawMessage) (json.RawMessage, error) {
	var dstMap, srcMap map[string]json.RawMessage
	if err := json.Unmarshal(dst, &dstMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(src, &srcMap); err != nil {
		return nil, err
	}
	if timelineRaw, ok := srcMap["timeline"]; ok {
		dstMap["timeline"] = timelineRaw
	}
	return json.Marshal(dstMap)
}
