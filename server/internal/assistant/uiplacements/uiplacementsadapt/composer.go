package uiplacementsadapt

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

const (
	composerActions = "core/composer.actions"
	composerStatus  = "core/composer.status-bar"
)

// ComposerBaseline folds the V1 catalog into the same region used to edit accepted layouts.
func ComposerBaseline(buckets []assistantwire.UIPlacementBucket) []assistantwire.UIPlacementBucket {
	return joinComposer(buckets, nil)
}

func (row storedLayout) layout(unified bool) assistantwire.UIPlacementLayout {
	layout := row.wire()
	if unified {
		layout.Baseline = joinComposer(layout.Baseline, row.Baseline)
		layout.Overrides = joinComposer(layout.Overrides, row.Overrides)
	}
	return layout
}

// A missing half stays unaccepted. With no explicit interleaving, adopted status items precede the
// meter, regardless of the meter's rank among actions. Without status bindings the host keeps its
// original session-specific row (including the Assistant/Agent source and data availability rules).
func joinComposer(buckets []assistantwire.UIPlacementBucket, stored []settingshape.Preserving[storedBucket]) []assistantwire.UIPlacementBucket {
	status := make(map[assistantwire.UIPlacementScope]assistantwire.UIPlacementBucket)
	for _, bucket := range buckets {
		if bucket.RegionID == composerStatus {
			status[bucket.Scope] = bucket
		}
	}
	joined := make([]assistantwire.UIPlacementBucket, 0, len(buckets))
	for index, bucket := range buckets {
		switch bucket.RegionID {
		case composerStatus:
			continue
		case composerActions:
			bar := status[bucket.Scope]
			delete(status, bucket.Scope)
			bucket.Entries = slices.Concat(bar.Entries, bucket.Entries)
			var positions []int
			if stored != nil {
				positions = stored[index].Value().StatusPositions
			}
			bucket.Order = weaveOrder(bucket.Order, bar.Order, positions)
		}
		joined = append(joined, bucket)
	}
	for _, bucket := range buckets {
		if _, alone := status[bucket.Scope]; alone && bucket.RegionID == composerStatus {
			joined = append(joined, assistantwire.UIPlacementBucket{Scope: bucket.Scope, RegionID: composerActions, Entries: bucket.Entries, Order: bucket.Order})
		}
	}
	return joined
}

// Only the interleaving is new storage. The two V1 orders remain authoritative, including after an
// older Manager rearranges one of them without understanding composer_status_positions.
func weaveOrder(actions, status []assistantwire.UIPlacementID, positions []int) []assistantwire.UIPlacementID {
	if len(positions) == 0 {
		return slices.Concat(status, actions)
	}
	order := make([]assistantwire.UIPlacementID, 0, len(actions)+len(status))
	for rank, id := range status {
		if rank < len(positions) {
			count := min(len(actions), max(0, positions[rank]-len(order)))
			order = append(order, actions[:count]...)
			actions = actions[count:]
		}
		order = append(order, id)
	}
	return append(order, actions...)
}

// A narrower status binding can first appear after inherited actions. Resolve the historical
// group order after inheritance, without inventing an order override or accepting absent entries.
func (row storedLayout) effectiveComposer(buckets []assistantwire.UIPlacementBucket, unified bool) {
	if !unified {
		legacyComposer(buckets)
		return
	}
	interleaved := make(map[assistantwire.UIPlacementScope]bool)
	for _, sheet := range [][]settingshape.Preserving[storedBucket]{row.Baseline, row.Overrides} {
		for _, item := range sheet {
			bucket := item.Value()
			if bucket.RegionID == composerActions && len(bucket.StatusPositions) != 0 {
				interleaved[bucket.Scope] = true
			}
		}
	}
	status := row.statusIDs()
	for _, bucket := range buckets {
		if bucket.RegionID != composerActions {
			continue
		}
		_, formFactor, _ := strings.Cut(bucket.Scope.String(), ":")
		if interleaved["global"] || interleaved[bucket.Scope] || interleaved[assistantwire.UIPlacementScope(formFactor)] {
			continue
		}
		slices.SortStableFunc(bucket.Entries, func(left, right assistantwire.UIPlacementEntry) int {
			if status[left.ID] == status[right.ID] {
				return 0
			}
			if status[left.ID] {
				return -1
			}
			return 1
		})
	}
}

