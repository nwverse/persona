package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// This file owns the one-time, read-only import of the frozen legacy OKR collections into the new independent
// direction_okr / direction_metrics records. The legacy collections are never written back. Selection follows the old
// mainline pointer precedence (scopeCandidateBeats) and never falls back from a winning tenure to another tenure.

const legacyEvidencePrefix = "kr-status-"

// legacyEvidence is the minimal okr_evidence record shape used for importable KR status milestones.
type legacyEvidence struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	OccurredAt time.Time `json:"occurred_at"`
	Title      string    `json:"title"`
	Detail     string    `json:"detail"`
	Reference  string    `json:"reference"`
}

func okrEvidencePrefix(direction, tenure, cycle string) []byte {
	return []byte("e/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

// legacyCandidate is one a/ active pointer with the status of its referenced snapshot.
type legacyCandidate struct {
	tenure    string
	cycleID   string
	tier      int
	updatedAt time.Time
	revision  uint64
}

// selectLegacySource reads every a/ pointer and its snapshot and applies the unchanged scopeCandidateBeats order.
// It deliberately does not scan c/ or p/ records when no pointer exists, and does not fall back to another tenure
// when the winner is closed or hidden.
func (s *okrStore) selectLegacySource(ctx context.Context, direction string) (legacyCandidate, []legacyCandidate, error) {
	pointers, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc,
		okrActivePrefix(direction), okrPrefixEnd(okrActivePrefix(direction)))
	if err != nil {
		return legacyCandidate{}, nil, err
	}
	var candidates []legacyCandidate
	for i := range pointers {
		var pointer okrActivePointer
		if err := json.Unmarshal(pointers[i].Data, &pointer); err != nil {
			return legacyCandidate{}, nil, okrCorruptf("active pointer %q: %v", pointers[i].Key, err)
		}
		if pointer.TenureID == "" {
			continue
		}
		candidate := legacyCandidate{
			tenure:    string(pointer.TenureID),
			cycleID:   string(pointer.CycleID),
			tier:      okrScopeOpenCycle,
			updatedAt: pointer.UpdatedAt,
		}
		if pointer.CycleID != "" {
			snapshot, record, err := s.cycleSnapshot(ctx, direction, string(pointer.TenureID), string(pointer.CycleID))
			if err != nil {
				return legacyCandidate{}, nil, err
			}
			if record != nil {
				candidate.revision = snapshot.Revision
				if snapshot.Cycle.Status == okrwire.CycleStatusActive {
					candidate.tier = okrScopeActiveCycle
				}
				if snapshot.UpdatedAt.After(candidate.updatedAt) {
					candidate.updatedAt = snapshot.UpdatedAt
				}
			}
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return legacyCandidate{}, candidates, nil
	}
	manager, err := s.managerTenure(ctx, direction)
	if err != nil {
		return legacyCandidate{}, nil, err
	}
	best := candidates[0]
	for i := 1; i < len(candidates); i++ {
		if scopeCandidateBeats(candidates[i].asScope(), best.asScope(), manager) {
			best = candidates[i]
		}
	}
	return best, candidates, nil
}

func (c legacyCandidate) asScope() okrScopeCandidate {
	return okrScopeCandidate{
		tenure: c.tenure, tier: c.tier, updatedAt: c.updatedAt, revision: c.revision,
	}
}

func okrCorruptf(format string, args ...any) error {
	return okrFail(okrCodeUnavailable, errOKRInvalid, "unreadable legacy OKR data: "+format, args...)
}

func (s *okrStore) cycleSnapshot(ctx context.Context, direction, tenure, cycleID string) (okrwire.CycleSnapshot, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, okrStateCollection, okrCycleKey(direction, tenure, cycleID))
	if err != nil {
		return okrwire.CycleSnapshot{}, nil, err
	}
	if record == nil {
		return okrwire.CycleSnapshot{}, nil, nil
	}
	var snapshot okrwire.CycleSnapshot
	if err := json.Unmarshal(record.Data, &snapshot); err != nil {
		return okrwire.CycleSnapshot{}, nil, okrCorruptf("cycle snapshot %q: %v", record.Key, err)
	}
	return snapshot, record, nil
}

func (s *okrStore) legacyControls(ctx context.Context, direction, tenure string) (okrwire.ControlsState, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, okrStateCollection, okrControlsKey(direction, tenure))
	if err != nil {
		return okrwire.ControlsState{}, nil, err
	}
	if record == nil {
		return okrwire.ControlsState{}, nil, nil
	}
	var controls okrwire.ControlsState
	if err := json.Unmarshal(record.Data, &controls); err != nil {
		return okrwire.ControlsState{}, nil, okrCorruptf("controls %q: %v", record.Key, err)
	}
	return controls, record, nil
}

