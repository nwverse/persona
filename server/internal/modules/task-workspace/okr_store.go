package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	okrStateCollection       = "okr_state"
	okrObservationCollection = "okr_observations"
	okrEvidenceCollection    = "okr_evidence"
	okrRollupCollection      = "okr_rollups"
	okrFixedNanoTimeLayout   = "2006-01-02T15:04:05.000000000Z"
)

var (
	errOKRInvalid     = errors.New("invalid OKR request")
	errOKRNotFound    = errors.New("OKR record not found")
	errOKRConflict    = errors.New("OKR record conflict")
	errOKRForbidden   = errors.New("OKR operation is not permitted by the direction controls")
	errOKRUnavailable = modapi.ErrRecordUnavailable
)

// okrStore reads the four declared record collections. The write paths are retired: the collections stay frozen and
// every retained method only performs Get/Scan reads. It has no database or Core dependency beyond the narrow
// RecordsPort; every identity in a key is hashed to stay inside the record key bound while the stored value keeps the
// stable identifiers for validation and display.
type okrStore struct {
	records    modapi.RecordsPort
	directions okrDirectionReader
	lead       modapi.WorkspaceLeadAuthority
	now        func() time.Time

	// importMu guards the per-direction first-import single flight.
	importMu      sync.Mutex
	importFlights map[modapi.WorkspaceDirectionKey]*importFlight
}

// importFlight is the shared result of one in-process first import for a direction.
type importFlight struct {
	done    chan struct{}
	receipt *legacyImport
	err     error
}

// okrDirectionReader is the narrow existence/tenure boundary supplied by the selected manager. A missing port means
// record-only discovery; a lookup failure fails closed.
type okrDirectionReader interface {
	Directions(context.Context) ([]modapi.WorkspaceDirection, error)
	Direction(context.Context, modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error)
}

func newOKRStore(records modapi.RecordsPort) *okrStore {
	return &okrStore{records: records, now: time.Now}
}

func (s *okrStore) ready() error {
	if s == nil || s.records == nil {
		return errOKRUnavailable
	}
	return nil
}

func okrInvalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errOKRInvalid, fmt.Sprintf(format, args...))
}

func classifyOKRRecordError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		return fmt.Errorf("%w: %v", errOKRUnavailable, err)
	case errors.Is(err, modapi.ErrRecordConflict):
		return fmt.Errorf("%w: %v", errOKRConflict, err)
	case errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordQuota), errors.Is(err, modapi.ErrRecordCursor):
		return fmt.Errorf("%w: %v", errOKRInvalid, err)
	default:
		return err
	}
}

func okrIDHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

func okrKey(value string) modapi.RecordLogicalKey { return modapi.RecordLogicalKey(value) }

func okrPrefixEnd(prefix []byte) []byte {
	end := append([]byte(nil), prefix...)
	for i := len(end) - 1; i >= 0; i-- {
		if end[i] < 0xff {
			end[i]++
			return end[:i+1]
		}
	}
	return nil
}

func okrTimeKey(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00.000000000Z"
	}
	return t.UTC().Format(okrFixedNanoTimeLayout)
}

func okrActiveKey(direction modapi.WorkspaceDirectionKey, tenure string) string {
	return "a/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure)
}

func okrActivePrefix(direction modapi.WorkspaceDirectionKey) []byte {
	return []byte("a/" + okrIDHash(string(direction)) + "/")
}

func okrCycleKey(direction modapi.WorkspaceDirectionKey, tenure, cycle string) string {
	return "c/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle)
}