func (row storedLayout) statusIDs() map[assistantwire.UIPlacementID]bool {
	status := map[assistantwire.UIPlacementID]bool{
		"core/composer.status-source": true, "core/composer.status-workspace": true, "core/composer.status-quota": true,
	}
	for _, sheet := range [][]settingshape.Preserving[storedBucket]{row.Baseline, row.Overrides} {
		for _, item := range sheet {
			bucket := item.Value()
			if bucket.RegionID == composerStatus {
				for _, entry := range bucket.Entries {
					status[entry.Value().ID] = true
				}
				for _, id := range bucket.Order {
					status[id] = true
				}
			}
		}
	}
	return status
}

func (row storedLayout) mergeComposer(layout assistantwire.UIPlacementLayout) storedLayout {
	status := row.statusIDs()
	row.Revision = layout.Revision
	row.Baseline = splitComposer(row.Baseline, layout.Baseline, status)
	row.Overrides = splitComposer(row.Overrides, layout.Overrides, status)
	return row
}

func splitComposer(before []settingshape.Preserving[storedBucket], after []assistantwire.UIPlacementBucket, status map[assistantwire.UIPlacementID]bool) []settingshape.Preserving[storedBucket] {
	legacy := bucketValues(before)
	indices := make(map[bucketKey]int, len(legacy))
	for index, bucket := range legacy {
		indices[bucketKey{bucket.Scope, bucket.RegionID}] = index
	}
	put := func(bucket assistantwire.UIPlacementBucket) {
		if index, exists := indices[bucketKey{bucket.Scope, bucket.RegionID}]; exists {
			legacy[index] = bucket
		} else {
			legacy = append(legacy, bucket)
		}
	}
	positions := make(map[assistantwire.UIPlacementScope][]int)
	for _, bucket := range after {
		if bucket.RegionID != composerActions {
			put(bucket)
			continue
		}
		actions := assistantwire.UIPlacementBucket{Scope: bucket.Scope, RegionID: composerActions, Limit: bucket.Limit, Variant: bucket.Variant}
		bar := assistantwire.UIPlacementBucket{Scope: bucket.Scope, RegionID: composerStatus}
		if index, exists := indices[bucketKey{bar.Scope, bar.RegionID}]; exists {
			bar.Limit, bar.Variant = legacy[index].Limit, legacy[index].Variant
		}
		for _, entry := range bucket.Entries {
			if status[entry.ID] {
				bar.Entries = append(bar.Entries, entry)
			} else {
				actions.Entries = append(actions.Entries, entry)
			}
		}
		var ranks []int
		interleaved := false
		for rank, id := range bucket.Order {
			if status[id] {
				bar.Order = append(bar.Order, id)
				ranks = append(ranks, rank)
				interleaved = len(actions.Order) > 0
			} else {
				actions.Order = append(actions.Order, id)
			}
		}
		if interleaved {
			positions[bucket.Scope] = ranks
		}
		for _, part := range []assistantwire.UIPlacementBucket{actions, bar} {
			_, existed := indices[bucketKey{part.Scope, part.RegionID}]
			if existed || len(part.Entries)+len(part.Order) > 0 || part.Limit != nil || part.Variant != "" {
				put(part)
			}
		}
	}
	merged := mergeBuckets(before, legacy)
	for index, item := range merged {
		bucket := item.Value()
		if bucket.RegionID == composerActions {
			bucket.StatusPositions = positions[bucket.Scope]
			merged[index] = item.With(bucket)
		}
	}
	return merged
}

// Downgrade only the response, never the input to Decide: a V1 order edit must not persist this fallback.
func legacyComposer(buckets []assistantwire.UIPlacementBucket) {
	for _, bucket := range buckets {
		if bucket.RegionID != composerActions && bucket.RegionID != composerStatus {
			continue
		}
		for index, entry := range bucket.Entries {
			entry.Slot, entry.Variant = "", ""
			if bucket.RegionID == composerStatus && entry.Visibility == assistantwire.UIPlacementVisibilityMore {
				entry.Visibility = assistantwire.UIPlacementVisibilityPinned
			}
			bucket.Entries[index] = entry
		}
	}
}
