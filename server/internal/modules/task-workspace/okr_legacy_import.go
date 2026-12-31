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
	"unicode/utf8"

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

// importBatchLimits mirror the record engine's hard batch ceilings.
const (
	importMaxOps   = 32768
	importMaxBytes = 64 * 1024 * 1024
)

type importBudget struct {
	ops   int
	bytes int
}

func (b *importBudget) charge(opCount, dataBytes int) error {
	b.ops += opCount
	b.bytes += dataBytes
	if b.ops > importMaxOps || b.bytes > importMaxBytes {
		return okrTooLargef("legacy import exceeds the atomic batch limit (%d ops / %d bytes)", importMaxOps, importMaxBytes)
	}
	return nil
}

// forEachRecord pages a prefix scan without loading the whole direction into memory.
func (s *okrStore) forEachRecord(ctx context.Context, collection string, prefix []byte, fn func(modapi.StorageRecord) error) error {
	cursor := ""
	for {
		page, err := s.scanPage(ctx, modapi.RecordScanQuery{
			Collection: modapi.RecordCollection(collection),
			Order:      modapi.RecordScanSortAsc,
			Lower:      prefix,
			Upper:      okrPrefixEnd(prefix),
			Cursor:     cursor,
			Limit:      modapi.RecordScanLimit,
		})
		if err != nil {
			return err
		}
		for i := range page.Records {
			if err := fn(page.Records[i]); err != nil {
				return err
			}
		}
		if !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			return nil
		}
		cursor = page.NextCursor
	}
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
		// Selection follows the legacy scope rule exactly: the pointer's own UpdatedAt is the
		// ordering timestamp; the referenced snapshot only decides whether the pointer is active.
		// Snapshot revision and snapshot UpdatedAt never override the pointer time.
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
			if record != nil && snapshot.Cycle.Status == okrwire.CycleStatusActive {
				candidate.tier = okrScopeActiveCycle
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

	// Slow path: coalesce concurrent first imports for the same direction in this process.
	s.importMu.Lock()
	if s.importFlights == nil {
		s.importFlights = map[string]*importFlight{}
	}
	if flight, ok := s.importFlights[direction]; ok {
		s.importMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-flight.done:
			return flight.receipt, flight.err
		}
	}
	flight := &importFlight{done: make(chan struct{})}
	s.importFlights[direction] = flight
	s.importMu.Unlock()

	receipt, ops, buildErr := s.buildLegacyImport(ctx, direction)
	if buildErr == nil {
		buildErr = s.commitImport(ctx, ops)
	}
	if buildErr != nil {
		// Another process (or a previous attempt) won the Expected:0 receipt race; reuse its result.
		if errors.Is(buildErr, errOKRConflict) {
			if winner, getErr := s.readReceipt(ctx, direction); getErr == nil && winner != nil {
				receipt = winner
				buildErr = nil
			}
		}
	}
	flight.receipt = receipt
	flight.err = buildErr
	s.importMu.Lock()
	delete(s.importFlights, direction)
	close(flight.done)
	s.importMu.Unlock()
	return receipt, buildErr
}