// ensureLegacyImport returns the one-time receipt, importing eligible legacy records exactly once per direction.
// The receipt gates every later access, including explicit skips, so a skipped or new direction is never reopened by
// legacy data after the user starts a new objective.
func (s *okrStore) ensureLegacyImport(ctx context.Context, direction string) (*legacyImport, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	direction = strings.TrimSpace(direction)
	if direction == "" {
		return nil, okrInvalid("direction_id is required")
	}
	receiptRecord, err := s.get(ctx, directionOKRCollection, okrImportKey(direction))
	if err != nil {
		return nil, err
	}
	if receiptRecord != nil {
		var receipt legacyImport
		if err := json.Unmarshal(receiptRecord.Data, &receipt); err != nil {
			return nil, okrCorruptf("import receipt %q: %v", receiptRecord.Key, err)
		}
		return &receipt, nil
	}

	receipt, ops, err := s.buildLegacyImport(ctx, direction)
	if err != nil {
		return nil, err
	}
	if err := s.commitImport(ctx, ops); err != nil {
		if errors.Is(err, errOKRConflict) {
			// A concurrent first access won the Expected:0 receipt race. Read its result instead of overwriting.
			record, getErr := s.get(ctx, directionOKRCollection, okrImportKey(direction))
			if getErr == nil && record != nil {
				var winner legacyImport
				if json.Unmarshal(record.Data, &winner) == nil {
					return &winner, nil
				}
			}
		}
		return nil, err
	}
	return receipt, nil
}

// buildLegacyImport reads the source, maps every eligible record and prepares the atomic batch. It performs no
// writes; any capacity or decode failure rejects the whole direction before commit.
func (s *okrStore) buildLegacyImport(ctx context.Context, direction string) (*legacyImport, []modapi.RecordOperation, error) {
	now := s.now().UTC()
	heads, err := s.legacyHeads(ctx)
	if err != nil {
		return nil, nil, err
	}

	winner, _, err := s.selectLegacySource(ctx, direction)
	if err != nil {
		return nil, nil, err
	}
	receipt := &legacyImport{
		DirectionID: direction,
		SourceHeads: heads,
		ImportedAt:  now,
	}

	var ops []modapi.RecordOperation
	if winner.tenure == "" {
		receipt.SkippedReason = legacySkipNoPointer
		digest, err := s.computeLegacyDigest(ctx, direction, "", "")
		if err != nil {
			return nil, nil, err
		}
		receipt.SourceDigest = digest
	} else {
		receipt.SourceTenureID = winner.tenure
		receipt.SourceCycleID = winner.cycleID
		snapshot, _, err := s.cycleSnapshot(ctx, direction, winner.tenure, winner.cycleID)
		if err != nil {
			return nil, nil, err
		}
		controls, controlRecord, err := s.legacyControls(ctx, direction, winner.tenure)
		if err != nil {
			return nil, nil, err
		}
		digest, err := s.computeLegacyDigest(ctx, direction, winner.tenure, winner.cycleID)
		if err != nil {
			return nil, nil, err
		}
		receipt.SourceDigest = digest

		switch {
		case snapshot.Cycle.Status != okrwire.CycleStatusActive:
			receipt.SkippedReason = legacySkipNotActive
		case controlRecord == nil:
			receipt.SkippedReason = legacySkipNotVisible
		case !controls.UIVisible:
			receipt.SkippedReason = legacySkipNotVisible
		case !controls.TargetAccepted:
			receipt.SkippedReason = legacySkipNotAccepted
		default:
			krNotes, err := s.mapLegacyKRNotes(ctx, direction, winner, snapshot)
			if err != nil {
				return nil, nil, err
			}
			okrRecord := mapLegacyOKR(direction, snapshot, krNotes, now)
			metricsRecord, points, err := s.mapLegacyMetrics(ctx, direction, winner, snapshot)
			if err != nil {
				return nil, nil, err
			}
			if err := validateImportCapacity(okrRecord, krNotes, metricsRecord, points); err != nil {
				return nil, nil, err
			}
			receipt.ImportedOKR = true
			ops = append(ops, mustPut(directionOKRCollection, okrMainKey(direction),
				[]byte(okrMainKey(direction)), okrRecord))
			for i := range krNotes {
				note := krNotes[i]
				ops = append(ops, mustPut(directionOKRCollection, okrNoteKey(direction, note.KRID, note.ID),
					okrNoteSortKey(direction, note.KRID, note.At, note.ID), note))
			}
			if metricsRecord != nil {
				receipt.ImportedMetrics = true
				ops = append(ops, mustPut(directionMetricsCollection, metricsMainKey(direction),
					[]byte(metricsMainKey(direction)), metricsRecord))
				for i := range points {
					point := points[i]
					ops = append(ops, mustPut(directionMetricsCollection,
						metricPointKey(direction, point.MetricID, point.ID),
						metricPointSortKey(direction, point.MetricID, point.At, point.Order, point.ID), point))
				}
			}
		}
	}

	receiptOp := mustPut(directionOKRCollection, okrImportKey(direction),
		[]byte(okrImportKey(direction)), receipt)
	ops = append([]modapi.RecordOperation{receiptOp}, ops...)
	if err := validateImportBatch(ops); err != nil {
		return nil, nil, err
	}
	return receipt, ops, nil
}

