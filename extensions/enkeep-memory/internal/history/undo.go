package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// UndoDirName is the subdirectory under <state>/history/ holding pre-write undo
// journals for reversible replay and audit-withdraw operations.
const UndoDirName = "undo"

// Undo operation discriminators stored in UndoJournal.Op.
const (
	UndoOpReplay   = "history-replay"
	UndoOpWithdraw = "history-audit-withdraw"
)

var (
	// ErrUndoJournalNotFound is returned when no pending undo journal matches.
	ErrUndoJournalNotFound = errors.New("history: no pending undo journal found")
	// ErrUndoJournalConsumed is returned when attempting to apply an already-undone journal.
	ErrUndoJournalConsumed = errors.New("history: undo journal already consumed")
	// ErrUndoJournalOpMismatch is returned when a journal does not match the requested undo command.
	ErrUndoJournalOpMismatch = errors.New("history: undo journal op mismatch")
)

var undoTagSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// EntrySnapshot captures the exact pre-change state of a single entry ID before
// a replay-apply or audit-withdraw mutation.
type EntrySnapshot struct {
	ID      string       `json:"id"`
	Existed bool         `json:"existed"`
	Entry   *entry.Entry `json:"entry,omitempty"`
}

// UndoJournal records pre-write entry snapshots for one-step reversible replay
// or withdrawal operations. It never contains rule bodies beyond the snapshots
// required for byte-equivalent restoration of state.json, and CLI outputs only
// print its path and IDs/counts.
type UndoJournal struct {
	Op         string          `json:"op"`
	Month      string          `json:"month,omitempty"`
	CreatedAt  string          `json:"created_at"`
	AppliedIDs []string        `json:"applied_ids"`
	Snapshots  []EntrySnapshot `json:"snapshots"`
	UndoneAt   string          `json:"undone_at,omitempty"`
}

// UndoDir returns <history>/undo.
func (s *Store) UndoDir() string {
	return s.Path(UndoDirName)
}

// DefaultUndoJournalPath returns a deterministic, collision-resistant path under
// <state>/history/undo/ for a new pre-write undo journal.
func DefaultUndoJournalPath(hs *Store, prefix, tag string, now time.Time) string {
	ts := now.UTC().Format("20060102T150405.000000000Z")
	cleanPrefix := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(prefix), "-"), "-")
	if cleanPrefix == "" {
		cleanPrefix = "op"
	}
	cleanTag := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(tag), "-"), "-")
	name := cleanPrefix + "-" + ts
	if cleanTag != "" {
		name += "-" + cleanTag
	}
	return filepath.Join(hs.UndoDir(), name+".json")
}

// WriteUndoJournal atomically persists j to path.
func WriteUndoJournal(path string, j *UndoJournal) error {
	if j == nil {
		return errors.New("history: nil undo journal")
	}
	if strings.TrimSpace(path) == "" {
		return errors.New("history: undo journal path is required")
	}
	return writeJSONAtomic(path, j)
}

// ReadUndoJournal loads and decodes an undo journal from path.
func ReadUndoJournal(path string) (*UndoJournal, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var j UndoJournal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("parse undo journal %s: %w", path, err)
	}
	return &j, nil
}

// LatestPendingUndoJournal returns the most recent un-consumed undo journal
// matching op under <state>/history/undo/.
func LatestPendingUndoJournal(hs *Store, op string) (string, *UndoJournal, error) {
	if hs == nil {
		return "", nil, ErrStoreMissing
	}
	dir := hs.UndoDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, ErrUndoJournalNotFound
	}
	if err != nil {
		return "", nil, err
	}
	type candidate struct {
		path string
		name string
		j    *UndoJournal
	}
	var cands []candidate
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		p := filepath.Join(dir, de.Name())
		j, rerr := ReadUndoJournal(p)
		if rerr != nil {
			continue
		}
		if j.Op != op || strings.TrimSpace(j.UndoneAt) != "" {
			continue
		}
		cands = append(cands, candidate{path: p, name: de.Name(), j: j})
	}
	if len(cands) == 0 {
		return "", nil, ErrUndoJournalNotFound
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].j.CreatedAt != cands[j].j.CreatedAt {
			return cands[i].j.CreatedAt > cands[j].j.CreatedAt
		}
		return cands[i].name > cands[j].name
	})
	return cands[0].path, cands[0].j, nil
}

// MarkUndoJournalConsumed stamps UndoneAt and atomically rewrites the journal so
// a repeated undo refuses cleanly.
func MarkUndoJournalConsumed(path string, j *UndoJournal, at time.Time) error {
	if j == nil {
		return errors.New("history: nil undo journal")
	}
	j.UndoneAt = at.UTC().Format(time.RFC3339Nano)
	return WriteUndoJournal(path, j)
}
