package history

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// UndoDirName is the subdirectory under <state>/history/ holding undo journal
// metadata and sealed rollback snapshots for reversible replay and withdraw ops.
const UndoDirName = "undo"

// UndoJournalVersion is the schema version required on all undo journals.
const UndoJournalVersion = 2

// Undo operation discriminators stored in UndoJournal.Op.
const (
	UndoOpReplay   = "history-replay"
	UndoOpWithdraw = "history-audit-withdraw"
)

// Cross-file phase state machine values for UndoJournal.Phase.
const (
	UndoPhasePrepared  = "prepared"
	UndoPhaseCommitted = "committed"
	UndoPhaseUndoing   = "undoing"
	UndoPhaseConsumed  = "consumed"
)

const undoKeyFileName = ".journal-key"

var (
	// ErrUndoJournalNotFound is returned when no pending undo journal matches.
	ErrUndoJournalNotFound = errors.New("history: no pending undo journal found")
	// ErrUndoJournalConsumed is returned when attempting to apply an already-undone journal.
	ErrUndoJournalConsumed = errors.New("history: undo journal already consumed")
	// ErrUndoJournalOpMismatch is returned when a journal does not match the requested undo command.
	ErrUndoJournalOpMismatch = errors.New("history: undo journal op mismatch")
	// ErrUndoJournalCorrupt is returned when a journal fails integrity or schema checks.
	ErrUndoJournalCorrupt = errors.New("history: undo journal integrity check failed")
	// ErrUndoJournalPathUnsafe is returned when a journal path escapes <state>/history/undo/.
	ErrUndoJournalPathUnsafe = errors.New("history: undo journal path must stay inside history/undo/")
	// ErrUndoJournalNotCommitted is returned when undoing a journal that never reached committed phase.
	ErrUndoJournalNotCommitted = errors.New("history: undo journal is not in committed phase")
)

var undoTagSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// EntryDigest records the exact post-apply state fingerprint of one entry ID
// so undo can verify zero subsequent drift or conflicting edits before mutating.
type EntryDigest struct {
	ID      string `json:"id"`
	Existed bool   `json:"existed"`
	Digest  string `json:"digest,omitempty"`
}

// SidecarDigest records the post-apply SHA-256 fingerprint of a modified
// periodic sidecar file so undo can refuse restore if the file drifted.
type SidecarDigest struct {
	File    string `json:"file"`
	Existed bool   `json:"existed"`
	Digest  string `json:"digest,omitempty"`
}

// EntrySnapshot captures the exact pre-change state of a single entry ID inside
// the sealed payload file (never written in plaintext JSON).
type EntrySnapshot struct {
	ID      string       `json:"id"`
	Existed bool         `json:"existed"`
	Entry   *entry.Entry `json:"entry,omitempty"`
}

// SidecarSnapshot captures the pre-change raw content of a single periodic
// sidecar file modified by a withdraw operation (stored only inside the sealed
// payload file and removed once undo completes).
type SidecarSnapshot struct {
	File    string `json:"file"`
	Existed bool   `json:"existed"`
	Content []byte `json:"content,omitempty"`
}

// UndoPayload is the AES-256-GCM sealed rollback payload stored separately from
// content-free UndoJournal metadata. It is deleted immediately when undo finishes.
type UndoPayload struct {
	OpID             string            `json:"op_id"`
	Snapshots        []EntrySnapshot   `json:"snapshots"`
	SidecarSnapshots []SidecarSnapshot `json:"sidecar_snapshots,omitempty"`
}

// UndoJournal is the content-free metadata sidecar (<name>.json) for one-step
// reversible replay or withdrawal operations. It never stores entry text,
// quotes, or raw model answers.
type UndoJournal struct {
	Version        int             `json:"version"`
	OpID           string          `json:"op_id"`
	Op             string          `json:"op"`
	Phase          string          `json:"phase"`
	StoreID        string          `json:"store_id"`
	Month          string          `json:"month,omitempty"`
	CreatedAt      string          `json:"created_at"`
	CommittedAt    string          `json:"committed_at,omitempty"`
	UndoneAt       string          `json:"undone_at,omitempty"`
	AppliedIDs     []string        `json:"applied_ids"`
	PostDigests    []EntryDigest   `json:"post_digests,omitempty"`
	SidecarDigests []SidecarDigest `json:"sidecar_digests,omitempty"`
	SealedFile     string          `json:"sealed_file,omitempty"`
}