func (s *okrStore) commitImport(ctx context.Context, ops []modapi.RecordOperation) error {
	// The receipt is the Expected:0 gate for the whole direction import. All operations are new keys, so the batch
	// either commits entirely or leaves the legacy collections and the new collections untouched.
	_, err := s.records.Commit(ctx, modapi.RecordCommitRequest{Ops: ops})
	if err != nil {
		return classifyOKRRecordError(err)
	}
	return nil
}

// mapLegacyKRNotes builds exactly one merged progress note per key result that has any history content.
func (s *okrStore) mapLegacyKRNotes(ctx context.Context, direction string, winner legacyCandidate, snapshot okrwire.CycleSnapshot) ([]progressNote, error) {
	evidenceAt, err := s.loadLegacyEvidenceTimes(ctx, direction, winner.tenure, winner.cycleID)
	if err != nil {
		return nil, err
	}
	notes := make([]progressNote, 0, len(snapshot.KeyResults))
	for i := range snapshot.KeyResults {
		kr := snapshot.KeyResults[i]
		noteText := mergeLegacyKRText(kr)
		if noteText == "" {
			continue
		}
		at := kr.VerifiedAt
		if at.IsZero() {
			if t, ok := evidenceAt[string(kr.ID)]; ok {
				at = t
			}
		}
		if at.IsZero() {
			at = snapshot.UpdatedAt
		}
		if at.IsZero() {
			at = s.now().UTC()
		}
		noteID := "legacy-" + okrIDHash(direction+"\x00"+winner.tenure+"\x00"+winner.cycleID+"\x00"+string(kr.ID))
		notes = append(notes, progressNote{
			ID: noteID, DirectionID: direction, KRID: string(kr.ID), Text: noteText, At: at.UTC(),
		})
	}
	return notes, nil
}

func mergeLegacyKRText(kr okrwire.CycleKeyResult) string {
	var b strings.Builder
	add := func(label, value string) {
		value = strings.TrimSpace(value)
		if value != "" {
			fmt.Fprintf(&b, "%s: %s\n", label, value)
		}
	}
	add("Reason", kr.Reason)
	add("Gap", kr.Gap)
	add("Next", kr.Next)
	for _, link := range kr.Evidence {
		title := strings.TrimSpace(link.Title)
		url := strings.TrimSpace(link.URL)
		switch {
		case title != "" && url != "":
			fmt.Fprintf(&b, "Evidence: %s (%s)\n", title, url)
		case title != "":
			fmt.Fprintf(&b, "Evidence: %s\n", title)
		case url != "":
			fmt.Fprintf(&b, "Evidence: %s\n", url)
		}
	}
	if commit := strings.TrimSpace(kr.VerifiedCommit); commit != "" {
		fmt.Fprintf(&b, "Verified commit: %s\n", commit)
	}
	return strings.TrimSpace(b.String())
}

