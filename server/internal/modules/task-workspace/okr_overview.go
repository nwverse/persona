package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// okrOverviewKeyResult is the compact KR summary for the all-directions overview. It deliberately carries only the
// fields the list renders: identity, title, optional scale and status badge. Criteria, notes, linked tasks and points
// are never read for the overview.
type okrOverviewKeyResult struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Scale  string `json:"scale,omitempty"`
	Status string `json:"status,omitempty"`
}

// okrOverviewItem is one enabled OKR direction in the cross-direction overview. The server never returns a direction
// status, score, percentage or rank: the direction itself only has an objective and its KRs.
type okrOverviewItem struct {
	DirectionID   string                 `json:"direction_id"`
	DirectionName string                 `json:"direction_name"`
	Objective     string                 `json:"objective"`
	KeyResults    []okrOverviewKeyResult `json:"key_results"`
	UpdatedAt     time.Time              `json:"updated_at"`
	LegacyChanged bool                   `json:"legacy_changed"`
}

// okrOverviewResponse keeps items non-nil so an empty workspace serializes as {"items":[]}.
type okrOverviewResponse struct {
	Items []okrOverviewItem `json:"items"`
}

// overview returns the manager-scoped, active directions that have OKR enabled, in the order config.Directions
// provides. Every active direction without an import receipt is lazily imported once; a corrupt or over-budget legacy
// direction is skipped instead of failing the whole overview.
func (s *okrStore) overview(ctx context.Context) (okrOverviewResponse, error) {
	if err := s.ready(); err != nil {
		return okrOverviewResponse{}, err
	}
	// Record-only deployments expose no direction list; there is nothing to enumerate rather than a storage error.
	if s.directions == nil {
		return okrOverviewResponse{Items: []okrOverviewItem{}}, nil
	}
	listed, err := s.directions.Directions(ctx)
	if err != nil {
		return okrOverviewResponse{}, okrUnavailablef("list directions: %v", err)
	}

	type overviewDirection struct {
		okrDirection
		name string
	}
	active := make([]overviewDirection, 0, len(listed))
	for _, view := range listed {
		// Ended/archived directions leave the overview even though their records stay readable.
		if !view.EndedAt.IsZero() {
			continue
		}
		d, err := okrDirectionOf(view)
		if err != nil {
			return okrOverviewResponse{}, err
		}
		name := view.Name
		if name == "" {
			name = view.Title
		}
		active = append(active, overviewDirection{okrDirection: d, name: name})
	}
	if len(active) == 0 {
		return okrOverviewResponse{Items: []okrOverviewItem{}}, nil
	}

	// One batched point read covers both the main OKR record and the import receipt for every direction.
	keys := make([]modapi.RecordLogicalKey, 0, 2*len(active))
	for _, d := range active {
		keys = append(keys, okrKey(okrMainKey(d.key)), okrKey(okrImportKey(d.key)))
	}
	records, err := s.getRecordsBatch(ctx, directionOKRCollection, keys)
	if err != nil {
		return okrOverviewResponse{}, err
	}

	// Directions without a receipt are imported lazily. A single direction whose legacy source is corrupt or exceeds
	// the import budget is isolated: skip its row instead of turning the overview into a 500.
	imported := make(map[modapi.WorkspaceDirectionKey]struct{})
	for _, d := range active {
		if _, ok := records[okrImportKey(d.key)]; ok {
			continue
		}
		if _, err := s.ensureLegacyImport(ctx, d.okrDirection); err != nil {
			if isPerDirectionOverviewFailure(err) {
				continue
			}
			return okrOverviewResponse{}, err
		}
		imported[d.key] = struct{}{}
	}
	if len(imported) > 0 {
		importKeys := make([]modapi.RecordLogicalKey, 0, 2*len(imported))
		for _, d := range active {
			if _, ok := imported[d.key]; ok {
				importKeys = append(importKeys, okrKey(okrMainKey(d.key)), okrKey(okrImportKey(d.key)))
			}
		}
		more, err := s.getRecordsBatch(ctx, directionOKRCollection, importKeys)
		if err != nil {
			return okrOverviewResponse{}, err
		}
		for key, record := range more {
			records[key] = record
		}
	}

	type overviewCandidate struct {
		direction overviewDirection
		okr       directionOKR
		receipt   *legacyImport
	}
	candidates := make([]overviewCandidate, 0, len(active))
	for _, d := range active {
		mainRecord := records[okrMainKey(d.key)]
		if mainRecord == nil {
			// No enabled OKR exists yet (including a metrics-only direction).
			continue
		}
		var okr directionOKR
		if err := json.Unmarshal(mainRecord.Data, &okr); err != nil {
			// A corrupt main record is isolated to its own direction.
			continue
		}
		if !okr.Enabled {
			// Metrics-only directions never occupy an overview row.
			continue
		}
		var receipt *legacyImport
		if receiptRecord := records[okrImportKey(d.key)]; receiptRecord != nil {
			var parsed legacyImport
			if err := json.Unmarshal(receiptRecord.Data, &parsed); err != nil {
				// The receipt gates legacy change detection; without a valid one the direction is skipped rather than
				// shown with an unknown change flag.
				continue
			}
			receipt = &parsed
		}
		candidates = append(candidates, overviewCandidate{direction: d, okr: okr, receipt: receipt})
	}
	if len(candidates) == 0 {
		return okrOverviewResponse{Items: []okrOverviewItem{}}, nil
	}

	// One collection high-water comparison for the whole overview; only directions whose legacy head moved pay for a
	// full digest scan.
	heads, err := s.legacyHeads(ctx)
	if err != nil {
		return okrOverviewResponse{}, err
	}

	items := make([]okrOverviewItem, 0, len(candidates))
	for _, candidate := range candidates {
		legacyChanged := false
		if candidate.receipt != nil {
			legacyChanged, err = s.receiptLegacyChanged(ctx, candidate.direction.key, candidate.receipt, heads)
			if err != nil {
				if isPerDirectionOverviewFailure(err) {
					// A broken legacy source for one direction must not fail the others; keep its row without the flag.
					legacyChanged = false
				} else {
					return okrOverviewResponse{}, err
				}
			}
		}
		krs := make([]okrOverviewKeyResult, 0, len(candidate.okr.KeyResults))
		for _, kr := range candidate.okr.KeyResults {
			krs = append(krs, okrOverviewKeyResult{
				ID:     kr.ID,
				Title:  kr.Title,
				Scale:  kr.Scale,
				Status: kr.Status,
			})
		}
		items = append(items, okrOverviewItem{
			DirectionID:   candidate.direction.id,
			DirectionName: candidate.direction.name,
			Objective:     candidate.okr.Objective,
			KeyResults:    krs,
			UpdatedAt:     candidate.okr.UpdatedAt,
			LegacyChanged: legacyChanged,
		})
	}
	return okrOverviewResponse{Items: items}, nil
}

