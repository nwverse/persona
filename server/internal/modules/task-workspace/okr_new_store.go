package taskworkspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// ---- request/response DTOs (strictly decoded by the MCP layer; JSON tags are the contract) ----

// optionalNullable distinguishes an omitted field (Present false), an explicit JSON null
// (Present true, Null true) and a concrete value. A custom UnmarshalJSON does not inherit the
// tool decoder's DisallowUnknownFields, so the nested value is decoded strictly here: a misspelled
// table field must fail instead of replacing the stored table with an empty one.
type optionalNullable[T any] struct {
	present bool
	null    bool
	value   T
}

func (o *optionalNullable[T]) UnmarshalJSON(data []byte) error {
	o.present = true
	if string(data) == "null" {
		o.null = true
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o.value); err != nil {
		return okrInvalid("%v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return okrInvalid("unexpected data after the JSON value")
	}
	return nil
}

func (o optionalNullable[T]) Present() bool { return o.present }
func (o optionalNullable[T]) IsNull() bool  { return o.null }
func (o optionalNullable[T]) Value() T      { return o.value }

type okrGetInput struct {
	DirectionID string `json:"direction_id"`
	Include     string `json:"include,omitempty"`
	KRID        string `json:"kr_id,omitempty"`
	MetricID    string `json:"metric_id,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

type okrPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type okrGetResponse struct {
	DirectionID   string                           `json:"direction_id"`
	OKR           *directionOKR                    `json:"okr"`
	Notes         map[string]okrPage[progressNote] `json:"notes"`
	Metrics       *directionMetrics                `json:"metrics"`
	Points        map[string]okrPage[metricPoint]  `json:"points"`
	LegacyChanged bool                             `json:"legacy_changed"`
}

type keyResultPatch struct {
	ID            string                   `json:"id"`
	Title         *string                  `json:"title"`
	Scale         optionalNullable[string] `json:"scale"`
	Status        optionalNullable[string] `json:"status"`
	Criteria      *[]string                `json:"criteria"`
	LinkedTaskIDs *[]string                `json:"linked_task_ids"`
}

type okrSaveInput struct {
	DirectionID string            `json:"direction_id"`
	Revision    *uint64           `json:"revision"`
	Enabled     *bool             `json:"enabled"`
	Objective   *string           `json:"objective"`
	Guardrails  *[]string         `json:"guardrails"`
	OutOfScope  *[]string         `json:"out_of_scope"`
	KeyResults  *[]keyResultPatch `json:"key_results"`
	RemoveKRIDs *[]string         `json:"remove_kr_ids"`
}

type okrNoteInput struct {
	DirectionID string     `json:"direction_id"`
	KRID        string     `json:"kr_id"`
	ID          string     `json:"id"`
	Text        string     `json:"text"`
	At          *time.Time `json:"at,omitempty"`
	Revision    *uint64    `json:"revision,omitempty"`
}

type metricPatch struct {
	ID       string                    `json:"id"`
	Title    *string                   `json:"title"`
	Unit     *string                   `json:"unit"`
	Baseline optionalNullable[float64] `json:"baseline"`
	Target   optionalNullable[float64] `json:"target"`
}

type metricsSaveInput struct {
	DirectionID     string                       `json:"direction_id"`
	Revision        *uint64                      `json:"revision"`
	Enabled         *bool                        `json:"enabled"`
	Metrics         *[]metricPatch               `json:"metrics"`
	RemoveMetricIDs *[]string                    `json:"remove_metric_ids"`
	Table           optionalNullable[plainTable] `json:"table"`
}

type metricRecordInput struct {
	DirectionID string     `json:"direction_id"`
	MetricID    string     `json:"metric_id"`
	ID          string     `json:"id"`
	Value       *float64   `json:"value"`
	At          *time.Time `json:"at,omitempty"`
	Note        *string    `json:"note,omitempty"`
	Revision    *uint64    `json:"revision,omitempty"`
}

type writeResult struct {
	DirectionID string    `json:"direction_id"`
	Revision    uint64    `json:"revision"`
	UpdatedAt   time.Time `json:"updated_at"`
	Replayed    bool      `json:"replayed"`
	ID          string    `json:"id,omitempty"`
}

// ---- reads ----

func (s *okrStore) loadOKR(ctx context.Context, direction string) (*directionOKR, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, directionOKRCollection, okrMainKey(direction))
	if err != nil {
		return nil, nil, err
	}
	if record == nil {
		return nil, nil, nil
	}
	value, err := decodeDirectionOKR(record)
	if err != nil {
		return nil, nil, err
	}
	return &value, record, nil
}

func (s *okrStore) loadMetrics(ctx context.Context, direction string) (*directionMetrics, *modapi.StorageRecord, error) {
	record, err := s.get(ctx, directionMetricsCollection, metricsMainKey(direction))
	if err != nil {
		return nil, nil, err
	}
	if record == nil {
		return nil, nil, nil
	}
	value, err := decodeDirectionMetrics(record)
	if err != nil {
		return nil, nil, err
	}
	return &value, record, nil
}

func (s *okrStore) scanNotesPage(ctx context.Context, direction, kr string, limit int, cursor string) ([]progressNote, string, bool, error) {
	prefix := okrNotePrefix(direction, kr)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(directionOKRCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Cursor:     cursor,
		Limit:      limit,
	})
	if err != nil {
		return nil, "", false, err
	}
	notes := make([]progressNote, 0, len(page.Records))
	for i := range page.Records {
		var note progressNote
		if err := json.Unmarshal(page.Records[i].Data, &note); err != nil {
			return nil, "", false, okrFail(okrCodeUnavailable, errOKRInvalid, "decode progress note: %v", err)
		}
		notes = append(notes, note)
	}
	return notes, page.NextCursor, page.HasMore, nil
}

func (s *okrStore) scanPointsPage(ctx context.Context, direction, metric string, limit int, cursor string) ([]metricPoint, string, bool, error) {
	prefix := metricPointPrefix(direction, metric)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(directionMetricsCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Cursor:     cursor,
		Limit:      limit,
	})
	if err != nil {
		return nil, "", false, err
	}
	points := make([]metricPoint, 0, len(page.Records))
	for i := range page.Records {
		var point metricPoint
		if err := json.Unmarshal(page.Records[i].Data, &point); err != nil {
			return nil, "", false, okrFail(okrCodeUnavailable, errOKRInvalid, "decode metric point: %v", err)
		}
		points = append(points, point)
	}
	return points, page.NextCursor, page.HasMore, nil
}

// latestNotes returns the newest notes for one KR, capped at the default embedded page size.
func (s *okrStore) latestNotes(ctx context.Context, direction, kr string, n int) ([]progressNote, error) {
	notes, _, _, err := s.scanNotesPage(ctx, direction, kr, n, "")
	if err != nil {
		return nil, err
	}
	return notes, nil
}

func (s *okrStore) latestPoints(ctx context.Context, direction, metric string, n int) ([]metricPoint, error) {
	points, _, _, err := s.scanPointsPage(ctx, direction, metric, n, "")
	if err != nil {
		return nil, err
	}
	return points, nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return okrDefaultLimit
	}
	if limit > okrMaxLimit {
		return okrMaxLimit
	}
	return limit
}

// getOKR is the shared read path for the MCP tool and the HTTP endpoint. Authorization and direction existence are
// enforced by the callers. The legacy import is idempotent and runs on every authorized first access.
func (s *okrStore) getOKR(ctx context.Context, in okrGetInput) (any, error) {
	direction := strings.TrimSpace(in.DirectionID)
	if direction == "" {
		return nil, okrInvalid("direction_id is required")
	}
	switch in.Include {
	case "", "all", "okr", "metrics":
	default:
		return nil, okrInvalid("include must be one of all, okr, metrics")
	}
	if in.KRID != "" && in.MetricID != "" {
		return nil, okrInvalid("kr_id and metric_id are mutually exclusive")
	}
	// Every authorized read triggers the one-time import, including a paginated sub-resource request.
	if _, err := s.ensureLegacyImport(ctx, direction); err != nil {
		return nil, err
	}
	if in.KRID != "" {
		notes, cursor, _, err := s.scanNotesPage(ctx, direction, in.KRID, normalizeLimit(in.Limit), in.Cursor)
		if err != nil {
			return nil, err
		}
		return okrPage[progressNote]{Items: normalizeNotes(notes), NextCursor: cursor}, nil
	}
	if in.MetricID != "" {
		points, cursor, _, err := s.scanPointsPage(ctx, direction, in.MetricID, normalizeLimit(in.Limit), in.Cursor)
		if err != nil {
			return nil, err
		}
		return okrPage[metricPoint]{Items: normalizePoints(points), NextCursor: cursor}, nil
	}

	legacyChanged, err := s.legacyChanged(ctx, direction)
	if err != nil {
		return nil, err
	}
	okrRecord, _, err := s.loadOKR(ctx, direction)
	if err != nil {
		return nil, err
	}
	metricsRecord, _, err := s.loadMetrics(ctx, direction)
	if err != nil {
		return nil, err
	}

	resp := okrGetResponse{
		DirectionID:   direction,
		Notes:         map[string]okrPage[progressNote]{},
		Points:        map[string]okrPage[metricPoint]{},
		LegacyChanged: legacyChanged,
	}
	includeOKR := in.Include == "" || in.Include == "all" || in.Include == "okr"
	includeMetrics := in.Include == "" || in.Include == "all" || in.Include == "metrics"
	if includeOKR && okrRecord != nil {
		resp.OKR = okrRecord
		for _, kr := range okrRecord.KeyResults {
			notes, cursor, hasMore, err := s.scanNotesPage(ctx, direction, kr.ID, okrDefaultNotesPerKR, "")
			if err != nil {
				return nil, err
			}
			page := okrPage[progressNote]{Items: normalizeNotes(notes)}
			if hasMore {
				page.NextCursor = cursor
			}
			resp.Notes[kr.ID] = page
		}
	}
	if includeMetrics && metricsRecord != nil {
		resp.Metrics = metricsRecord
		for _, metric := range metricsRecord.Metrics {
			points, cursor, hasMore, err := s.scanPointsPage(ctx, direction, metric.ID, okrDefaultPointsPerMetric, "")
			if err != nil {
				return nil, err
			}
			page := okrPage[metricPoint]{Items: normalizePoints(points)}
			if hasMore {
				page.NextCursor = cursor
			}
			resp.Points[metric.ID] = page
		}
	}
	return resp, nil
}

// ---- revision helpers ----

func expectedRevision(record *modapi.StorageRecord) modapi.RecordRevision {
	if record == nil {
		return 0
	}
	return modapi.RecordRevision(record.Revision)
}

func (s *okrStore) checkAppRevision(in *uint64, current *directionOKR) error {
	if in == nil {
		return nil
	}
	if *in > maxSafeRevision {
		return okrInvalid("revision must be a JavaScript-safe integer (at most 2^53-1)")
	}
	var currentRevision uint64
	if current != nil {
		currentRevision = current.Revision
	}
	if *in != currentRevision {
		return okrFail(okrCodeRevisionConflict, errOKRConflict,
			"revision %d does not match current revision %d", *in, currentRevision)
	}
	return nil
}

func (s *okrStore) checkMetricsRevision(in *uint64, current *directionMetrics) error {
	if in == nil {
		return nil
	}
	if *in > maxSafeRevision {
		return okrInvalid("revision must be a JavaScript-safe integer (at most 2^53-1)")
	}
	var currentRevision uint64
	if current != nil {
		currentRevision = current.Revision
	}
	if *in != currentRevision {
		return okrFail(okrCodeRevisionConflict, errOKRConflict,
			"revision %d does not match current revision %d", *in, currentRevision)
	}
	return nil
}

// conflictRevision rereads the main record after a storage CAS failure so the conflict response carries the
// current application revision. It never overwrites the stored record.
func (s *okrStore) conflictRevision(ctx context.Context, collection, direction string) (uint64, error) {
	record, err := s.get(ctx, collection, okrMainKey(direction))
	if err != nil {
		return 0, err
	}
	if record == nil {
		return 0, nil
	}
	if collection == directionOKRCollection {
		value, err := decodeDirectionOKR(record)
		if err != nil {
			return 0, err
		}
		return value.Revision, nil
	}
	value, err := decodeDirectionMetrics(record)
	if err != nil {
		return 0, err
	}
	return value.Revision, nil
}

func (s *okrStore) commitBatch(ctx context.Context, ops []modapi.RecordOperation) error {
	if err := s.ready(); err != nil {
		return err
	}
	if len(ops) == 0 {
		return nil
	}
	_, err := s.records.Commit(ctx, modapi.RecordCommitRequest{Ops: ops})
	if err == nil {
		return nil
	}
	if errors.Is(err, modapi.ErrRecordConflict) {
		return okrFail(okrCodeRevisionConflict, errOKRConflict, "record revision conflict: %v", err)
	}
	return classifyOKRRecordError(err)
}

func randomID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure means the process cannot safely mint ids; fall back to a timestamp-shaped value.
		return prefix + hex.EncodeToString([]byte(time.Now().UTC().Format("20060102T150405.000000000")))
	}
	return prefix + hex.EncodeToString(b)
}

// ---- OKR save ----

func (s *okrStore) saveOKR(ctx context.Context, in okrSaveInput) (writeResult, error) {
	direction := strings.TrimSpace(in.DirectionID)
	if err := validateID("direction_id", direction); err != nil {
		return writeResult{}, err
	}
	if _, err := s.ensureLegacyImport(ctx, direction); err != nil {
		return writeResult{}, err
	}
	current, record, err := s.loadOKR(ctx, direction)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.checkAppRevision(in.Revision, current); err != nil {
		return writeResult{}, err
	}

	hasField := in.Enabled != nil || in.Objective != nil || in.Guardrails != nil ||
		in.OutOfScope != nil || in.KeyResults != nil || in.RemoveKRIDs != nil
	if !hasField {
		return writeResult{}, okrInvalid("at least one of enabled, objective, guardrails, out_of_scope, key_results or remove_kr_ids is required")
	}

	next := directionOKR{
		DirectionID: direction,
		Revision:    1,
		Enabled:     false,
		Guardrails:  []string{},
		OutOfScope:  []string{},
		KeyResults:  []keyResult{},
	}
	storageExpected := modapi.RecordRevision(0)
	changed := false
	if current != nil {
		next = cloneOKR(*current)
		storageExpected = expectedRevision(record)
	}

	if in.Enabled != nil {
		next.Enabled = *in.Enabled
		changed = true
	}
	if in.Objective != nil {
		objective := strings.TrimSpace(*in.Objective)
		if err := validateUTF8Bytes("objective", objective, okrObjectiveMaxBytes); err != nil {
			return writeResult{}, err
		}
		next.Objective = objective
		changed = true
	}
	if in.Guardrails != nil {
		values, err := validateTextList("guardrails", *in.Guardrails, okrGuardrailMaxCount, okrGuardrailMaxBytes)
		if err != nil {
			return writeResult{}, err
		}
		next.Guardrails = values
		changed = true
	}
	if in.OutOfScope != nil {
		values, err := validateTextList("out_of_scope", *in.OutOfScope, okrGuardrailMaxCount, okrGuardrailMaxBytes)
		if err != nil {
			return writeResult{}, err
		}
		next.OutOfScope = values
		changed = true
	}

	removeSet := map[string]struct{}{}
	if in.RemoveKRIDs != nil {
		for _, id := range *in.RemoveKRIDs {
			if err := validateID("remove_kr_ids", id); err != nil {
				return writeResult{}, err
			}
			removeSet[id] = struct{}{}
		}
		changed = true
	}

	if in.KeyResults != nil {
		patchIDs := map[string]struct{}{}
		for _, patch := range *in.KeyResults {
			id := strings.TrimSpace(patch.ID)
			if id == "" {
				id = randomID("kr-")
			} else if err := validateID("key_results.id", id); err != nil {
				return writeResult{}, err
			}
			if _, clash := removeSet[id]; clash {
				return writeResult{}, okrInvalid("key result %q cannot be both removed and updated", id)
			}
			if _, dup := patchIDs[id]; dup {
				return writeResult{}, okrInvalid("duplicate key result id %q in one request", id)
			}
			patchIDs[id] = struct{}{}

			idx := -1
			for i := range next.KeyResults {
				if next.KeyResults[i].ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				if patch.Title == nil || strings.TrimSpace(*patch.Title) == "" {
					return writeResult{}, okrInvalid("new key result %q requires a non-empty title", id)
				}
				kr := keyResult{ID: id, Criteria: []string{}, LinkedTaskIDs: []string{}}
				if err := applyKRPatch(&kr, patch, true); err != nil {
					return writeResult{}, err
				}
				next.KeyResults = append(next.KeyResults, kr)
			} else {
				if err := applyKRPatch(&next.KeyResults[idx], patch, false); err != nil {
					return writeResult{}, err
				}
			}
			changed = true
		}
	}

	if len(removeSet) > 0 {
		kept := next.KeyResults[:0]
		for _, kr := range next.KeyResults {
			if _, removed := removeSet[kr.ID]; !removed {
				kept = append(kept, kr)
			}
		}
		next.KeyResults = kept
	}

	if next.Enabled {
		if strings.TrimSpace(next.Objective) == "" {
			return writeResult{}, okrInvalid("an enabled OKR requires a non-empty objective")
		}
	}
	if current == nil && !next.Enabled {
		return writeResult{}, okrInvalid("the first OKR must be created with enabled=true")
	}
	if err := validateKeyResults(next.KeyResults); err != nil {
		return writeResult{}, err
	}
	normalizeOKR(&next)

	if current != nil && sameOKR(*current, next) {
		return writeResult{
			DirectionID: direction, Revision: current.Revision, UpdatedAt: current.UpdatedAt, Replayed: true,
		}, nil
	}
	if !changed {
		return writeResult{}, okrInvalid("no OKR field changes were provided")
	}

	now := s.now().UTC()
	if current == nil {
		next.Revision = 1
	} else {
		if current.Revision >= maxSafeRevision {
			return writeResult{}, okrInvalid("revision cannot exceed %d", maxSafeRevision)
		}
		next.Revision = current.Revision + 1
	}
	next.UpdatedAt = now
	if _, err := encodeMainRecord(next, okrMainRecordMaxBytes); err != nil {
		return writeResult{}, err
	}
	op, err := okrPut(directionOKRCollection, okrMainKey(direction), storageExpected,
		[]byte(okrMainKey(direction)), next)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.commitBatch(ctx, []modapi.RecordOperation{op}); err != nil {
		if errors.Is(err, modapi.ErrRecordConflict) {
			rev, rereadErr := s.conflictRevision(ctx, directionOKRCollection, direction)
			if rereadErr == nil {
				return writeResult{}, okrConflictf("revision conflict; current revision is %d", rev)
			}
		}
		return writeResult{}, err
	}
	return writeResult{DirectionID: direction, Revision: next.Revision, UpdatedAt: now}, nil
}

func applyKRPatch(kr *keyResult, p keyResultPatch, isNew bool) error {
	if p.Title != nil {
		title := strings.TrimSpace(*p.Title)
		if isNew || title != "" {
			if err := validateUTF8Bytes("key_results.title", title, okrKeyResultTextMaxBytes); err != nil {
				return err
			}
			kr.Title = title
		} else {
			return okrInvalid("key result title cannot be emptied")
		}
	}
	if p.Scale.Present() {
		if p.Scale.IsNull() {
			kr.Scale = ""
		} else {
			scale := p.Scale.Value()
			if err := validateUTF8Bytes("key_results.scale", scale, okrKeyResultTextMaxBytes); err != nil {
				return err
			}
			kr.Scale = scale
		}
	}
	if p.Status.Present() {
		if p.Status.IsNull() {
			kr.Status = ""
		} else {
			status := p.Status.Value()
			if !validKRStatus(status) {
				return okrInvalid("key result status must be one of met, partial, not_met, paused")
			}
			kr.Status = status
		}
	}
	if p.Criteria != nil {
		values, err := validateTextList("key_results.criteria", *p.Criteria, okrCriteriaMaxCount, okrCriteriaMaxBytes)
		if err != nil {
			return err
		}
		kr.Criteria = values
	}
	if p.LinkedTaskIDs != nil {
		if len(*p.LinkedTaskIDs) > okrLinkedTaskMaxCount {
			return okrInvalid("linked_task_ids must contain at most %d entries", okrLinkedTaskMaxCount)
		}
		values := make([]string, 0, len(*p.LinkedTaskIDs))
		for _, id := range *p.LinkedTaskIDs {
			if err := validateID("linked_task_ids", id); err != nil {
				return err
			}
			values = append(values, id)
		}
		kr.LinkedTaskIDs = values
	}
	if isNew && kr.Title == "" {
		return okrInvalid("new key result requires a non-empty title")
	}
	return nil
}

func validateTextList(field string, values []string, maxCount, maxBytes int) ([]string, error) {
	if len(values) > maxCount {
		return nil, okrInvalid("%s must contain at most %d entries", field, maxCount)
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if err := validateUTF8Bytes(field, value, maxBytes); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

func validateKeyResults(krs []keyResult) error {
	if len(krs) > okrKeyResultMaxCount {
		return okrInvalid("key_results must contain at most %d entries", okrKeyResultMaxCount)
	}
	seen := map[string]struct{}{}
	for i := range krs {
		kr := &krs[i]
		if err := validateID("key_results.id", kr.ID); err != nil {
			return err
		}
		if _, dup := seen[kr.ID]; dup {
			return okrInvalid("duplicate key result id %q", kr.ID)
		}
		seen[kr.ID] = struct{}{}
		if strings.TrimSpace(kr.Title) == "" {
			return okrInvalid("key result %q requires a title", kr.ID)
		}
		if err := validateUTF8Bytes("key_results.title", kr.Title, okrKeyResultTextMaxBytes); err != nil {
			return err
		}
		if err := validateUTF8Bytes("key_results.scale", kr.Scale, okrKeyResultTextMaxBytes); err != nil {
			return err
		}
		if !validKRStatus(kr.Status) {
			return okrInvalid("key result %q has an invalid status", kr.ID)
		}
		if len(kr.Criteria) > okrCriteriaMaxCount {
			return okrInvalid("key result %q has too many criteria", kr.ID)
		}
		for _, c := range kr.Criteria {
			if err := validateUTF8Bytes("criteria", c, okrCriteriaMaxBytes); err != nil {
				return err
			}
		}
		if len(kr.LinkedTaskIDs) > okrLinkedTaskMaxCount {
			return okrInvalid("key result %q has too many linked tasks", kr.ID)
		}
		for _, id := range kr.LinkedTaskIDs {
			if err := validateID("linked_task_ids", id); err != nil {
				return err
			}
		}
	}
	return nil
}

// cloneOKR deep-copies every slice so patching an existing KR cannot mutate the decoded
// current record used for revision and equality checks.
func cloneOKR(o directionOKR) directionOKR {
	c := o
	c.Guardrails = append([]string(nil), o.Guardrails...)
	c.OutOfScope = append([]string(nil), o.OutOfScope...)
	c.KeyResults = make([]keyResult, len(o.KeyResults))
	for i, kr := range o.KeyResults {
		clone := kr
		clone.Criteria = append([]string(nil), kr.Criteria...)
		clone.LinkedTaskIDs = append([]string(nil), kr.LinkedTaskIDs...)
		c.KeyResults[i] = clone
	}
	return c
}

// cloneMetrics deep-copies metric pointers and the optional table.
func cloneMetrics(m directionMetrics) directionMetrics {
	c := m
	c.Metrics = append([]metric(nil), m.Metrics...)
	for i := range c.Metrics {
		if c.Metrics[i].Baseline != nil {
			v := *c.Metrics[i].Baseline
			c.Metrics[i].Baseline = &v
		}
		if c.Metrics[i].Target != nil {
			v := *c.Metrics[i].Target
			c.Metrics[i].Target = &v
		}
	}
	if m.Table != nil {
		table := *m.Table
		table.Columns = append([]string(nil), m.Table.Columns...)
		table.Rows = make([][]string, len(m.Table.Rows))
		for i, row := range m.Table.Rows {
			table.Rows[i] = append([]string(nil), row...)
		}
		c.Table = &table
	}
	return c
}

func sameOKR(a, b directionOKR) bool {
	return a.Enabled == b.Enabled &&
		a.Objective == b.Objective &&
		equalStringSlices(a.Guardrails, b.Guardrails) &&
		equalStringSlices(a.OutOfScope, b.OutOfScope) &&
		sameKeyResults(a.KeyResults, b.KeyResults)
}

func sameKeyResults(a, b []keyResult) bool {
	if len(a) != len(b) {
		return false
	}
	// The stored order is stable for the client, but merge order follows the request; compare as a map.
	ma := map[string]keyResult{}
	for _, kr := range a {
		ma[kr.ID] = kr
	}
	for _, kr := range b {
		old, ok := ma[kr.ID]
		if !ok {
			return false
		}
		if old.Title != kr.Title || old.Scale != kr.Scale || old.Status != kr.Status ||
			!equalStringSlices(old.Criteria, kr.Criteria) ||
			!equalStringSlices(old.LinkedTaskIDs, kr.LinkedTaskIDs) {
			return false
		}
	}
	return true
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- progress notes ----

func (s *okrStore) appendNote(ctx context.Context, in okrNoteInput) (writeResult, error) {
	direction := strings.TrimSpace(in.DirectionID)
	if err := validateID("direction_id", direction); err != nil {
		return writeResult{}, err
	}
	if err := validateID("kr_id", in.KRID); err != nil {
		return writeResult{}, err
	}
	if err := validateID("id", in.ID); err != nil {
		return writeResult{}, err
	}
	text := in.Text
	if strings.TrimSpace(text) == "" {
		return writeResult{}, okrInvalid("text is required")
	}
	if len(text) > okrNoteMaxBytes {
		return writeResult{}, okrTooLargef("progress note exceeds %d bytes", okrNoteMaxBytes)
	}
	var at time.Time
	if in.At != nil {
		if in.At.IsZero() {
			return writeResult{}, okrInvalid("at must be a real timestamp")
		}
		at = in.At.UTC()
	} else {
		at = s.now().UTC()
	}

	if _, err := s.ensureLegacyImport(ctx, direction); err != nil {
		return writeResult{}, err
	}
	okr, okrRecord, err := s.loadOKR(ctx, direction)
	if err != nil {
		return writeResult{}, err
	}
	if okr == nil {
		return writeResult{}, okrNotFoundf("direction OKR is not enabled yet")
	}
	if !krExists(okr.KeyResults, in.KRID) {
		return writeResult{}, okrNotFoundf("key result %q does not exist", in.KRID)
	}

	noteKey := okrNoteKey(direction, in.KRID, in.ID)
	existing, err := s.get(ctx, directionOKRCollection, noteKey)
	if err != nil {
		return writeResult{}, err
	}
	if existing != nil {
		var stored progressNote
		if err := json.Unmarshal(existing.Data, &stored); err != nil {
			return writeResult{}, okrFail(okrCodeUnavailable, errOKRInvalid, "decode progress note: %v", err)
		}
		if stored.KRID != in.KRID || stored.Text != text ||
			(in.At != nil && !stored.At.Equal(at)) {
			return writeResult{}, okrIDConflictf("note id %q already exists with different content", in.ID)
		}
		return writeResult{
			DirectionID: direction, Revision: okr.Revision, UpdatedAt: okr.UpdatedAt,
			Replayed: true, ID: in.ID,
		}, nil
	}

	// Replay/id_conflict is decided before optimistic revision: a retried append with its original
	// revision must replay even after the main record advanced.
	if err := s.checkAppRevision(in.Revision, okr); err != nil {
		return writeResult{}, err
	}
	if okr.Revision >= maxSafeRevision {
		return writeResult{}, okrInvalid("revision cannot exceed %d", maxSafeRevision)
	}

	note := progressNote{
		ID: in.ID, DirectionID: direction, KRID: in.KRID, Text: text, At: at,
	}
	if _, err := encodeMainRecord(note, okrNoteMaxBytes); err != nil {
		return writeResult{}, err
	}
	noteOp, err := okrPut(directionOKRCollection, noteKey, 0,
		okrNoteSortKey(direction, in.KRID, at, in.ID), note)
	if err != nil {
		return writeResult{}, err
	}
	now := s.now().UTC()
	newRevision := okr.Revision + 1
	okr.Revision = newRevision
	okr.UpdatedAt = now
	mainOp, err := okrPut(directionOKRCollection, okrMainKey(direction), expectedRevision(okrRecord),
		[]byte(okrMainKey(direction)), *okr)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.commitBatch(ctx, []modapi.RecordOperation{noteOp, mainOp}); err != nil {
		if errors.Is(err, modapi.ErrRecordConflict) {
			if rev, rereadErr := s.conflictRevision(ctx, directionOKRCollection, direction); rereadErr == nil {
				return writeResult{}, okrConflictf("revision conflict; current revision is %d", rev)
			}
		}
		return writeResult{}, err
	}
	return writeResult{DirectionID: direction, Revision: newRevision, UpdatedAt: now, ID: in.ID}, nil
}

func krExists(krs []keyResult, id string) bool {
	for i := range krs {
		if krs[i].ID == id {
			return true
		}
	}
	return false
}

// ---- metrics save ----

func (s *okrStore) saveMetrics(ctx context.Context, in metricsSaveInput) (writeResult, error) {
	direction := strings.TrimSpace(in.DirectionID)
	if err := validateID("direction_id", direction); err != nil {
		return writeResult{}, err
	}
	if _, err := s.ensureLegacyImport(ctx, direction); err != nil {
		return writeResult{}, err
	}
	current, record, err := s.loadMetrics(ctx, direction)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.checkMetricsRevision(in.Revision, current); err != nil {
		return writeResult{}, err
	}

	hasField := in.Enabled != nil || in.Metrics != nil || in.RemoveMetricIDs != nil || in.Table.Present()
	if !hasField {
		return writeResult{}, okrInvalid("at least one of enabled, metrics, remove_metric_ids or table is required")
	}

	next := directionMetrics{
		DirectionID: direction,
		Metrics:     []metric{},
	}
	storageExpected := modapi.RecordRevision(0)
	if current != nil {
		next = cloneMetrics(*current)
		storageExpected = expectedRevision(record)
	}
	changed := false
	if in.Enabled != nil {
		next.Enabled = *in.Enabled
		changed = true
	}
	removeSet := map[string]struct{}{}
	if in.RemoveMetricIDs != nil {
		for _, id := range *in.RemoveMetricIDs {
			if err := validateID("remove_metric_ids", id); err != nil {
				return writeResult{}, err
			}
			removeSet[id] = struct{}{}
		}
		changed = true
	}
	if in.Metrics != nil {
		patchIDs := map[string]struct{}{}
		for _, patch := range *in.Metrics {
			id := strings.TrimSpace(patch.ID)
			if id == "" {
				id = randomID("metric-")
			} else if err := validateID("metrics.id", id); err != nil {
				return writeResult{}, err
			}
			if _, clash := removeSet[id]; clash {
				return writeResult{}, okrInvalid("metric %q cannot be both removed and updated", id)
			}
			if _, dup := patchIDs[id]; dup {
				return writeResult{}, okrInvalid("duplicate metric id %q in one request", id)
			}
			patchIDs[id] = struct{}{}

			idx := -1
			for i := range next.Metrics {
				if next.Metrics[i].ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				if patch.Title == nil || strings.TrimSpace(*patch.Title) == "" {
					return writeResult{}, okrInvalid("new metric %q requires a non-empty title", id)
				}
				m := metric{ID: id}
				if err := applyMetricPatch(&m, patch, true); err != nil {
					return writeResult{}, err
				}
				next.Metrics = append(next.Metrics, m)
			} else {
				if err := applyMetricPatch(&next.Metrics[idx], patch, false); err != nil {
					return writeResult{}, err
				}
			}
			changed = true
		}
	}
	if len(removeSet) > 0 {
		kept := next.Metrics[:0]
		for _, m := range next.Metrics {
			if _, removed := removeSet[m.ID]; !removed {
				kept = append(kept, m)
			}
		}
		next.Metrics = kept
	}
	if in.Table.Present() {
		if in.Table.IsNull() {
			next.Table = nil
		} else {
			table := in.Table.Value()
			if err := validateTable(&table); err != nil {
				return writeResult{}, err
			}
			next.Table = &table
		}
		changed = true
	}
	if len(next.Metrics) > metricsMaxCount {
		return writeResult{}, okrInvalid("metrics must contain at most %d entries", metricsMaxCount)
	}
	normalizeMetrics(&next)

	if current != nil && sameMetrics(*current, next) {
		return writeResult{
			DirectionID: direction, Revision: current.Revision, UpdatedAt: current.UpdatedAt, Replayed: true,
		}, nil
	}
	if !changed {
		return writeResult{}, okrInvalid("no metrics field changes were provided")
	}

	now := s.now().UTC()
	if current == nil {
		next.Revision = 1
	} else {
		if current.Revision >= maxSafeRevision {
			return writeResult{}, okrInvalid("revision cannot exceed %d", maxSafeRevision)
		}
		next.Revision = current.Revision + 1
	}
	next.UpdatedAt = now
	if _, err := encodeMainRecord(next, okrMainRecordMaxBytes); err != nil {
		return writeResult{}, err
	}
	op, err := okrPut(directionMetricsCollection, metricsMainKey(direction), storageExpected,
		[]byte(metricsMainKey(direction)), next)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.commitBatch(ctx, []modapi.RecordOperation{op}); err != nil {
		if errors.Is(err, modapi.ErrRecordConflict) {
			if rev, rereadErr := s.conflictRevision(ctx, directionMetricsCollection, direction); rereadErr == nil {
				return writeResult{}, okrConflictf("revision conflict; current revision is %d", rev)
			}
		}
		return writeResult{}, err
	}
	return writeResult{DirectionID: direction, Revision: next.Revision, UpdatedAt: now}, nil
}

func applyMetricPatch(m *metric, p metricPatch, isNew bool) error {
	if p.Title != nil {
		title := strings.TrimSpace(*p.Title)
		if title == "" {
			return okrInvalid("metric title cannot be empty")
		}
		if err := validateUTF8Bytes("metrics.title", title, metricTitleMaxBytes); err != nil {
			return err
		}
		m.Title = title
	} else if isNew {
		return okrInvalid("new metric requires a title")
	}
	if p.Unit != nil {
		if err := validateUTF8Bytes("metrics.unit", *p.Unit, metricUnitMaxBytes); err != nil {
			return err
		}
		m.Unit = *p.Unit
	}
	if p.Baseline.Present() {
		if p.Baseline.IsNull() {
			m.Baseline = nil
		} else {
			v := p.Baseline.Value()
			if err := validateFinite("baseline", v); err != nil {
				return err
			}
			m.Baseline = &v
		}
	}
	if p.Target.Present() {
		if p.Target.IsNull() {
			m.Target = nil
		} else {
			v := p.Target.Value()
			if err := validateFinite("target", v); err != nil {
				return err
			}
			m.Target = &v
		}
	}
	return nil
}

func validateTable(t *plainTable) error {
	if t == nil {
		return nil
	}
	if err := validateUTF8Bytes("table.title", t.Title, metricTitleMaxBytes); err != nil {
		return err
	}
	if len(t.Columns) == 0 || len(t.Columns) > tableMaxColumns {
		return okrInvalid("table must have between 1 and %d columns", tableMaxColumns)
	}
	for _, col := range t.Columns {
		if err := validateUTF8Bytes("table column", col, tableCellMaxBytes); err != nil {
			return err
		}
	}
	if len(t.Rows) > tableMaxRows {
		return okrInvalid("table must have at most %d rows", tableMaxRows)
	}
	for ri, row := range t.Rows {
		if len(row) != len(t.Columns) {
			return okrInvalid("table row %d has %d cells but %d columns", ri, len(row), len(t.Columns))
		}
		for _, cell := range row {
			if err := validateUTF8Bytes("table cell", cell, tableCellMaxBytes); err != nil {
				return err
			}
		}
	}
	return nil
}

func sameMetrics(a, b directionMetrics) bool {
	if a.Enabled != b.Enabled || a.Revision != b.Revision ||
		!sameMetricList(a.Metrics, b.Metrics) || !sameTable(a.Table, b.Table) {
		return false
	}
	return true
}

func sameMetricList(a, b []metric) bool {
	if len(a) != len(b) {
		return false
	}
	ma := map[string]metric{}
	for _, m := range a {
		ma[m.ID] = m
	}
	for _, m := range b {
		old, ok := ma[m.ID]
		if !ok || old.Title != m.Title || old.Unit != m.Unit ||
			!equalFloatPtr(old.Baseline, m.Baseline) || !equalFloatPtr(old.Target, m.Target) {
			return false
		}
	}
	return true
}

func equalFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameTable(a, b *plainTable) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Title != b.Title || len(a.Columns) != len(b.Columns) || len(a.Rows) != len(b.Rows) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	for i := range a.Rows {
		if len(a.Rows[i]) != len(b.Rows[i]) {
			return false
		}
		for j := range a.Rows[i] {
			if a.Rows[i][j] != b.Rows[i][j] {
				return false
			}
		}
	}
	return true
}

// ---- metric points ----

func (s *okrStore) recordPoint(ctx context.Context, in metricRecordInput) (writeResult, error) {
	direction := strings.TrimSpace(in.DirectionID)
	if err := validateID("direction_id", direction); err != nil {
		return writeResult{}, err
	}
	if err := validateID("metric_id", in.MetricID); err != nil {
		return writeResult{}, err
	}
	if err := validateID("id", in.ID); err != nil {
		return writeResult{}, err
	}
	if in.Value == nil {
		return writeResult{}, okrInvalid("value is required and must be a finite number (0 is valid)")
	}
	if err := validateFinite("value", *in.Value); err != nil {
		return writeResult{}, err
	}
	note := ""
	if in.Note != nil {
		note = *in.Note
		if len(note) > metricNoteMaxBytes {
			return writeResult{}, okrTooLargef("point note exceeds %d bytes", metricNoteMaxBytes)
		}
	}
	var at *time.Time
	if in.At != nil {
		if in.At.IsZero() {
			return writeResult{}, okrInvalid("at must be a real timestamp")
		}
		t := in.At.UTC()
		at = &t
	} else {
		t := s.now().UTC()
		at = &t
	}

	if _, err := s.ensureLegacyImport(ctx, direction); err != nil {
		return writeResult{}, err
	}
	metrics, record, err := s.loadMetrics(ctx, direction)
	if err != nil {
		return writeResult{}, err
	}
	if metrics == nil {
		return writeResult{}, okrNotFoundf("direction metrics are not configured yet")
	}
	if !metricExists(metrics.Metrics, in.MetricID) {
		return writeResult{}, okrNotFoundf("metric %q does not exist", in.MetricID)
	}

	pointKey := metricPointKey(direction, in.MetricID, in.ID)
	existing, err := s.get(ctx, directionMetricsCollection, pointKey)
	if err != nil {
		return writeResult{}, err
	}
	if existing != nil {
		var stored metricPoint
		if err := json.Unmarshal(existing.Data, &stored); err != nil {
			return writeResult{}, okrFail(okrCodeUnavailable, errOKRInvalid, "decode metric point: %v", err)
		}
		if stored.MetricID != in.MetricID || stored.Value != *in.Value || stored.Note != note ||
			(in.At != nil && (stored.At == nil || !stored.At.Equal(*at))) {
			return writeResult{}, okrIDConflictf("point id %q already exists with different content", in.ID)
		}
		return writeResult{
			DirectionID: direction, Revision: metrics.Revision, UpdatedAt: metrics.UpdatedAt,
			Replayed: true, ID: in.ID,
		}, nil
	}

	// Replay/id_conflict precedes the optimistic revision check for retried appends.
	if err := s.checkMetricsRevision(in.Revision, metrics); err != nil {
		return writeResult{}, err
	}
	if metrics.Revision >= maxSafeRevision {
		return writeResult{}, okrInvalid("revision cannot exceed %d", maxSafeRevision)
	}

	point := metricPoint{
		ID: in.ID, DirectionID: direction, MetricID: in.MetricID, Value: *in.Value,
		At: at, Note: note,
	}
	if _, err := encodeMainRecord(point, okrNoteMaxBytes); err != nil {
		return writeResult{}, err
	}
	pointOp, err := okrPut(directionMetricsCollection, pointKey, 0,
		metricPointSortKey(direction, in.MetricID, at, nil, in.ID), point)
	if err != nil {
		return writeResult{}, err
	}
	now := s.now().UTC()
	newRevision := metrics.Revision + 1
	metrics.Revision = newRevision
	metrics.UpdatedAt = now
	mainOp, err := okrPut(directionMetricsCollection, metricsMainKey(direction), expectedRevision(record),
		[]byte(metricsMainKey(direction)), *metrics)
	if err != nil {
		return writeResult{}, err
	}
	if err := s.commitBatch(ctx, []modapi.RecordOperation{pointOp, mainOp}); err != nil {
		if errors.Is(err, modapi.ErrRecordConflict) {
			if rev, rereadErr := s.conflictRevision(ctx, directionMetricsCollection, direction); rereadErr == nil {
				return writeResult{}, okrConflictf("revision conflict; current revision is %d", rev)
			}
		}
		return writeResult{}, err
	}
	return writeResult{DirectionID: direction, Revision: newRevision, UpdatedAt: now, ID: in.ID}, nil
}

func metricExists(metrics []metric, id string) bool {
	for i := range metrics {
		if metrics[i].ID == id {
			return true
		}
	}
	return false
}

// collectionHighSeq reads the collection water mark via a one-row scan (an empty-key Get returns no rows in the
// PostgreSQL engine and therefore leaves HighSeq at zero).
func (s *okrStore) collectionHighSeq(ctx context.Context, collection string) (uint64, error) {
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(collection),
		Order:      modapi.RecordScanSortAsc,
		Limit:      1,
	})
	if err != nil {
		return 0, err
	}
	return uint64(page.HighSeq), nil
}