// loadLegacyEvidenceTimes reads kr-status milestone evidence and maps the latest occurrence per referenced KR.
func (s *okrStore) loadLegacyEvidenceTimes(ctx context.Context, direction, tenure, cycle string) (map[string]time.Time, error) {
	prefix := okrEvidencePrefix(direction, tenure, cycle)
	records, err := s.scanAll(ctx, okrEvidenceCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, err
	}
	times := map[string]time.Time{}
	for i := range records {
		var evidence legacyEvidence
		if err := json.Unmarshal(records[i].Data, &evidence); err != nil {
			return nil, okrCorruptf("evidence %q: %v", records[i].Key, err)
		}
		if !strings.HasPrefix(evidence.ID, legacyEvidencePrefix) || evidence.Reference == "" {
			continue
		}
		if evidence.OccurredAt.IsZero() {
			continue
		}
		if current, ok := times[evidence.Reference]; !ok || evidence.OccurredAt.After(current) {
			times[evidence.Reference] = evidence.OccurredAt
		}
	}
	return times, nil
}

func mapLegacyOKR(direction string, snapshot okrwire.CycleSnapshot, notes []progressNote, now time.Time) directionOKR {
	objective := strings.TrimSpace(snapshot.Cycle.Objective)
	if objective == "" {
		objective = strings.TrimSpace(snapshot.Cycle.Title)
	}
	krs := make([]keyResult, 0, len(snapshot.KeyResults))
	for i := range snapshot.KeyResults {
		legacy := snapshot.KeyResults[i]
		kr := keyResult{
			ID:            string(legacy.ID),
			Title:         legacy.Title,
			Criteria:      []string{},
			LinkedTaskIDs: []string{},
		}
		if validKRStatus(string(legacy.Status)) {
			kr.Status = string(legacy.Status)
		}
		if acceptance := strings.TrimSpace(legacy.Acceptance); acceptance != "" {
			kr.Criteria = []string{acceptance}
		}
		krs = append(krs, kr)
	}
	return directionOKR{
		DirectionID: direction,
		Revision:    1,
		Enabled:     true,
		Objective:   objective,
		Guardrails:  []string{},
		OutOfScope:  []string{},
		KeyResults:  krs,
		UpdatedAt:   now,
	}
}

