package taskworkspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/modapi"
)

// New independent OKR and metrics collections. They are deliberately separate from the four frozen legacy
// collections: the new store never writes back to okr_state/okr_observations/okr_evidence/okr_rollups.
const (
	directionOKRCollection     = "direction_okr"
	directionMetricsCollection = "direction_metrics"

	// Storage capacity limits from the product contract.
	okrMainRecordMaxBytes    = 96 * 1024
	okrNoteMaxBytes          = 32 * 1024
	okrIDMaxBytes            = 128
	okrObjectiveMaxBytes     = 4096
	okrGuardrailMaxCount     = 16
	okrGuardrailMaxBytes     = 1024
	okrKeyResultMaxCount     = 16
	okrKeyResultTextMaxBytes = 1024
	okrCriteriaMaxCount      = 16
	okrCriteriaMaxBytes      = 8192
	okrLinkedTaskMaxCount    = 64
	metricsMaxCount          = 32
	metricTitleMaxBytes      = 1024
	metricUnitMaxBytes       = 128
	metricNoteMaxBytes       = 4096
	tableMaxColumns          = 12
	tableMaxRows             = 100
	tableCellMaxBytes        = 1024

	// Read pagination.
	okrDefaultLimit           = 20
	okrMaxLimit               = 100
	okrDefaultNotesPerKR      = 3
	okrDefaultPointsPerMetric = 30
	maxSafeRevision           = uint64(1<<53 - 1)

	// Import credential skip reasons.
	legacySkipNoPointer   = "no_active_pointer"
	legacySkipNotActive   = "cycle_not_active"
	legacySkipNotVisible  = "target_not_visible"
	legacySkipNotAccepted = "target_not_accepted"
	legacySkipUnreadable  = "unreadable_source"
)

// Error codes are part of the thin tool/HTTP contract and are carried in the error message and via okrAPIError.Code.
const (
	okrCodeInvalidArgument  = "invalid_argument"
	okrCodeUnauthorized     = "unauthorized"
	okrCodeNotFound         = "not_found"
	okrCodeRevisionConflict = "revision_conflict"
	okrCodeIDConflict       = "id_conflict"
	okrCodeTooLarge         = "too_large"
	okrCodeUnavailable      = "unavailable"
)

type okrAPIError struct {
	code  string
	cause error
	msg   string
}

func (e *okrAPIError) Error() string { return e.code + ": " + e.msg }
func (e *okrAPIError) Unwrap() error { return e.cause }
func (e *okrAPIError) Code() string  { return e.code }

func okrFail(code string, cause error, format string, args ...any) error {
	return &okrAPIError{code: code, cause: cause, msg: fmt.Sprintf(format, args...)}
}

func okrInvalid(format string, args ...any) error {
	return okrFail(okrCodeInvalidArgument, errOKRInvalid, format, args...)
}

func okrNotFoundf(format string, args ...any) error {
	return okrFail(okrCodeNotFound, errOKRNotFound, format, args...)
}

func okrConflictf(format string, args ...any) error {
	return okrFail(okrCodeRevisionConflict, errOKRConflict, format, args...)
}

func okrIDConflictf(format string, args ...any) error {
	return okrFail(okrCodeIDConflict, errOKRConflict, format, args...)
}

func okrTooLargef(format string, args ...any) error {
	return okrFail(okrCodeTooLarge, errOKRInvalid, format, args...)
}

func okrUnavailablef(format string, args ...any) error {
	return okrFail(okrCodeUnavailable, errOKRUnavailable, format, args...)
}

func okrUnauthorizedf(format string, args ...any) error {
	return okrFail(okrCodeUnauthorized, errOKRForbidden, format, args...)
}

func okrErrorCode(err error) string {
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return ""
}

