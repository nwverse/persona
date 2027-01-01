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

func okrEvidencePrefix(direction modapi.WorkspaceDirectionKey, tenure, cycle string) []byte {
	return []byte("e/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

// importBatchLimits mirror the record engine's hard batch ceilings.
const (
	importMaxOps   = 32768
	importMaxBytes = 64 * 1024 * 1024
)

// importBudget stops a scan as soon as the atomic batch ceiling is crossed.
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

// importBatch collects the operations of one direction import and charges every one of them, with its real encoded
// size, when it is added. A direction that cannot fit one atomic commit is therefore rejected during the scan.
type importBatch struct {
	ops    []modapi.RecordOperation
	budget importBudget
}

// add encodes value once, checks its record bound and appends the operation.
func (b *importBatch) add(collection, key string, sortKey []byte, value any, maxValueBytes int) error {
	op, err := okrPut(collection, key, 0, sortKey, value)
	if err != nil {
		return okrCorruptf("encode imported record: %v", err)
	}
	if len(op.Data) > maxValueBytes {
		return okrTooLargef("imported record %q exceeds %d bytes", key, maxValueBytes)
	}
	if err := b.budget.charge(1, len(op.Data)+len(op.Key)+len(op.SortKey)); err != nil {
		return err
	}
	b.ops = append(b.ops, op)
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
func (s *okrStore) selectLegacySource(ctx context.Context, dir okrDirection) (legacyCandidate, []legacyCandidate, error) {
	direction := dir.key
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
	best := candidates[0]
	for i := 1; i < len(candidates); i++ {
		if scopeCandidateBeats(candidates[i].asScope(), best.asScope(), dir.tenure) {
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

func (s *okrStore) cycleSnapshot(ctx context.Context, direction modapi.WorkspaceDirectionKey, tenure, cycleID string) (okrwire.CycleSnapshot, *modapi.StorageRecord, error) {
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

func (s *okrStore) legacyControls(ctx context.Context, direction modapi.WorkspaceDirectionKey, tenure string) (okrwire.ControlsState, *modapi.StorageRecord, error) {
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
func (s *okrStore) ensureLegacyImport(ctx context.Context, dir okrDirection) (*legacyImport, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	direction := dir.key
	receipt, err := s.readReceipt(ctx, direction)
	if err != nil || receipt != nil {
		return receipt, err
	}

	// Slow path: coalesce concurrent first imports for the same direction in this process.
	s.importMu.Lock()
	if s.importFlights == nil {
		s.importFlights = map[modapi.WorkspaceDirectionKey]*importFlight{}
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

	flight.receipt, flight.err = s.importOnce(ctx, dir)
	s.importMu.Lock()
	delete(s.importFlights, direction)
	close(flight.done)
	s.importMu.Unlock()
	return flight.receipt, flight.err
}

// importOnce runs the slow path for the caller that owns the direction's flight. A previous flight may have finished
// between the caller's receipt read and its own flight, so the receipt is read again before anything is built.
func (s *okrStore) importOnce(ctx context.Context, dir okrDirection) (*legacyImport, error) {
	direction := dir.key
	if receipt, err := s.readReceipt(ctx, direction); err != nil || receipt != nil {
		return receipt, err
	}
	receipt, ops, err := s.buildLegacyImport(ctx, dir)
	if err == nil {
		err = s.commitImport(ctx, ops)
	}
	if errors.Is(err, errOKRConflict) {
		// Another process won the Expected:0 receipt race; reuse its result.
		if winner, getErr := s.readReceipt(ctx, direction); getErr == nil && winner != nil {
			return winner, nil
		}
	}
	return receipt, err
}

func (s *okrStore) readReceipt(ctx context.Context, direction modapi.WorkspaceDirectionKey) (*legacyImport, error) {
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
func (s *okrStore) buildLegacyImport(ctx context.Context, dir okrDirection) (*legacyImport, []modapi.RecordOperation, error) {
	direction, now := dir.key, s.now().UTC()
	heads, err := s.legacyHeads(ctx)
	if err != nil {
		return nil, nil, err
	}

	winner, _, err := s.selectLegacySource(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	receipt := &legacyImport{
		DirectionID: string(direction),
		SourceHeads: heads,
		ImportedAt:  now,
	}

	batch := &importBatch{}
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
			if len(okrRecord.KeyResults) > okrKeyResultMaxCount {
				return nil, nil, okrTooLargef("imported direction has more than %d key results", okrKeyResultMaxCount)
			}
			receipt.ImportedOKR = true
			if err := batch.add(directionOKRCollection, okrMainKey(direction),
				[]byte(okrMainKey(direction)), okrRecord, okrMainRecordMaxBytes); err != nil {
				return nil, nil, err
			}
			for _, note := range krNotes {
				if err := batch.add(directionOKRCollection, okrNoteKey(direction, note.KRID, note.ID),
					okrNoteSortKey(direction, note.KRID, note.At, note.ID), note, okrNoteMaxBytes); err != nil {
					return nil, nil, err
				}
			}
			metricsRecord, err := s.mapLegacyMetrics(ctx, direction, winner, snapshot, batch)
			if err != nil {
				return nil, nil, err
			}
			if metricsRecord != nil {
				receipt.ImportedMetrics = true
				if err := batch.add(directionMetricsCollection, metricsMainKey(direction),
					[]byte(metricsMainKey(direction)), metricsRecord, okrMainRecordMaxBytes); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	if err := batch.add(directionOKRCollection, okrImportKey(direction),
		[]byte(okrImportKey(direction)), receipt, okrMainRecordMaxBytes); err != nil {
		return nil, nil, err
	}
	return receipt, batch.ops, nil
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

// mapLegacyKRNotes builds one merged progress note per key result that has any history content. A merged text that
// would encode past okrNoteMaxBytes is split into ordered shards; the first shard keeps the original legacy id so the
// existing identity stays stable, and later shards use deterministic -pN suffixes.
func (s *okrStore) mapLegacyKRNotes(ctx context.Context, direction modapi.WorkspaceDirectionKey, winner legacyCandidate, snapshot okrwire.CycleSnapshot) ([]progressNote, error) {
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
		noteID := "legacy-" + okrIDHash(string(direction)+"\x00"+winner.tenure+"\x00"+winner.cycleID+"\x00"+string(kr.ID))
		base := progressNote{
			ID: noteID, DirectionID: string(direction), KRID: boundLegacyID(string(kr.ID)), Text: noteText, At: at.UTC(),
		}
		notes = append(notes, splitLegacyKRNote(base)...)
	}
	return notes, nil
}

// splitLegacyKRNote divides an overlong merged KR text into records whose JSON encoding fits okrNoteMaxBytes.
// Shards are cut at line boundaries when possible and otherwise at UTF-8 rune boundaries, and the concatenation of
// the shard texts equals the original text byte for byte. The first shard keeps the base id; later shards append
// "-p2", "-p3", ... (well below the 128-byte id bound). Each later shard is one nanosecond earlier than the previous
// one so the descending time sort returns the shards in reading order.
func splitLegacyKRNote(base progressNote) []progressNote {
	text := base.Text
	if text == "" {
		return nil
	}
	shards := make([]progressNote, 0, 2)
	remaining := text
	index := 1
	for remaining != "" {
		id := base.ID
		if index > 1 {
			id = fmt.Sprintf("%s-p%d", base.ID, index)
		}
		at := base.At.Add(-time.Duration(index-1) * time.Nanosecond)
		chunk := legacyNoteChunk(id, base.DirectionID, base.KRID, at, remaining)
		shards = append(shards, progressNote{
			ID: id, DirectionID: base.DirectionID, KRID: base.KRID, Text: chunk, At: at,
		})
		remaining = remaining[len(chunk):]
		index++
	}
	return shards
}

// legacyNoteChunk returns the longest prefix of text whose encoded note record fits okrNoteMaxBytes. Newline
// boundaries are preferred so shards end on complete lines; a single overlong line is hard-wrapped at a rune boundary.
func legacyNoteChunk(id, direction, krID string, at time.Time, text string) string {
	if legacyNoteFits(id, direction, krID, at, text) {
		return text
	}
	runes := []rune(text)
	low, high := 0, len(runes)
	for low < high {
		mid := (low + high + 1) / 2
		prefix := string(runes[:mid])
		if legacyNoteFits(id, direction, krID, at, prefix) {
			low = mid
		} else {
			high = mid - 1
		}
	}
	cut := len(string(runes[:low]))
	if cut == 0 {
		// The envelope is far below okrNoteMaxBytes for any bounded id; this only guards a malformed oversized
		// identity so the scan cannot make zero progress.
		cut = len(string(runes[:1]))
	}
	if lineEnd := strings.LastIndexByte(text[:cut], '\n'); lineEnd >= 0 {
		return text[:lineEnd+1]
	}
	return text[:cut]
}

func legacyNoteFits(id, direction, krID string, at time.Time, text string) bool {
	note := progressNote{ID: id, DirectionID: string(direction), KRID: krID, Text: text, At: at}
	data, err := json.Marshal(note)
	if err != nil {
		return false
	}
	return len(data) <= okrNoteMaxBytes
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
func (s *okrStore) loadLegacyEvidenceTimes(ctx context.Context, direction modapi.WorkspaceDirectionKey, tenure, cycle string) (map[string]time.Time, error) {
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

func mapLegacyOKR(direction modapi.WorkspaceDirectionKey, snapshot okrwire.CycleSnapshot, notes []progressNote, now time.Time) directionOKR {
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
		DirectionID: string(direction),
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
	metric       metric
	usedPointIDs map[string]struct{}
}

// mapLegacyMetrics maps observations into independent metric definitions and points. Readings are
// grouped by (series id, environment fingerprint): the primary environment keeps the metric id,
// while another environment or a retired/replaced series becomes its own recognizably titled metric.
// Missing series definitions no longer block the direction; a missing observation value or an
// observation with neither a time nor a mainline order does. Every point goes into batch as it is
// scanned, so the scan stops at the page that crosses the batch ceiling.
func (s *okrStore) mapLegacyMetrics(ctx context.Context, direction modapi.WorkspaceDirectionKey, winner legacyCandidate, snapshot okrwire.CycleSnapshot, batch *importBatch) (*directionMetrics, error) {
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
	primaryCovered := map[string]struct{}{}
	prefix := okrObservationPrefix(direction, winner.tenure, winner.cycleID)

	err := s.forEachRecord(ctx, okrObservationCollection, prefix, func(record modapi.StorageRecord) error {
		var observation legacyObservation
		if err := json.Unmarshal(record.Data, &observation); err != nil {
			return okrCorruptf("observation %q: %v", record.Key, err)
		}
		// A missing or non-finite value is corruption whatever the quality says, so it is checked before
		// invalid readings are left out.
		if observation.Value == nil {
			return okrCorruptf("observation %q is missing its value", record.Key)
		}
		value := *observation.Value
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return okrCorruptf("observation %q has a non-finite value", record.Key)
		}
		if observation.Quality == okrwire.QualityInvalid {
			return nil
		}
		if observation.MeasuredAt.IsZero() && observation.MainlineOrder == nil {
			return okrCorruptf("observation %q has neither measured_at nor mainline_order", record.Key)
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
			// Every group known to a spec inherits its definition metadata, including control series and
			// environment-replaced groups; only the title and id distinguish those extra groups.
			if hasSpec {
				unit = spec.Unit
				baseline = cloneLegacyMetricFloat(spec.Baseline)
				target = cloneLegacyMetricFloat(spec.Target)
			}
			if isPrimary {
				metricID = boundLegacyID(metricRawID)
				title = truncateUTF8Bytes(spec.Title, metricTitleMaxBytes)
				primaryCovered[metricRawID] = struct{}{}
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
				metric:       metric{ID: metricID, Title: title, Unit: unit, Baseline: baseline, Target: target},
				usedPointIDs: map[string]struct{}{},
			}
			groups[groupKey] = group
			groupOrder = append(groupOrder, groupKey)
		}
		pointID := boundLegacyID(string(observation.ID))
		if _, exists := group.usedPointIDs[pointID]; exists {
			pointID = "p-" + okrIDHash(seriesID+"\x00"+string(observation.ID))
		}
		group.usedPointIDs[pointID] = struct{}{}
		point := metricPoint{
			ID: pointID, DirectionID: string(direction), MetricID: group.metric.ID, Value: value,
		}
		if !observation.MeasuredAt.IsZero() {
			at := observation.MeasuredAt.UTC()
			point.At = &at
		} else {
			point.Order = observation.MainlineOrder
		}
		if observation.Quality == okrwire.QualitySuspect || observation.Quality == okrwire.QualityProvisional {
			point.Note = "legacy quality: " + string(observation.Quality)
		}
		return batch.add(directionMetricsCollection, metricPointKey(direction, point.MetricID, point.ID),
			metricPointSortKey(direction, point.MetricID, point.At, point.Order, point.ID), point, okrNoteMaxBytes)
	})
	if err != nil {
		return nil, err
	}

	metrics := make([]metric, 0, len(groupOrder)+len(snapshot.Metrics))
	for _, groupKey := range groupOrder {
		metrics = append(metrics, groups[groupKey].metric)
	}

	// Preserve every defined metric whose primary group never received a valid reading. Such a definition is
	// imported with zero points; an environment/control group that did receive readings stays separate above.
	seenSpec := map[string]struct{}{}
	for _, spec := range snapshot.Metrics {
		rawID := string(spec.ID)
		if rawID == "" {
			continue
		}
		if _, duplicate := seenSpec[rawID]; duplicate {
			continue
		}
		seenSpec[rawID] = struct{}{}
		if _, covered := primaryCovered[rawID]; covered {
			continue
		}
		metricID := boundLegacyID(rawID)
		if _, clash := usedMetricIDs[metricID]; clash {
			metricID = boundLegacyID(metricID + "-" + okrIDHash(rawID)[:8])
		}
		if _, clash := usedMetricIDs[metricID]; clash {
			metricID = "legacy-" + okrIDHash("spec\x00"+rawID)
		}
		usedMetricIDs[metricID] = struct{}{}
		metrics = append(metrics, metric{
			ID:       metricID,
			Title:    truncateUTF8Bytes(spec.Title, metricTitleMaxBytes),
			Unit:     spec.Unit,
			Baseline: cloneLegacyMetricFloat(spec.Baseline),
			Target:   cloneLegacyMetricFloat(spec.Target),
		})
	}

	// No readings and no usable definition means there is nothing to create, preserving the original nil result.
	if len(metrics) == 0 {
		return nil, nil
	}
	if len(metrics) > metricsMaxCount {
		return nil, okrTooLargef("imported direction has more than %d metrics", metricsMaxCount)
	}

	return &directionMetrics{
		DirectionID: string(direction),
		Revision:    1,
		Enabled:     true,
		Metrics:     metrics,
		UpdatedAt:   s.now().UTC(),
	}, nil
}

// cloneLegacyMetricFloat copies an optional metric bound so imported records never alias the decoded snapshot.
func cloneLegacyMetricFloat(value *float64) *float64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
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

// ---- change detection ----

func (s *okrStore) legacyHeads(ctx context.Context) (map[string]uint64, error) {
	heads := map[string]uint64{}
	for _, collection := range legacyHeadCollections {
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
func (s *okrStore) legacyChanged(ctx context.Context, direction modapi.WorkspaceDirectionKey) (bool, error) {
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
	heads, err := s.legacyHeads(ctx)
	if err != nil {
		return false, err
	}
	return s.receiptLegacyChanged(ctx, direction, &receipt, heads)
}

// legacyHeadCollections are the frozen legacy collections whose high-water marks gate change detection.
var legacyHeadCollections = []string{
	okrStateCollection, okrObservationCollection, okrEvidenceCollection, okrRollupCollection,
}

// receiptLegacyChanged compares the supplied collection heads with the receipt and only digests the direction whose
// collection high-water moved. The overview supplies one shared heads snapshot for all directions.
func (s *okrStore) receiptLegacyChanged(ctx context.Context, direction modapi.WorkspaceDirectionKey, receipt *legacyImport, heads map[string]uint64) (bool, error) {
	for _, collection := range legacyHeadCollections {
		if heads[collection] != receipt.SourceHeads[collection] {
			digest, err := s.computeLegacyDigest(ctx, direction, receipt.SourceTenureID, receipt.SourceCycleID)
			var apiErr *okrAPIError
			if errors.As(err, &apiErr) && apiErr.code == okrCodeTooLarge {
				// The imported source fitted the scan budget, so exceeding it now proves the legacy side grew. The
				// new records do not depend on it and must stay readable.
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return digest != receipt.SourceDigest, nil
		}
	}
	return false, nil
}

// computeLegacyDigest hashes the selection-related legacy records for one direction: all a/ pointers, the winning
// snapshot and controls, its observations and its evidence. Receipts, rollups and fact blobs are excluded. Records are
// hashed page by page as the ordered scans return them, collection by collection, with every field length-prefixed;
// nothing is kept in memory beyond the current page. The import budget bounds the scan.
func (s *okrStore) computeLegacyDigest(ctx context.Context, direction modapi.WorkspaceDirectionKey, tenure, cycle string) (string, error) {
	h := sha256.New()
	var length [8]byte
	writeField := func(value []byte) {
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		h.Write(length[:])
		h.Write(value)
	}
	budget := &importBudget{}
	hashRecord := func(collection string, record *modapi.StorageRecord) error {
		if err := budget.charge(1, len(record.Data)); err != nil {
			return err
		}
		writeField([]byte(collection))
		writeField([]byte(record.Key))
		writeField(record.Data)
		return nil
	}
	hashPrefix := func(collection string, prefix []byte) error {
		return s.forEachRecord(ctx, collection, prefix, func(record modapi.StorageRecord) error {
			return hashRecord(collection, &record)
		})
	}

	// Every record is hashed as raw bytes: corrupted legacy JSON must not break change detection for the new
	// collections, and any evidence change counts.
	if tenure != "" && cycle != "" {
		if err := hashPrefix(okrEvidenceCollection, okrEvidencePrefix(direction, tenure, cycle)); err != nil {
			return "", err
		}
		if err := hashPrefix(okrObservationCollection, okrObservationPrefix(direction, tenure, cycle)); err != nil {
			return "", err
		}
	}
	if err := hashPrefix(okrStateCollection, okrActivePrefix(direction)); err != nil {
		return "", err
	}
	if tenure != "" {
		for _, key := range []string{
			okrCycleKey(direction, tenure, cycle),
			okrControlsKey(direction, tenure),
		} {
			record, err := s.get(ctx, okrStateCollection, key)
			if err != nil {
				return "", err
			}
			if record != nil {
				if err := hashRecord(okrStateCollection, record); err != nil {
					return "", err
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