// mapLegacyMetrics maps observations into independent metric definitions and points. The primary series keeps the
// metric id; every other series becomes a separate, recognizably titled metric rather than being merged across scopes.
func (s *okrStore) mapLegacyMetrics(ctx context.Context, direction string, winner legacyCandidate, snapshot okrwire.CycleSnapshot) (*directionMetrics, []metricPoint, error) {
	seriesByID := map[string]okrwire.MetricSeries{}
	for _, series := range snapshot.Series {
		seriesByID[string(series.ID)] = series
	}
	specByID := map[string]okrwire.MetricSpec{}
	for _, spec := range snapshot.Metrics {
		specByID[string(spec.ID)] = spec
	}
	primarySeries := map[string]string{}
	for _, series := range snapshot.Series {
		if series.Role == okrwire.SeriesPrimary {
			if _, exists := primarySeries[string(series.MetricID)]; !exists {
				primarySeries[string(series.MetricID)] = string(series.ID)
			}
		}
	}
	// Fall back to the first series per metric when no explicit primary exists.
	firstSeries := map[string]string{}
	for _, series := range snapshot.Series {
		if _, exists := firstSeries[string(series.MetricID)]; !exists {
			firstSeries[string(series.MetricID)] = string(series.ID)
		}
	}

	prefix := okrObservationPrefix(direction, winner.tenure, winner.cycleID)
	records, err := s.scanAll(ctx, okrObservationCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		return nil, nil, err
	}

	type group struct {
		metricID     string
		spec         okrwire.MetricSpec
		title        string
		series       okrwire.MetricSeries
		observations []okrwire.Observation
	}
	groups := map[string]*group{}
	groupOrder := []string{}
	usedMetricIDs := map[string]struct{}{}
	for _, spec := range snapshot.Metrics {
		usedMetricIDs[string(spec.ID)] = struct{}{}
	}

	for i := range records {
		var observation okrwire.Observation
		if err := json.Unmarshal(records[i].Data, &observation); err != nil {
			return nil, nil, okrCorruptf("observation %q: %v", records[i].Key, err)
		}
		if observation.Quality == okrwire.QualityInvalid {
			continue
		}
		seriesID := string(observation.SeriesID)
		series, ok := seriesByID[seriesID]
		if !ok || seriesID == "" {
			return nil, nil, okrCorruptf("observation %q references unknown series %q", records[i].Key, seriesID)
		}
		spec, ok := specByID[string(series.MetricID)]
		if !ok {
			return nil, nil, okrCorruptf("series %q references unknown metric %q", seriesID, series.MetricID)
		}
		if observation.MeasuredAt.IsZero() && observation.MainlineOrder == nil {
			return nil, nil, okrCorruptf("observation %q has neither measured_at nor mainline_order", records[i].Key)
		}
		if math.IsNaN(observation.Value) || math.IsInf(observation.Value, 0) {
			return nil, nil, okrCorruptf("observation %q has a non-finite value", records[i].Key)
		}
		key := seriesID
		g, exists := groups[key]
		if !exists {
			metricID, err := legacyMetricID(string(series.MetricID), seriesID, series, spec, primarySeries, firstSeries, usedMetricIDs)
			if err != nil {
				return nil, nil, err
			}
			title := spec.Title
			if metricID != string(spec.ID) {
				label := series.EnvFingerprint
				if label == "" {
					label = string(series.Role)
				}
				title = fmt.Sprintf("%s · %s", spec.Title, label)
				if len(title) > metricTitleMaxBytes {
					title = spec.Title
				}
			}
			g = &group{metricID: metricID, spec: spec, title: title, series: series}
			groups[key] = g
			groupOrder = append(groupOrder, key)
		}
		g.observations = append(g.observations, observation)
	}

	if len(groups) == 0 {
		return nil, nil, nil
	}

	metrics := make([]metric, 0, len(groupOrder))
	points := make([]metricPoint, 0, len(records))
	usedPointIDs := map[string]struct{}{}
	for _, key := range groupOrder {
		g := groups[key]
		metrics = append(metrics, metric{
			ID: g.metricID, Title: g.title, Unit: g.spec.Unit,
			Baseline: g.spec.Baseline, Target: g.spec.Target,
		})
		for _, observation := range g.observations {
			pointID := fitLegacyID(string(observation.ID))
			if _, exists := usedPointIDs[g.metricID+"/"+pointID]; exists {
				pointID = "p-" + okrIDHash(string(observation.SeriesID)+"\x00"+string(observation.ID))
			}
			usedPointIDs[g.metricID+"/"+pointID] = struct{}{}
			point := metricPoint{
				ID: pointID, DirectionID: direction, MetricID: g.metricID, Value: observation.Value,
			}
			if !observation.MeasuredAt.IsZero() {
				at := observation.MeasuredAt.UTC()
				point.At = &at
			} else if observation.MainlineOrder != nil {
				order := *observation.MainlineOrder
				point.Order = &order
			}
			if observation.Quality == okrwire.QualitySuspect || observation.Quality == okrwire.QualityProvisional {
				point.Note = "legacy quality: " + string(observation.Quality)
			}
			points = append(points, point)
		}
	}
	sort.SliceStable(points, func(i, j int) bool { return points[i].MetricID < points[j].MetricID })
	return &directionMetrics{
		DirectionID: direction,
		Revision:    1,
		Enabled:     true,
		Metrics:     metrics,
		UpdatedAt:   s.now().UTC(),
	}, points, nil
}