// directionOKR is the one main record per direction. It never embeds the growing note history.
type directionOKR struct {
	DirectionID string      `json:"direction_id"`
	Revision    uint64      `json:"revision"`
	Enabled     bool        `json:"enabled"`
	Objective   string      `json:"objective"`
	Guardrails  []string    `json:"guardrails"`
	OutOfScope  []string    `json:"out_of_scope"`
	KeyResults  []keyResult `json:"key_results"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// keyResult is one outcome key result. Criteria and linked tasks are plain data; the server never derives status
// from evidence, commits or tasks.
type keyResult struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Scale         string   `json:"scale,omitempty"`
	Status        string   `json:"status,omitempty"`
	Criteria      []string `json:"criteria"`
	LinkedTaskIDs []string `json:"linked_task_ids"`
}

// progressNote is one appended historical note; append-only and never edited.
type progressNote struct {
	ID          string    `json:"id"`
	DirectionID string    `json:"direction_id"`
	KRID        string    `json:"kr_id"`
	Text        string    `json:"text"`
	At          time.Time `json:"at"`
}

// directionMetrics is the independent optional observation board per direction. It is not linked to OKR KRs.
type directionMetrics struct {
	DirectionID string      `json:"direction_id"`
	Revision    uint64      `json:"revision"`
	Enabled     bool        `json:"enabled"`
	Metrics     []metric    `json:"metrics"`
	Table       *plainTable `json:"table,omitempty"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// metric is one observation definition. Baseline and target are optional numbers; zero is a real value.
type metric struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Unit     string   `json:"unit,omitempty"`
	Baseline *float64 `json:"baseline,omitempty"`
	Target   *float64 `json:"target,omitempty"`
}

// metricPoint is one reading. At is absent only for legacy mainline-order-only readings; Order then carries the
// zero-padded order used for its sort key.
type metricPoint struct {
	ID          string     `json:"id"`
	DirectionID string     `json:"direction_id"`
	MetricID    string     `json:"metric_id"`
	Value       float64    `json:"value"`
	At          *time.Time `json:"at,omitempty"`
	Order       *uint64    `json:"order,omitempty"`
	Note        string     `json:"note,omitempty"`
}