func okrCyclePrefix(direction modapi.WorkspaceDirectionKey, tenure string) []byte {
	return []byte("c/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure) + "/")
}

func okrDirectionCyclePrefix(direction modapi.WorkspaceDirectionKey) []byte {
	return []byte("c/" + okrIDHash(string(direction)) + "/")
}

func okrControlsKey(direction modapi.WorkspaceDirectionKey, tenure string) string {
	return "p/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure)
}

func okrControlsPrefix(direction modapi.WorkspaceDirectionKey) []byte {
	return []byte("p/" + okrIDHash(string(direction)) + "/")
}

func okrObservationPrefix(direction modapi.WorkspaceDirectionKey, tenure, cycle string) []byte {
	return []byte("o/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrRollupPrefix(direction modapi.WorkspaceDirectionKey, tenure, cycle string) []byte {
	return []byte("l/" + okrIDHash(string(direction)) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrDecode[T any](record *modapi.StorageRecord) (T, error) {
	var value T
	if record == nil {
		return value, nil
	}
	if err := json.Unmarshal(record.Data, &value); err != nil {
		return value, fmt.Errorf("okr: decode stored record %q: %w", record.Key, err)
	}
	return value, nil
}

func (s *okrStore) get(ctx context.Context, collection, key string) (*modapi.StorageRecord, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	result, err := s.records.Get(ctx, modapi.RecordGetQuery{
		Collection: modapi.RecordCollection(collection),
		Keys:       []modapi.RecordLogicalKey{okrKey(key)},
	})
	if err != nil {
		return nil, classifyOKRRecordError(err)
	}
	if len(result.Results) == 0 || !result.Results[0].Found {
		return nil, nil
	}
	return result.Results[0].Record, nil
}

func (s *okrStore) scanPage(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := s.ready(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	if query.Limit <= 0 || query.Limit > modapi.RecordScanLimit {
		query.Limit = modapi.RecordScanLimit
	}
	result, err := s.records.Scan(ctx, query)
	if err != nil {
		return modapi.RecordScanResult{}, classifyOKRRecordError(err)
	}
	return result, nil
}

func (s *okrStore) scanAll(ctx context.Context, collection string, order modapi.RecordScanOrder, lower, upper []byte) ([]modapi.StorageRecord, error) {
	var records []modapi.StorageRecord
	cursor := ""
	for {
		page, err := s.scanPage(ctx, modapi.RecordScanQuery{
			Collection: modapi.RecordCollection(collection),
			Order:      order,
			Lower:      lower,
			Upper:      upper,
			Cursor:     cursor,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, page.Records...)
		if !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			return records, nil
		}
		cursor = page.NextCursor
	}
}

// okrDirection is one direction as a single read of the manager told it. Records are kept by key, so they stay when
// another conversation takes the direction over; id is what callers know it by and is in every answer, and tenure ranks
// legacy sources. A caller's own id is never a key: it can name another direction by the time it is used.
type okrDirection struct {
	key        modapi.WorkspaceDirectionKey
	id, tenure string
}

func okrDirectionOf(view modapi.WorkspaceDirection) (okrDirection, error) {
	d := okrDirection{key: view.Key, id: string(view.ID), tenure: string(view.TenureID)}
	if d.key == "" || d.id == "" {
		return okrDirection{}, okrUnavailablef("direction %q has no identity", view.ID)
	}
	return d, validateID("direction_id", string(d.key))
}

// Scope tiers rank existing OKR ownership records for a direction.
const (
	okrScopeOpenCycle   = 3 // non-active open pointer (a/ -> draft or paused)
	okrScopeActiveCycle = 4 // active cycle pointer (a/ -> active)
)

type okrScopeCandidate struct {
	tenure    string
	tier      int
	updatedAt time.Time
	revision  uint64
}

func scopeCandidateBeats(a, b okrScopeCandidate, manager string) bool {
	if a.tier != b.tier {
		return a.tier > b.tier
	}
	if !a.updatedAt.Equal(b.updatedAt) {
		return a.updatedAt.After(b.updatedAt)
	}
	if a.revision != b.revision {
		return a.revision > b.revision
	}
	if manager != "" && (a.tenure == manager) != (b.tenure == manager) {
		return a.tenure == manager
	}
	return a.tenure < b.tenure
}

type okrActivePointer struct {
	DirectionID okrwire.DirectionID `json:"direction_id"`
	TenureID    okrwire.TenureID    `json:"tenure_id"`
	CycleID     okrwire.CycleID     `json:"cycle_id"`
	UpdatedAt   time.Time           `json:"updated_at"`
}

// okrPut builds one JSON Put operation. Expected is the storage revision (0 requires absence); application-level
// revisions live in the record value and are checked separately by the callers.
func okrPut(collection, key string, expected modapi.RecordRevision, sortKey []byte, value any) (modapi.RecordOperation, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return modapi.RecordOperation{}, okrInvalid("encode record %q: %v", key, err)
	}
	if sortKey == nil {
		sortKey = []byte{}
	}
	return modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   expected,
		SortKey:    sortKey,
		Data:       data,
	}, nil
}