func legacyMetricID(metricID, seriesID string, series okrwire.MetricSeries, spec okrwire.MetricSpec,
	primary, first map[string]string, used map[string]struct{}) (string, error) {
	isPrimary := primary[metricID] == seriesID ||
		(primary[metricID] == "" && first[metricID] == seriesID)
	if isPrimary {
		if err := validateID("metric id", metricID); err != nil {
			return "", okrCorruptf("metric id %q is invalid: %v", metricID, err)
		}
		return metricID, nil
	}
	id := "legacy-" + okrIDHash(seriesID)
	if _, clash := used[id]; clash {
		id = "legacy-" + okrIDHash(seriesID+"-"+series.EnvFingerprint)
	}
	used[id] = struct{}{}
	if err := validateID("metric id", id); err != nil {
		return "", okrCorruptf("derived metric id %q is invalid: %v", id, err)
	}
	return id, nil
}

func fitLegacyID(id string) string {
	if id != "" && len(id) <= okrIDMaxBytes && utf8ValidNoNUL(id) {
		return id
	}
	return okrIDHash(id)
}

func utf8ValidNoNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return false
		}
	}
	return true
}

// ---- capacity and batch validation ----

func validateImportCapacity(okrRecord directionOKR, notes []progressNote, metrics *directionMetrics, points []metricPoint) error {
	if len(okrRecord.KeyResults) > okrKeyResultMaxCount {
		return okrTooLargef("imported direction has more than %d key results", okrKeyResultMaxCount)
	}
	if data, err := json.Marshal(okrRecord); err != nil {
		return okrCorruptf("encode imported OKR: %v", err)
	} else if len(data) > okrMainRecordMaxBytes {
		return okrTooLargef("imported OKR main record exceeds %d bytes", okrMainRecordMaxBytes)
	}
	for i := range notes {
		if data, err := json.Marshal(notes[i]); err != nil {
			return okrCorruptf("encode imported note: %v", err)
		} else if len(data) > okrNoteMaxBytes {
			return okrTooLargef("imported progress note exceeds %d bytes", okrNoteMaxBytes)
		}
	}
	if metrics != nil {
		if len(metrics.Metrics) > metricsMaxCount {
			return okrTooLargef("imported direction has more than %d metrics", metricsMaxCount)
		}
		if data, err := json.Marshal(*metrics); err != nil {
			return okrCorruptf("encode imported metrics: %v", err)
		} else if len(data) > okrMainRecordMaxBytes {
			return okrTooLargef("imported metrics main record exceeds %d bytes", okrMainRecordMaxBytes)
		}
	}
	for i := range points {
		if data, err := json.Marshal(points[i]); err != nil {
			return okrCorruptf("encode imported point: %v", err)
		} else if len(data) > okrNoteMaxBytes {
			return okrTooLargef("imported metric point exceeds %d bytes", okrNoteMaxBytes)
		}
	}
	return nil
}

// validateImportBatch enforces the record engine's batch op and byte ceilings before attempting the commit.
func validateImportBatch(ops []modapi.RecordOperation) error {
	const maxOps = 32768
	const maxBytes = 64 * 1024 * 1024
	if len(ops) > maxOps {
		return okrTooLargef("legacy import batch has %d operations (limit %d)", len(ops), maxOps)
	}
	total := 0
	for i := range ops {
		total += len(ops[i].Data) + len(ops[i].Key) + len(ops[i].SortKey)
	}
	if total > maxBytes {
		return okrTooLargef("legacy import batch is %d bytes (limit %d)", total, maxBytes)
	}
	return nil
}

func mustPut(collection, key string, sortKey []byte, value any) modapi.RecordOperation {
	op, err := okrPut(collection, key, 0, sortKey, value)
	if err != nil {
		// All import values are encoded from validated structs; a failure here is an implementation defect.
		panic(err)
	}
	return op
}

// ---- change detection ----

func (s *okrStore) legacyHeads(ctx context.Context) (map[string]uint64, error) {
	heads := map[string]uint64{}
	for _, collection := range []string{okrStateCollection, okrObservationCollection, okrEvidenceCollection, okrRollupCollection} {
		seq, err := s.collectionHighSeq(ctx, collection)
		if err != nil {
			return nil, err
		}
		heads[collection] = seq
	}
	return heads, nil
}