// UndoDir returns <history>/undo.
func (s *Store) UndoDir() string {
	return s.Path(UndoDirName)
}

// ComputeEntryDigest returns the deterministic SHA-256 hex digest of an entry's
// canonical JSON representation (caller must ensure Evidence is hydrated).
func ComputeEntryDigest(e *entry.Entry) (string, error) {
	if e == nil {
		return "", nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	var canonical any
	if err := json.Unmarshal(b, &canonical); err != nil {
		return "", err
	}
	cb, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(cb)
	return hex.EncodeToString(sum[:]), nil
}

// ComputeBytesDigest returns the SHA-256 hex digest of raw bytes.
func ComputeBytesDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ComputeStoreID binds an undo journal to its target state directory and
// installation timestamp so a journal cannot be replayed against another store.
func ComputeStoreID(installed, stateDir string) string {
	clean := filepath.Clean(strings.TrimSpace(stateDir))
	sum := sha256.Sum256([]byte(strings.TrimSpace(installed) + "\x00" + clean))
	return hex.EncodeToString(sum[:])
}

// NewUndoOpID generates an opaque unique operation identifier.
func NewUndoOpID(prefix string, now time.Time) string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	cleanPrefix := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(prefix), "-"), "-")
	if cleanPrefix == "" {
		cleanPrefix = "op"
	}
	return fmt.Sprintf("%s-%s-%s", cleanPrefix, now.UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
}

// DefaultUndoJournalPath returns a deterministic, collision-resistant path under
// <state>/history/undo/ for a new pre-write undo journal metadata file.
func DefaultUndoJournalPath(hs *Store, prefix, tag string, now time.Time) string {
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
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
	name += "-" + hex.EncodeToString(rnd[:])
	return filepath.Join(hs.UndoDir(), name+".json")
}

// ResolveUndoJournalPath restricts journal paths strictly to regular files
// inside <state>/history/undo/, rejecting traversal, escaping symlinks, and
// non-.json names so callers can never overwrite state.json or other files.
func ResolveUndoJournalPath(hs *Store, rawPath string) (string, error) {
	if hs == nil {
		return "", ErrStoreMissing
	}
	undoDir := hs.UndoDir()
	if err := os.MkdirAll(undoDir, 0o700); err != nil {
		return "", err
	}
	absUndo, err := filepath.Abs(undoDir)
	if err != nil {
		return "", err
	}
	realUndo, err := filepath.EvalSymlinks(absUndo)
	if err != nil {
		return "", err
	}

	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", ErrUndoJournalPathUnsafe
	}
	var candidate string
	if filepath.IsAbs(p) {
		candidate = filepath.Clean(p)
	} else {
		candidate = filepath.Clean(filepath.Join(absUndo, p))
	}
	rel, err := filepath.Rel(absUndo, candidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.Contains(rel, string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q", ErrUndoJournalPathUnsafe, filepath.Base(p))
	}
	if !strings.HasSuffix(rel, ".json") {
		return "", fmt.Errorf("%w: journal name must end with .json", ErrUndoJournalPathUnsafe)
	}
	// Reject symlinks at the target path itself.
	if fi, lerr := os.Lstat(candidate); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: symlinks are not allowed", ErrUndoJournalPathUnsafe)
	}
	// Double-check resolved parent matches realUndo.
	realParent, err := filepath.EvalSymlinks(filepath.Dir(candidate))
	if err != nil {
		return "", err
	}
	if realParent != realUndo {
		return "", fmt.Errorf("%w: parent escapes undo directory", ErrUndoJournalPathUnsafe)
	}
	return candidate, nil
}