// getRecordsBatch performs bounded point reads in chunks of at most RecordGetKeys and continues with the unconsumed
// key suffix when the engine answers a prefix, exactly as the record contract requires.
func (s *okrStore) getRecordsBatch(ctx context.Context, collection string, keys []modapi.RecordLogicalKey) (map[string]*modapi.StorageRecord, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	found := make(map[string]*modapi.StorageRecord, len(keys))
	for start := 0; start < len(keys); start += modapi.RecordGetKeys {
		end := min(start+modapi.RecordGetKeys, len(keys))
		batch := keys[start:end]
		offset := 0
		for offset < len(batch) {
			result, err := s.records.Get(ctx, modapi.RecordGetQuery{
				Collection: modapi.RecordCollection(collection),
				Keys:       batch[offset:],
			})
			if err != nil {
				return nil, classifyOKRRecordError(err)
			}
			for i := range result.Results {
				lookup := result.Results[i]
				if lookup.Found && lookup.Record != nil {
					found[string(lookup.Key)] = lookup.Record
				}
			}
			consumed := result.Consumed
			if consumed <= 0 {
				// A compliant engine consumes at least one key; never loop forever on a misbehaving backend.
				consumed = len(batch) - offset
			}
			offset += consumed
			if offset > len(batch) {
				offset = len(batch)
			}
		}
	}
	return found, nil
}

// isPerDirectionOverviewFailure reports errors scoped to one direction's own legacy data: corrupt records, oversized
// sources and invalid payloads. Infrastructure failures (unavailable/busy storage, context cancellation) propagate so
// the route keeps its 503/499 semantics.
func isPerDirectionOverviewFailure(err error) bool {
	return errors.Is(err, errOKRInvalid)
}