// legacyChanged performs the cheap collection-high-water check first and only recomputes the direction digest when
// an old collection actually advanced. It never mutates the new records.
func (s *okrStore) legacyChanged(ctx context.Context, direction string) (bool, error) {
	record, err := s.get(ctx, directionOKRCollection, okrImportKey(direction))
	if err != nil {
		return false, err
	}
	if record == nil {
		return false, nil
	}
	var receipt legacyImport
	if err := json.Unmarshal(record.Data, &receipt); err != nil {
		return false, okrCorruptf("import receipt %q: %v", record.Key, err)
	}
	for _, collection := range []string{okrStateCollection, okrObservationCollection, okrEvidenceCollection, okrRollupCollection} {
		seq, err := s.collectionHighSeq(ctx, collection)
		if err != nil {
			return false, err
		}
		if seq != receipt.SourceHeads[collection] {
			digest, err := s.computeLegacyDigest(ctx, direction, receipt.SourceTenureID, receipt.SourceCycleID)
			if err != nil {
				return false, err
			}
			return digest != receipt.SourceDigest, nil
		}
	}
	return false, nil
}

// computeLegacyDigest hashes the selection-related legacy records for one direction: all a/ pointers, the winning
// snapshot and controls, its observations and importable kr-status evidence. Receipts, rollups and fact blobs are
// excluded. Records are sorted by (collection, key) and every field is length-prefixed.
func (s *okrStore) computeLegacyDigest(ctx context.Context, direction, tenure, cycle string) (string, error) {
	type digestRecord struct {
		collection string
		key        string
		data       []byte
	}
	var records []digestRecord
	collect := func(collection, prefix string) error {
		items, err := s.scanAll(ctx, collection, modapi.RecordScanSortAsc,
			[]byte(prefix), okrPrefixEnd([]byte(prefix)))
		if err != nil {
			return err
		}
		for i := range items {
			records = append(records, digestRecord{collection: collection, key: string(items[i].Key), data: items[i].Data})
		}
		return nil
	}

	if err := collect(okrStateCollection, string(okrActivePrefix(direction))); err != nil {
		return "", err
	}
	if tenure != "" {
		// Point reads cover the selected snapshot and controls even when their sort keys differ from the prefix.
		_, cycleRecord, err := s.cycleSnapshot(ctx, direction, tenure, cycle)
		if err != nil {
			return "", err
		}
		if cycleRecord != nil {
			records = append(records, digestRecord{okrStateCollection, string(cycleRecord.Key), cycleRecord.Data})
		}
		_, controlRecord, err := s.legacyControls(ctx, direction, tenure)
		if err != nil {
			return "", err
		}
		if controlRecord != nil {
			records = append(records, digestRecord{okrStateCollection, string(controlRecord.Key), controlRecord.Data})
		}
		if cycle != "" {
			if err := collect(okrObservationCollection, string(okrObservationPrefix(direction, tenure, cycle))); err != nil {
				return "", err
			}
			evidencePrefix := okrEvidencePrefix(direction, tenure, cycle)
			evidence, err := s.scanAll(ctx, okrEvidenceCollection, modapi.RecordScanSortAsc,
				evidencePrefix, okrPrefixEnd(evidencePrefix))
			if err != nil {
				return "", err
			}
			for i := range evidence {
				var item legacyEvidence
				if json.Unmarshal(evidence[i].Data, &item) != nil {
					continue
				}
				if strings.HasPrefix(item.ID, legacyEvidencePrefix) {
					records = append(records, digestRecord{
						okrEvidenceCollection, string(evidence[i].Key), evidence[i].Data,
					})
				}
			}
		}
	}

	sort.Slice(records, func(i, j int) bool {
		if records[i].collection != records[j].collection {
			return records[i].collection < records[j].collection
		}
		return records[i].key < records[j].key
	})
	h := sha256.New()
	var length [8]byte
	writeField := func(value []byte) {
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		h.Write(length[:])
		h.Write(value)
	}
	for _, record := range records {
		writeField([]byte(record.collection))
		writeField([]byte(record.key))
		writeField(record.data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