// plainTable is an optional small manually maintained table; it is not a collection of points.
type plainTable struct {
	Title   string     `json:"title,omitempty"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// legacyImport is the one-time source-selection receipt. It is written in the same atomic batch as the imported
// records. SourceHeads are the old collection high-water sequences captured at import time.
type legacyImport struct {
	DirectionID     string            `json:"direction_id"`
	SourceTenureID  string            `json:"source_tenure_id,omitempty"`
	SourceCycleID   string            `json:"source_cycle_id,omitempty"`
	SourceDigest    string            `json:"source_digest"`
	SourceHeads     map[string]uint64 `json:"source_heads"`
	ImportedAt      time.Time         `json:"imported_at"`
	ImportedOKR     bool              `json:"imported_okr"`
	ImportedMetrics bool              `json:"imported_metrics"`
	SkippedReason   string            `json:"skipped_reason,omitempty"`
}

// Key layout for the two new collections. Every identity is hashed in the record key; stable plain IDs remain in
// the JSON value.
func okrMainKey(direction modapi.WorkspaceDirectionKey) string {
	return "d/" + okrIDHash(string(direction))
}

func okrNoteKey(direction modapi.WorkspaceDirectionKey, kr, note string) string {
	return "n/" + okrIDHash(string(direction)) + "/" + okrIDHash(kr) + "/" + okrIDHash(note)
}

func okrNoteSortKey(direction modapi.WorkspaceDirectionKey, kr string, at time.Time, note string) []byte {
	return []byte("n/" + okrIDHash(string(direction)) + "/" + okrIDHash(kr) + "/" + okrTimeKey(at) + "/" + okrIDHash(note))
}

func okrNotePrefix(direction modapi.WorkspaceDirectionKey, kr string) []byte {
	return []byte("n/" + okrIDHash(string(direction)) + "/" + okrIDHash(kr) + "/")
}

func okrImportKey(direction modapi.WorkspaceDirectionKey) string {
	return "i/" + okrIDHash(string(direction))
}

func metricsMainKey(direction modapi.WorkspaceDirectionKey) string {
	return "d/" + okrIDHash(string(direction))
}

func metricPointKey(direction modapi.WorkspaceDirectionKey, metric, point string) string {
	return "p/" + okrIDHash(string(direction)) + "/" + okrIDHash(metric) + "/" + okrIDHash(point)
}

func metricPointSortKey(direction modapi.WorkspaceDirectionKey, metric string, at *time.Time, order *uint64, point string) []byte {
	// The lowercase t/ prefix sorts above the legacy m/ mainline-order prefix in descending
	// scans (ASCII 't' > 'm'), so a timed reading always ranks before an order-only reading.
	if at != nil && !at.IsZero() {
		return []byte("p/" + okrIDHash(string(direction)) + "/" + okrIDHash(metric) + "/t/" + okrTimeKey(*at) + "/" + okrIDHash(point))
	}
	var ord uint64
	if order != nil {
		ord = *order
	}
	return []byte(fmt.Sprintf("p/%s/%s/m/%020d/%s", okrIDHash(string(direction)), okrIDHash(metric), ord, okrIDHash(point)))
}

func metricPointPrefix(direction modapi.WorkspaceDirectionKey, metric string) []byte {
	return []byte("p/" + okrIDHash(string(direction)) + "/" + okrIDHash(metric) + "/")
}

// validateID enforces the shared identifier bound: non-empty UTF-8 without NUL, at most 128 bytes.
func validateID(field, value string) error {
	if value == "" {
		return okrInvalid("%s is required", field)
	}
	if !utf8.ValidString(value) || stringsContainsNUL(value) {
		return okrInvalid("%s must be valid UTF-8 without NUL bytes", field)
	}
	if len(value) > okrIDMaxBytes {
		return okrInvalid("%s must be at most %d bytes", field, okrIDMaxBytes)
	}
	return nil
}

func stringsContainsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

func validateFinite(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return okrInvalid("%s must be a finite number", field)
	}
	return nil
}

func validateOptionalFinite(field string, v *float64) error {
	if v == nil {
		return nil
	}
	return validateFinite(field, *v)
}

func validateUTF8Bytes(field, value string, max int) error {
	if !utf8.ValidString(value) {
		return okrInvalid("%s must be valid UTF-8", field)
	}
	if len(value) > max {
		return okrInvalid("%s must be at most %d bytes", field, max)
	}
	return nil
}

func validKRStatus(status string) bool {
	switch status {
	case "", "met", "partial", "not_met", "paused":
		return true
	default:
		return false
	}
}

// encodeRecord marshals and enforces the main-record size bound before a commit is built.
func encodeMainRecord[T any](value T, limit int) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, okrInvalid("encode record: %v", err)
	}
	if len(data) > limit {
		return nil, okrTooLargef("record exceeds %d bytes", limit)
	}
	return data, nil
}

func decodeDirectionOKR(record *modapi.StorageRecord) (directionOKR, error) {
	var out directionOKR
	if record == nil {
		return out, nil
	}
	if err := json.Unmarshal(record.Data, &out); err != nil {
		return out, okrFail(okrCodeUnavailable, errOKRInvalid, "decode direction okr record: %v", err)
	}
	normalizeOKR(&out)
	return out, nil
}

func decodeDirectionMetrics(record *modapi.StorageRecord) (directionMetrics, error) {
	var out directionMetrics
	if record == nil {
		return out, nil
	}
	if err := json.Unmarshal(record.Data, &out); err != nil {
		return out, okrFail(okrCodeUnavailable, errOKRInvalid, "decode direction metrics record: %v", err)
	}
	normalizeMetrics(&out)
	return out, nil
}

func normalizeOKR(o *directionOKR) {
	if o.Guardrails == nil {
		o.Guardrails = []string{}
	}
	if o.OutOfScope == nil {
		o.OutOfScope = []string{}
	}
	if o.KeyResults == nil {
		o.KeyResults = []keyResult{}
	}
	for i := range o.KeyResults {
		if o.KeyResults[i].Criteria == nil {
			o.KeyResults[i].Criteria = []string{}
		}
		if o.KeyResults[i].LinkedTaskIDs == nil {
			o.KeyResults[i].LinkedTaskIDs = []string{}
		}
	}
}

func normalizeMetrics(m *directionMetrics) {
	if m.Metrics == nil {
		m.Metrics = []metric{}
	}
	if m.Table != nil {
		if m.Table.Columns == nil {
			m.Table.Columns = []string{}
		}
		if m.Table.Rows == nil {
			m.Table.Rows = [][]string{}
		}
	}
}

// notes and points are stored records as an answer gives them: under the id the caller knows.
func (d okrDirection) notes(stored []progressNote) []progressNote {
	out := make([]progressNote, len(stored))
	for i, note := range stored {
		note.DirectionID = d.id
		out[i] = note
	}
	return out
}

func (d okrDirection) points(stored []metricPoint) []metricPoint {
	out := make([]metricPoint, len(stored))
	for i, point := range stored {
		point.DirectionID = d.id
		out[i] = point
	}
	return out
}