func (s *okrStore) readReceipt(ctx context.Context, direction string) (*legacyImport, error) {
	record, err := s.get(ctx, directionOKRCollection, okrImportKey(direction))
	if err != nil || record == nil {
		return nil, err
	}
	var receipt legacyImport
	if err := json.Unmarshal(record.Data, &receipt); err != nil {
		return nil, okrCorruptf("import receipt %q: %v", record.Key, err)
	}
	return &receipt, nil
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
			ID: noteID, DirectionID: direction, KRID: boundLegacyID(string(kr.ID)), Text: noteText, At: at.UTC(),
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
	times := map[string]time.Time{}
	err := s.forEachRecord(ctx, okrEvidenceCollection, prefix, func(record modapi.StorageRecord) error {
		var evidence legacyEvidence
		if err := json.Unmarshal(record.Data, &evidence); err != nil {
			return okrCorruptf("evidence %q: %v", record.Key, err)
		}
		if !strings.HasPrefix(evidence.ID, legacyEvidencePrefix) || evidence.Reference == "" {
			return nil
		}
		if evidence.OccurredAt.IsZero() {
			return nil
		}
		if current, ok := times[evidence.Reference]; !ok || evidence.OccurredAt.After(current) {
			times[evidence.Reference] = evidence.OccurredAt
		}
		return nil
	})
	if err != nil {
		return nil, err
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
			ID:            boundLegacyID(string(legacy.ID)),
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

// legacyObservation decodes value as a pointer: a missing/null value is corruption, while a
// present zero is a valid reading.
type legacyObservation struct {
	okrwire.Observation
	Value *float64 `json:"value"`
}

type legacySeriesGroup struct {
	metricID     string
	title        string
	unit         string
	baseline     *float64
	target       *float64
	observations []legacyObservation
}

// mapLegacyMetrics maps observations into independent metric definitions and points. Readings are
// grouped by (series id, environment fingerprint): the primary environment keeps the metric id,
// while another environment or a retired/replaced series becomes its own recognizably titled metric.
// Missing series definitions no longer block the direction; a missing observation value does.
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
	firstSeries := map[string]string{}
	for _, series := range snapshot.Series {
		if _, exists := firstSeries[string(series.MetricID)]; !exists {
			firstSeries[string(series.MetricID)] = string(series.ID)
		}
	}

	groups := map[string]*legacySeriesGroup{}
	groupOrder := []string{}
	usedMetricIDs := map[string]struct{}{}
	budget := &importBudget{}
	prefix := okrObservationPrefix(direction, winner.tenure, winner.cycleID)

	err := s.forEachRecord(ctx, okrObservationCollection, prefix, func(record modapi.StorageRecord) error {
		var observation legacyObservation
		if err := json.Unmarshal(record.Data, &observation); err != nil {
			return okrCorruptf("observation %q: %v", record.Key, err)
		}
		if observation.Quality == okrwire.QualityInvalid {
			return nil
		}
		if observation.Value == nil {
			return okrCorruptf("observation %q is missing its value", record.Key)
		}
		value := *observation.Value
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return okrCorruptf("observation %q has a non-finite value", record.Key)
		}
		seriesID := string(observation.SeriesID)
		if seriesID == "" {
			return okrCorruptf("observation %q references an empty series", record.Key)
		}
		series, hasSeries := seriesByID[seriesID]
		env := observation.EnvFingerprint
		if env == "" && hasSeries {
			env = series.EnvFingerprint
		}
		groupKey := seriesID + "\x00" + env

		group, exists := groups[groupKey]
		if !exists {
			var spec okrwire.MetricSpec
			hasSpec := false
			metricRawID := ""
			if hasSeries {
				metricRawID = string(series.MetricID)
				spec, hasSpec = specByID[metricRawID]
			}
			isPrimary := hasSpec &&
				(primarySeries[metricRawID] == seriesID ||
					(primarySeries[metricRawID] == "" && firstSeries[metricRawID] == seriesID)) &&
				(series.EnvFingerprint == "" || env == series.EnvFingerprint)

			metricID, title, unit := "", "", ""
			var baseline, target *float64
			if isPrimary {
				metricID = boundLegacyID(metricRawID)
				title = truncateUTF8Bytes(spec.Title, metricTitleMaxBytes)
				unit = spec.Unit
				baseline, target = spec.Baseline, spec.Target
			} else {
				label := env
				if label == "" {
					if hasSeries && series.Role != "" {
						label = string(series.Role)
					} else {
						label = truncateUTF8Bytes(seriesID, 12)
					}
				}
				if hasSpec {
					title = truncateUTF8Bytes(spec.Title+" · "+label, metricTitleMaxBytes)
				} else {
					title = truncateUTF8Bytes("Legacy series "+truncateUTF8Bytes(seriesID, 12)+" · "+label, metricTitleMaxBytes)
				}
				metricID = "legacy-" + okrIDHash(groupKey)
				if _, clash := usedMetricIDs[metricID]; clash {
					metricID = "legacy-" + okrIDHash(groupKey+"-collision")
				}
			}
			if _, clash := usedMetricIDs[metricID]; clash {
				metricID = boundLegacyID(metricID + "-" + okrIDHash(groupKey)[:8])
			}
			usedMetricIDs[metricID] = struct{}{}
			group = &legacySeriesGroup{
				metricID: metricID, title: title, unit: unit,
				baseline: baseline, target: target,
			}
			groups[groupKey] = group
			groupOrder = append(groupOrder, groupKey)
		}
		group.observations = append(group.observations, observation)
		return budget.charge(1, len(record.Data))
	})
	if err != nil {
		return nil, nil, err
	}
	if len(groups) == 0 {
		return nil, nil, nil
	}

	metrics := make([]metric, 0, len(groupOrder))
	points := make([]metricPoint, 0)
	usedPointIDs := map[string]struct{}{}
	for _, groupKey := range groupOrder {
		group := groups[groupKey]
		metrics = append(metrics, metric{
			ID: group.metricID, Title: group.title, Unit: group.unit,
			Baseline: group.baseline, Target: group.target,
		})
		for i := range group.observations {
			observation := group.observations[i]
			pointID := boundLegacyID(string(observation.ID))
			if _, exists := usedPointIDs[group.metricID+"/"+pointID]; exists {
				pointID = "p-" + okrIDHash(string(observation.SeriesID)+"\x00"+string(observation.ID))
			}
			usedPointIDs[group.metricID+"/"+pointID] = struct{}{}
			point := metricPoint{
				ID: pointID, DirectionID: direction, MetricID: group.metricID, Value: *observation.Value,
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
	return &directionMetrics{
		DirectionID: direction,
		Revision:    1,
		Enabled:     true,
		Metrics:     metrics,
		UpdatedAt:   s.now().UTC(),
	}, points, nil
}

// boundLegacyID maps a legacy identifier (whose limit was measured in runes) into the new 128-byte
// bound while staying stable for every record that references it. Overlong valid UTF-8 ids keep a
// rune-safe prefix plus a short hash; invalid ids collapse to a fixed-length hash id.
func boundLegacyID(id string) string {
	if id == "" {
		return ""
	}
	if len(id) <= okrIDMaxBytes && utf8ValidNoNUL(id) {
		return id
	}
	if !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		return "legacy-" + okrIDHash(id)
	}
	return truncateUTF8Bytes(id, 110) + "-" + okrIDHash(id)[:16]
}

func truncateUTF8Bytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	b := []byte(s[:max])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

func fitLegacyID(id string) string {
	return boundLegacyID(id)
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
	budget := &importBudget{}
	collect := func(collection, prefix string) error {
		return s.forEachRecord(ctx, collection, []byte(prefix), func(item modapi.StorageRecord) error {
			records = append(records, digestRecord{
				collection: collection, key: string(item.Key), data: item.Data,
			})
			return budget.charge(0, len(item.Data))
		})
	}

	if err := collect(okrStateCollection, string(okrActivePrefix(direction))); err != nil {
		return "", err
	}
	if tenure != "" {
		// Hash the selected snapshot and controls as raw bytes: corrupted legacy JSON must not
		// break change detection for the new collections.
		for _, key := range []string{
			okrCycleKey(direction, tenure, cycle),
			okrControlsKey(direction, tenure),
		} {
			record, err := s.get(ctx, okrStateCollection, key)
			if err != nil {
				return "", err
			}
			if record != nil {
				records = append(records, digestRecord{
					okrStateCollection, string(record.Key), record.Data,
				})
				if err := budget.charge(0, len(record.Data)); err != nil {
					return "", err
				}
			}
		}
		if cycle != "" {
			if err := collect(okrObservationCollection, string(okrObservationPrefix(direction, tenure, cycle))); err != nil {
				return "", err
			}
			// Hash every evidence record under the cycle prefix without decoding; a corrupt
			// milestone cannot block the new read path, and any evidence change is conservative.
			if err := collect(okrEvidenceCollection, string(okrEvidencePrefix(direction, tenure, cycle))); err != nil {
				return "", err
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