// loadOrCreateUndoKey returns the 32-byte AES-256 key stored at
// <state>/history/undo/.journal-key (0600), creating it exclusively on first use.
func loadOrCreateUndoKey(hs *Store) ([]byte, error) {
	if err := os.MkdirAll(hs.UndoDir(), 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(hs.UndoDir(), undoKeyFileName)
	b, err := os.ReadFile(keyPath)
	if err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("%w: invalid journal key length", ErrUndoJournalCorrupt)
		}
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, rerr := io.ReadFull(rand.Reader, key); rerr != nil {
		return nil, rerr
	}
	f, oerr := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(oerr, os.ErrExist) {
		// Another process won the race; read its key.
		b2, rerr := os.ReadFile(keyPath)
		if rerr != nil {
			return nil, rerr
		}
		if len(b2) != 32 {
			return nil, fmt.Errorf("%w: invalid journal key length", ErrUndoJournalCorrupt)
		}
		return b2, nil
	}
	if oerr != nil {
		return nil, oerr
	}
	_, werr := f.Write(key)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		return nil, werr
	}
	if serr != nil {
		return nil, serr
	}
	if cerr != nil {
		return nil, cerr
	}
	_ = syncDir(hs.UndoDir())
	return key, nil
}

func sealPayload(hs *Store, sealedName string, payload *UndoPayload) error {
	if payload == nil {
		return errors.New("history: nil undo payload")
	}
	key, err := loadOrCreateUndoKey(hs)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := gcm.Seal(nonce, nonce, plain, []byte(payload.OpID))
	target := filepath.Join(hs.UndoDir(), sealedName)
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(sealed)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(target)
		return werr
	}
	if serr != nil {
		_ = os.Remove(target)
		return serr
	}
	if cerr != nil {
		_ = os.Remove(target)
		return cerr
	}
	return syncDir(hs.UndoDir())
}

// ReadUndoPayload decrypts and validates the sealed rollback payload referenced by j.
func ReadUndoPayload(hs *Store, j *UndoJournal) (*UndoPayload, error) {
	if hs == nil {
		return nil, ErrStoreMissing
	}
	if j == nil || strings.TrimSpace(j.SealedFile) == "" {
		return nil, fmt.Errorf("%w: missing sealed payload reference", ErrUndoJournalCorrupt)
	}
	if strings.Contains(j.SealedFile, string(filepath.Separator)) || strings.Contains(j.SealedFile, "..") {
		return nil, fmt.Errorf("%w: invalid sealed payload filename", ErrUndoJournalPathUnsafe)
	}
	target := filepath.Join(hs.UndoDir(), j.SealedFile)
	if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: sealed payload symlink not allowed", ErrUndoJournalPathUnsafe)
	}
	sealed, err := os.ReadFile(target)
	if err != nil {
		return nil, fmt.Errorf("read sealed undo payload: %w", err)
	}
	key, err := os.ReadFile(filepath.Join(hs.UndoDir(), undoKeyFileName))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(sealed) < ns {
		return nil, fmt.Errorf("%w: sealed payload truncated", ErrUndoJournalCorrupt)
	}
	plain, err := gcm.Open(nil, sealed[:ns], sealed[ns:], []byte(j.OpID))
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt sealed payload: %v", ErrUndoJournalCorrupt, err)
	}
	var payload UndoPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, fmt.Errorf("%w: decode sealed payload: %v", ErrUndoJournalCorrupt, err)
	}
	if err := ValidateUndoPayload(j, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// ValidateUndoJournal checks schema version, phase, timestamps, duplicate IDs,
// and AppliedIDs <-> PostDigests 1:1 consistency.
func ValidateUndoJournal(j *UndoJournal) error {
	if j == nil {
		return fmt.Errorf("%w: nil journal", ErrUndoJournalCorrupt)
	}
	if j.Version != UndoJournalVersion {
		return fmt.Errorf("%w: unsupported version %d (want %d)", ErrUndoJournalCorrupt, j.Version, UndoJournalVersion)
	}
	if strings.TrimSpace(j.OpID) == "" {
		return fmt.Errorf("%w: missing op_id", ErrUndoJournalCorrupt)
	}
	if j.Op != UndoOpReplay && j.Op != UndoOpWithdraw {
		return fmt.Errorf("%w: unknown op %q", ErrUndoJournalCorrupt, j.Op)
	}
	switch j.Phase {
	case UndoPhasePrepared, UndoPhaseCommitted, UndoPhaseUndoing, UndoPhaseConsumed:
	default:
		return fmt.Errorf("%w: unknown phase %q", ErrUndoJournalCorrupt, j.Phase)
	}
	if _, err := time.Parse(time.RFC3339Nano, j.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid created_at timestamp", ErrUndoJournalCorrupt)
	}
	if j.Phase == UndoPhaseCommitted || j.Phase == UndoPhaseUndoing || j.Phase == UndoPhaseConsumed {
		if len(j.AppliedIDs) == 0 {
			return fmt.Errorf("%w: empty applied_ids", ErrUndoJournalCorrupt)
		}
	}
	appliedSet := make(map[string]bool, len(j.AppliedIDs))
	for _, id := range j.AppliedIDs {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("%w: blank entry id in applied_ids", ErrUndoJournalCorrupt)
		}
		if appliedSet[id] {
			return fmt.Errorf("%w: duplicate entry id %q in applied_ids", ErrUndoJournalCorrupt, id)
		}
		appliedSet[id] = true
	}
	if len(j.PostDigests) > 0 {
		if len(j.PostDigests) != len(appliedSet) {
			return fmt.Errorf("%w: post_digests count %d != applied_ids count %d", ErrUndoJournalCorrupt, len(j.PostDigests), len(appliedSet))
		}
		seen := make(map[string]bool, len(j.PostDigests))
		for _, pd := range j.PostDigests {
			if !appliedSet[pd.ID] || seen[pd.ID] {
				return fmt.Errorf("%w: post_digests mismatch for id %q", ErrUndoJournalCorrupt, pd.ID)
			}
			seen[pd.ID] = true
		}
	}
	return nil
}

// ValidateUndoPayload checks 1:1 consistency between journal AppliedIDs and
// decrypted snapshots, inner/outer ID equality, and non-nil Entry when Existed=true.
func ValidateUndoPayload(j *UndoJournal, p *UndoPayload) error {
	if p == nil {
		return fmt.Errorf("%w: nil payload", ErrUndoJournalCorrupt)
	}
	if p.OpID != j.OpID {
		return fmt.Errorf("%w: payload op_id mismatch", ErrUndoJournalCorrupt)
	}
	appliedSet := make(map[string]bool, len(j.AppliedIDs))
	for _, id := range j.AppliedIDs {
		appliedSet[id] = true
	}
	if len(p.Snapshots) != len(appliedSet) {
		return fmt.Errorf("%w: snapshots count %d != applied_ids count %d", ErrUndoJournalCorrupt, len(p.Snapshots), len(appliedSet))
	}
	seen := make(map[string]bool, len(p.Snapshots))
	for _, snap := range p.Snapshots {
		if !appliedSet[snap.ID] || seen[snap.ID] {
			return fmt.Errorf("%w: snapshot id %q does not match applied_ids", ErrUndoJournalCorrupt, snap.ID)
		}
		seen[snap.ID] = true
		if snap.Existed {
			if snap.Entry == nil {
				return fmt.Errorf("%w: snapshot %q marked existed=true with nil entry", ErrUndoJournalCorrupt, snap.ID)
			}
			if snap.Entry.ID != snap.ID {
				return fmt.Errorf("%w: snapshot outer id %q != inner entry id %q", ErrUndoJournalCorrupt, snap.ID, snap.Entry.ID)
			}
		}
	}
	return nil
}

// CreatePreparedUndoJournal exclusively creates (O_CREATE|O_EXCL) the sealed
// snapshot file and the content-free prepared metadata journal inside
// <state>/history/undo/. It refuses to overwrite existing files.
func CreatePreparedUndoJournal(hs *Store, rawPath string, j *UndoJournal, payload *UndoPayload) (string, error) {
	if hs == nil {
		return "", ErrStoreMissing
	}
	if j == nil || payload == nil {
		return "", errors.New("history: journal and payload are required")
	}
	path, err := ResolveUndoJournalPath(hs, rawPath)
	if err != nil {
		return "", err
	}
	j.Version = UndoJournalVersion
	j.Phase = UndoPhasePrepared
	if j.OpID == "" {
		j.OpID = NewUndoOpID(j.Op, time.Now().UTC())
	}
	payload.OpID = j.OpID
	sealedName := strings.TrimSuffix(filepath.Base(path), ".json") + ".sealed"
	j.SealedFile = sealedName
	if err := ValidateUndoJournal(j); err != nil {
		return "", err
	}
	if err := ValidateUndoPayload(j, payload); err != nil {
		return "", err
	}
	if err := sealPayload(hs, sealedName, payload); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		_ = os.Remove(filepath.Join(hs.UndoDir(), sealedName))
		return "", err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Remove(filepath.Join(hs.UndoDir(), sealedName))
		return "", err
	}
	_, werr := f.Write(b)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(path)
		_ = os.Remove(filepath.Join(hs.UndoDir(), sealedName))
		if werr != nil {
			return "", werr
		}
		if serr != nil {
			return "", serr
		}
		return "", cerr
	}
	if err := syncDir(hs.UndoDir()); err != nil {
		return "", err
	}
	return path, nil
}

// UpdateUndoJournal atomically replaces the metadata file at path (must already
// reside inside <state>/history/undo/).
func UpdateUndoJournal(hs *Store, path string, j *UndoJournal) error {
	resolved, err := ResolveUndoJournalPath(hs, path)
	if err != nil {
		return err
	}
	if err := ValidateUndoJournal(j); err != nil {
		return err
	}
	return writeJSONAtomic(resolved, j)
}

// CommitUndoJournal transitions a prepared journal to committed with its
// post-apply digests.
func CommitUndoJournal(hs *Store, path string, j *UndoJournal, at time.Time, postDigests []EntryDigest, sidecarDigests []SidecarDigest) error {
	j.Phase = UndoPhaseCommitted
	j.CommittedAt = at.UTC().Format(time.RFC3339Nano)
	j.PostDigests = postDigests
	j.SidecarDigests = sidecarDigests
	return UpdateUndoJournal(hs, path, j)
}

// MarkUndoJournalUndoing transitions a committed journal to undoing before
// mutating state.json or periodic sidecars.
func MarkUndoJournalUndoing(hs *Store, path string, j *UndoJournal) error {
	j.Phase = UndoPhaseUndoing
	return UpdateUndoJournal(hs, path, j)
}

// ConsumeUndoJournal deletes the sealed rollback payload file and marks the
// journal metadata consumed, leaving zero rollback text/quotes on disk.
func ConsumeUndoJournal(hs *Store, path string, j *UndoJournal, at time.Time) error {
	if j.SealedFile != "" && !strings.Contains(j.SealedFile, string(filepath.Separator)) && !strings.Contains(j.SealedFile, "..") {
		if err := os.Remove(filepath.Join(hs.UndoDir(), j.SealedFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	j.SealedFile = ""
	j.Phase = UndoPhaseConsumed
	j.UndoneAt = at.UTC().Format(time.RFC3339Nano)
	return UpdateUndoJournal(hs, path, j)
}

// ReadUndoJournal loads and validates an undo journal metadata file.
func ReadUndoJournal(path string) (*UndoJournal, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var j UndoJournal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("%w: parse %s: %v", ErrUndoJournalCorrupt, filepath.Base(path), err)
	}
	if err := ValidateUndoJournal(&j); err != nil {
		return nil, err
	}
	return &j, nil
}

// LatestPendingUndoJournal returns the most recent non-consumed undo journal
// matching op under <state>/history/undo/. It compares parsed time.Time values
// and fails immediately on any corrupt journal file instead of silently falling
// back to an older journal.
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
		at   time.Time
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
			// Fail closed on corrupt journals so a damaged newer journal can
			// never be silently skipped in favor of an older one.
			return "", nil, fmt.Errorf("corrupt undo journal %s: %w", de.Name(), rerr)
		}
		if j.Op != op || j.Phase == UndoPhaseConsumed {
			continue
		}
		parsedAt, _ := time.Parse(time.RFC3339Nano, j.CreatedAt)
		cands = append(cands, candidate{path: p, name: de.Name(), at: parsedAt, j: j})
	}
	if len(cands) == 0 {
		return "", nil, ErrUndoJournalNotFound
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].at.Equal(cands[j].at) {
			return cands[i].at.After(cands[j].at)
		}
		return cands[i].name > cands[j].name
	})
	return cands[0].path, cands[0].j, nil
}
