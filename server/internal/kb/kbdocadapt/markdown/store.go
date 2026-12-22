// Package markdown is the file-backed kbdoc port for managed Markdown collections.
//
//persona:layer library
package markdown

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const (
	markdownStateVersion = 1
	markdownStateDir     = ".persona-managed-memory"
	markdownStateName    = "state.json"
	markdownFilesDir     = "files"
	markdownLegacyDir    = "legacy"
)

// MarkdownAdapter is the Core-side bounded file port for the Builtin Markdown
// engine. It owns the filesystem lock and the sidecar journal. Callers only
// pass logical names and revisions through kbdoc values.
type MarkdownAdapter struct {
	root    string
	mu      *sync.Mutex
	project bool
	dir     *os.Root
	noteMax int
}

var markdownLocks sync.Map // clean root -> *sync.Mutex, shared by every adapter instance in this process

type markdownState struct {
	Version     int                          `json:"version"`
	Revision    int64                        `json:"revision"`
	ImportedAt  int64                        `json:"imported_revision,omitempty"`
	Mode        kbdoc.MarkdownMode           `json:"mode"`
	Writer      kbdoc.MarkdownWriter         `json:"writer"`
	Pending     bool                         `json:"pending,omitempty"`
	Files       map[string]markdownStateFile `json:"files,omitempty"`
	Candidates  map[string]markdownStateFile `json:"candidates,omitempty"`
	LastKey     string                       `json:"last_key,omitempty"`
	LastHash    string                       `json:"last_hash,omitempty"`
	LastReceipt *kbdoc.MarkdownReceipt       `json:"last_receipt,omitempty"`
}

type markdownStateFile struct {
	SHA256     string    `json:"sha256"`
	Revision   int64     `json:"revision"`
	ModifiedAt time.Time `json:"modified_at,omitzero"`
}

// NewMarkdownAdapter binds a logical Markdown root. The root is created lazily
// by the first operation so read-only inspection of a fresh node has no side
// effects.
func NewMarkdownAdapter(root string) *MarkdownAdapter {
	key := filepath.Clean(root)
	lock, _ := markdownLocks.LoadOrStore(key, &sync.Mutex{})
	return &MarkdownAdapter{root: root, mu: lock.(*sync.Mutex)}
}

// NewProject binds only a project's published rules and Markdown memory paths.
func NewProject(root *os.Root, noteMax int) *MarkdownAdapter {
	a := NewMarkdownAdapter(root.Name())
	a.project = true
	a.dir = root
	a.noteMax = noteMax
	return a
}

// Protected reports whether legacy writes must stop for this collection.
func (a *MarkdownAdapter) Protected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, err := a.loadState()
	if err != nil && a.dir == nil {
		if info, statErr := os.Stat(a.root); statErr == nil && !info.IsDir() {
			return false // The legacy writer will report the unusable directory and apply its retry delay.
		}
	}
	return err != nil || (state != nil && state.Mode != kbdoc.MarkdownLegacy && state.Mode != kbdoc.MarkdownPending)
}

// HasRecovery reports whether a legacy-only purge would miss managed copies.
func (a *MarkdownAdapter) HasRecovery() (bool, error) {
	_, err := os.Lstat(a.stateDir())
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func (a *MarkdownAdapter) allows(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	if strings.EqualFold(first, markdownStateDir) {
		return false
	}
	return !a.project || name == "agent-notes.md" || name == "MEMORY.md" || strings.HasPrefix(name, "memory/")
}

// NewMarkdownStore is the descriptive alias used by callers that treat this
// adapter as a store.
func NewMarkdownStore(root string) *MarkdownAdapter { return NewMarkdownAdapter(root) }

// Snapshot discovers a legacy collection or reads the managed collection and
// checks every compatibility projection for owner edits.
func (a *MarkdownAdapter) Snapshot(ctx context.Context) (kbdoc.MarkdownSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownSnapshot{}, err
	}
	return a.snapshotLocked()
}

// Discover is an explicit alias for Snapshot used by migration callers.
func (a *MarkdownAdapter) Discover(ctx context.Context) (kbdoc.MarkdownSnapshot, error) {
	return a.Snapshot(ctx)
}

// Read returns one bounded logical file. It reads the managed canonical copy
// when available and otherwise reads the legacy projection.
func (a *MarkdownAdapter) Read(ctx context.Context, name string) (kbdoc.MarkdownFile, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownFile{}, err
	}
	if err := validateMarkdownName(name); err != nil {
		return kbdoc.MarkdownFile{}, err
	}
	if !a.allows(name) {
		return kbdoc.MarkdownFile{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "name", Message: "markdown file not found"}
	}
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownFile{}, err
	}
	path := filepath.Join(a.root, filepath.FromSlash(name))
	if state != nil && (state.Mode == kbdoc.MarkdownManaged || state.Mode == kbdoc.MarkdownReadOnly) {
		meta, ok := state.Files[name]
		if !ok {
			return kbdoc.MarkdownFile{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "name", Message: "markdown file not found"}
		}
		path = filepath.Join(a.stateFilesDir(), filepath.FromSlash(name))
		file, err := a.readMarkdownFile(path, name)
		if err == nil && file.SHA256 != meta.SHA256 {
			return kbdoc.MarkdownFile{}, markdownConflict("files", "retained Markdown does not match its collection revision")
		}
		file.ReadOnly, file.Revision = true, meta.Revision
		return file, err
	}
	return a.readMarkdownFile(path, name)
}

// Import copies all existing Markdown files into the managed store and
// replaces their original paths with read-only compatibility projections. An
// offline import records only a pending state, leaving source bytes untouched.
func (a *MarkdownAdapter) Import(ctx context.Context, in kbdoc.MarkdownImport) (kbdoc.MarkdownReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := kbdoc.ValidateMarkdownImport(in); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if in.Writer == "" {
		in.Writer = kbdoc.MarkdownWriterBuiltin
	}
	if in.Online && in.Writer != kbdoc.MarkdownWriterBuiltin {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "online import requires the builtin writer")
	}
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	current, err := a.snapshotWithState(state)
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if in.BaseRevision != current.Revision {
		return kbdoc.MarkdownReceipt{}, markdownConflict("revision", "markdown revision is stale")
	}
	if len(current.ExternalEdits) > 0 {
		return kbdoc.MarkdownReceipt{}, markdownConflict("owner_edit", "compatibility projection has an owner edit candidate")
	}
	if state != nil && state.Mode == kbdoc.MarkdownManaged && state.Writer == kbdoc.MarkdownWriterBuiltin {
		return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Files: current.Files}, nil
	}
	if current.Mode == kbdoc.MarkdownReadOnly {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "resume the retained collection with a writer handoff")
	}
	files := current.Files
	if !in.Online {
		if current.Pending {
			return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Pending: true, Files: files}, nil
		}
		if state == nil {
			state = &markdownState{Version: markdownStateVersion}
		}
		state.Revision++
		state.Mode = kbdoc.MarkdownPending
		state.Writer = kbdoc.MarkdownWriterLegacy
		state.Pending = true
		state.Files = stateFiles(files)
		if err := a.saveState(state); err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
		return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Pending: true, Files: files}, nil
	}

	if err := a.ensureRoot(); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	next := current.Revision + 1
	if err := a.saveRollback(a.legacyDir(next), files); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := a.publishCanonical(files); err != nil {
		return kbdoc.MarkdownReceipt{}, errors.Join(err, a.replaceProjection(files, nil))
	}
	if state == nil {
		state = &markdownState{Version: markdownStateVersion}
	}
	state.Version = markdownStateVersion
	state.Revision = next
	state.ImportedAt = next
	state.Mode = kbdoc.MarkdownManaged
	state.Writer = in.Writer
	state.Pending = false
	state.Files = stateFilesAtRevision(files, next)
	state.Candidates = nil
	state.LastKey, state.LastHash, state.LastReceipt = "", "", nil
	if err := a.saveState(state); err != nil {
		return kbdoc.MarkdownReceipt{}, errors.Join(err, a.replaceProjection(files, nil))
	}
	return kbdoc.MarkdownReceipt{Revision: next, Mode: state.Mode, Writer: state.Writer, Imported: true, Changed: true, Files: files}, nil
}

// Migrate is a migration-oriented alias for Import.
func (a *MarkdownAdapter) Migrate(ctx context.Context, in kbdoc.MarkdownImport) (kbdoc.MarkdownReceipt, error) {
	return a.Import(ctx, in)
}

// Commit applies a managed whole-file replacement under revision CAS. Every
// target is staged and atomically renamed. The sidecar is written last, so a
// failed operation leaves the previous revision readable.
func (a *MarkdownAdapter) Commit(ctx context.Context, c kbdoc.MarkdownCommit) (kbdoc.MarkdownReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := kbdoc.ValidateMarkdownCommit(c); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	for _, f := range c.Files {
		if err := validateMarkdownName(f.Name); err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
		if !a.allows(f.Name) {
			return kbdoc.MarkdownReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "name", Message: "file is outside the memory collection"}
		}
		if err := a.checkPublicationLimit(f); err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
	}
	for _, name := range c.Delete {
		if err := validateMarkdownName(name); err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
		if !a.allows(name) {
			return kbdoc.MarkdownReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "delete", Message: "file is outside the memory collection"}
		}
	}
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if state == nil || state.Mode != kbdoc.MarkdownManaged || state.Writer != kbdoc.MarkdownWriterBuiltin {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "managed Markdown writer is not active")
	}
	hash := ""
	if c.IdempotencyKey != "" {
		body, err := json.Marshal(c)
		if err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
		hash = kbdoc.MarkdownSHA256(body)
		if c.IdempotencyKey == state.LastKey {
			if state.LastReceipt != nil && hash == state.LastHash {
				return *state.LastReceipt, nil
			}
			return kbdoc.MarkdownReceipt{}, markdownConflict("idempotency_key", "operation ID was used for a different commit")
		}
	}
	if c.BaseRevision != state.Revision {
		return kbdoc.MarkdownReceipt{}, markdownConflict("revision", "markdown revision is stale")
	}
	current, err := a.snapshotWithState(state)
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if len(current.ExternalEdits) > 0 {
		return kbdoc.MarkdownReceipt{}, markdownConflict("owner_edit", "compatibility projection has an owner edit candidate")
	}

	nextFiles := cloneStateFiles(state.Files)
	sizes := make(map[string]int, len(current.Files))
	for _, file := range current.Files {
		sizes[file.Name] = len(file.Content)
	}
	for _, name := range c.Delete {
		delete(nextFiles, name)
		delete(sizes, name)
	}
	nextRevision := state.Revision + 1
	for _, f := range c.Files {
		sizes[f.Name] = len(f.Content)
		nextFiles[f.Name] = markdownStateFile{SHA256: kbdoc.MarkdownSHA256(f.Content), Revision: nextRevision, ModifiedAt: f.ModifiedAt.UTC()}
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	if len(sizes) > kbdoc.MaxMarkdownFiles || total > kbdoc.MaxMarkdownTotalBytes {
		return kbdoc.MarkdownReceipt{}, markdownLimit("commit exceeds the collection limits")
	}
	oldFiles := current.Files
	backup := filepath.Join(a.stateDir(), fmt.Sprintf("rollback-%d", state.Revision))
	if err := a.saveRollback(backup, oldFiles); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	for _, f := range c.Files {
		if err := a.writeManagedFile(f); err != nil {
			return kbdoc.MarkdownReceipt{}, errors.Join(err, a.rollbackCommit(backup, oldFiles, c.Files))
		}
	}
	for _, name := range c.Delete {
		if err := a.removeManagedFile(name); err != nil {
			return kbdoc.MarkdownReceipt{}, errors.Join(err, a.rollbackCommit(backup, oldFiles, c.Files))
		}
	}
	state.Revision = nextRevision
	state.Files = nextFiles
	state.Candidates = nil
	state.LastKey, state.LastHash = c.IdempotencyKey, hash
	receipt := kbdoc.MarkdownReceipt{Revision: nextRevision, Mode: state.Mode, Writer: state.Writer, Changed: len(c.Files) > 0 || len(c.Delete) > 0}
	state.LastReceipt = &receipt
	if err := a.saveState(state); err != nil {
		return kbdoc.MarkdownReceipt{}, errors.Join(err, a.rollbackCommit(backup, oldFiles, c.Files))
	}
	return receipt, nil
}

// Handoff changes the active writer under CAS and keeps projections readable.
func (a *MarkdownAdapter) Handoff(ctx context.Context, h kbdoc.MarkdownHandoff) (kbdoc.MarkdownReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := kbdoc.ValidateMarkdownHandoff(h); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if state == nil {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "legacy Markdown has not been imported")
	}
	if h.BaseRevision != state.Revision {
		return kbdoc.MarkdownReceipt{}, markdownConflict("revision", "markdown revision is stale")
	}
	if h.From != "" && h.From != state.Writer {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "writer handoff source is stale")
	}
	current, err := a.snapshotWithState(state)
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if len(current.ExternalEdits) > 0 {
		return kbdoc.MarkdownReceipt{}, markdownConflict("owner_edit", "compatibility projection has an owner edit candidate")
	}
	if h.To == state.Writer {
		return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer}, nil
	}
	if (state.Mode == kbdoc.MarkdownLegacy || state.Mode == kbdoc.MarkdownPending) ||
		(h.To == kbdoc.MarkdownWriterBuiltin && state.Mode != kbdoc.MarkdownManaged && state.Mode != kbdoc.MarkdownReadOnly) {
		return kbdoc.MarkdownReceipt{}, markdownConflict("mode", "builtin writer requires managed mode")
	}
	if h.To == kbdoc.MarkdownWriterLegacy {
		if err := a.replaceProjection(current.Files, nil); err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
	}
	state.Revision++
	state.Writer = h.To
	switch h.To {
	case kbdoc.MarkdownWriterNone:
		state.Mode = kbdoc.MarkdownReadOnly
	case kbdoc.MarkdownWriterLegacy:
		state.Mode = kbdoc.MarkdownLegacy
	default:
		state.Mode = kbdoc.MarkdownManaged
	}
	state.Pending = false
	state.LastKey, state.LastHash, state.LastReceipt = "", "", nil
	if err := a.saveState(state); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Changed: true}, nil
}

// TransferWriter is an explicit alias for Handoff.
func (a *MarkdownAdapter) TransferWriter(ctx context.Context, h kbdoc.MarkdownHandoff) (kbdoc.MarkdownReceipt, error) {
	return a.Handoff(ctx, h)
}

// Disable leaves the retained Markdown projections readable and stops all
// managed writes.
func (a *MarkdownAdapter) Disable(ctx context.Context, baseRevision int64) (kbdoc.MarkdownReceipt, error) {
	return a.Handoff(ctx, kbdoc.MarkdownHandoff{BaseRevision: baseRevision, To: kbdoc.MarkdownWriterNone})
}

// Rollback restores the pre-migration source tree and advances the revision.
// Canonical managed files remain under the hidden directory for recovery.
func (a *MarkdownAdapter) Rollback(ctx context.Context, baseRevision int64) (kbdoc.MarkdownReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := markdownContext(ctx); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if state == nil {
		return kbdoc.MarkdownReceipt{}, markdownConflict("mode", "Markdown is not managed")
	}
	if baseRevision != state.Revision {
		return kbdoc.MarkdownReceipt{}, markdownConflict("revision", "markdown revision is stale")
	}
	current, err := a.snapshotWithState(state)
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if len(current.ExternalEdits) > 0 {
		return kbdoc.MarkdownReceipt{}, markdownConflict("owner_edit", "compatibility projection has an owner edit candidate")
	}
	if state.Mode == kbdoc.MarkdownLegacy {
		return kbdoc.MarkdownReceipt{}, markdownConflict("mode", "Markdown is already in legacy mode")
	}
	legacy := current.Files
	if state.Mode != kbdoc.MarkdownPending {
		legacy, err = a.readTree(a.legacyDir(state.ImportedAt))
		if err != nil {
			return kbdoc.MarkdownReceipt{}, err
		}
		if err := a.replaceProjection(legacy, state.Files); err != nil {
			return kbdoc.MarkdownReceipt{}, errors.Join(err, a.publishCanonical(current.Files))
		}
	}
	state = &markdownState{Mode: kbdoc.MarkdownLegacy, Writer: kbdoc.MarkdownWriterLegacy, Revision: state.Revision + 1}
	if err := a.saveState(state); err != nil {
		if current.Mode != kbdoc.MarkdownPending {
			err = errors.Join(err, a.publishCanonical(current.Files))
		}
		return kbdoc.MarkdownReceipt{}, err
	}
	return kbdoc.MarkdownReceipt{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Changed: true, Files: legacy}, nil
}

func (a *MarkdownAdapter) snapshotLocked() (kbdoc.MarkdownSnapshot, error) {
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownSnapshot{}, err
	}
	return a.snapshotWithState(state)
}

func (a *MarkdownAdapter) snapshotWithState(state *markdownState) (kbdoc.MarkdownSnapshot, error) {
	if state == nil {
		files, err := a.scanLegacy()
		if err != nil {
			return kbdoc.MarkdownSnapshot{}, err
		}
		return kbdoc.MarkdownSnapshot{Mode: kbdoc.MarkdownLegacy, Writer: kbdoc.MarkdownWriterLegacy, Files: files}, nil
	}
	if state.Mode == kbdoc.MarkdownLegacy {
		files, err := a.scanLegacy()
		if err != nil {
			return kbdoc.MarkdownSnapshot{}, err
		}
		return kbdoc.MarkdownSnapshot{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Files: files}, nil
	}
	snapshot := kbdoc.MarkdownSnapshot{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Pending: state.Pending}
	if state.Mode == kbdoc.MarkdownPending {
		legacy, err := a.scanLegacy()
		if err != nil {
			return kbdoc.MarkdownSnapshot{}, err
		}
		snapshot.Files = legacy
		return snapshot, nil
	}
	files, err := a.canonicalFiles(state.Files)
	if err != nil {
		return kbdoc.MarkdownSnapshot{}, err
	}
	snapshot.Files = files
	candidates, err := a.findExternalEdits(state)
	if err != nil {
		return kbdoc.MarkdownSnapshot{}, err
	}
	snapshot.ExternalEdits = candidates
	return snapshot, nil
}

func (a *MarkdownAdapter) findExternalEdits(state *markdownState) ([]kbdoc.MarkdownFile, error) {
	actual, err := a.scanLegacy()
	if err != nil {
		return nil, err
	}
	want := state.Files
	byName := make(map[string]kbdoc.MarkdownFile, len(actual))
	for _, f := range actual {
		byName[f.Name] = f
	}
	var candidates []kbdoc.MarkdownFile
	for name, got := range byName {
		wantFile, ok := want[name]
		if !ok || wantFile.SHA256 != got.SHA256 {
			got.ReadOnly = false
			candidates = append(candidates, got)
		}
	}
	for name := range want {
		if _, ok := byName[name]; !ok {
			candidates = append(candidates, kbdoc.MarkdownFile{Name: name})
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })
	return candidates, nil
}

func (a *MarkdownAdapter) scanLegacy() ([]kbdoc.MarkdownFile, error) {
	if err := a.validateRoot(); err != nil {
		return nil, err
	}
	root, err := a.openRoot()
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []kbdoc.MarkdownFile
	total := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == markdownStateDir {
			return fs.SkipDir
		}
		if entry.IsDir() {
			if a.project && name != "." && name != "memory" && !strings.HasPrefix(name, "memory/") {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			return nil
		}
		if !a.allows(name) || !entry.Type().IsRegular() {
			return nil
		}
		if len(files) >= kbdoc.MaxMarkdownFiles {
			return markdownLimit("too many markdown files")
		}
		if err := validateMarkdownName(name); err != nil {
			return err
		}
		file, err := a.readMarkdownFile(filepath.Join(a.root, filepath.FromSlash(name)), name)
		if err != nil {
			return err
		}
		if err := a.checkPublicationLimit(file); err != nil {
			return err
		}
		total += len(file.Content)
		if total > kbdoc.MaxMarkdownTotalBytes {
			return markdownLimit("markdown collection exceeds the aggregate limit")
		}
		files = append(files, file)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func (a *MarkdownAdapter) writeManagedFile(f kbdoc.MarkdownFile) error {
	mode, err := a.projectionMode(f.Name)
	if err != nil {
		return err
	}
	canonical := filepath.Join(a.stateFilesDir(), filepath.FromSlash(f.Name))
	if err := a.writeMarkdownAtomic(canonical, f.Content, 0o600); err != nil {
		return err
	}
	projection := filepath.Join(a.root, filepath.FromSlash(f.Name))
	if err := a.writeMarkdownAtomic(projection, f.Content, mode); err != nil {
		return err
	}
	return nil
}

func (a *MarkdownAdapter) checkPublicationLimit(file kbdoc.MarkdownFile) error {
	if a.noteMax > 0 && file.Name == "agent-notes.md" && len(file.Content) > a.noteMax {
		return markdownLimit("agent notes exceed the published note limit")
	}
	return nil
}

func (a *MarkdownAdapter) projectionMode(name string) (os.FileMode, error) {
	root, err := a.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	info, err := root.Lstat(filepath.FromSlash(name))
	if os.IsNotExist(err) {
		return 0o400, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, markdownConflict("name", "projection is no longer a regular file")
	}
	return info.Mode().Perm() & 0o444, nil
}

func (a *MarkdownAdapter) removeManagedFile(name string) error {
	for _, path := range []string{filepath.Join(a.stateFilesDir(), filepath.FromSlash(name)), filepath.Join(a.root, filepath.FromSlash(name))} {
		if err := a.remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) publishCanonical(files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		if err := a.writeManagedFile(f); err != nil {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) saveRollback(dir string, files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		if err := a.writeMarkdownAtomic(filepath.Join(dir, filepath.FromSlash(f.Name)), f.Content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) restoreRollback(dir string, files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		file, err := a.readMarkdownFile(filepath.Join(dir, filepath.FromSlash(f.Name)), f.Name)
		if err != nil {
			return err
		}
		if err := a.writeManagedFile(file); err != nil {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) rollbackCommit(dir string, oldFiles, replacements []kbdoc.MarkdownFile) error {
	if err := a.restoreRollback(dir, oldFiles); err != nil {
		return err
	}
	old := make(map[string]bool, len(oldFiles))
	for _, f := range oldFiles {
		old[f.Name] = true
	}
	for _, f := range replacements {
		if !old[f.Name] {
			if err := a.removeManagedFile(f.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *MarkdownAdapter) replaceProjection(legacy []kbdoc.MarkdownFile, managed map[string]markdownStateFile) error {
	if err := a.ensureRoot(); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, f := range legacy {
		want[f.Name] = true
		if err := a.writeMarkdownAtomic(filepath.Join(a.root, filepath.FromSlash(f.Name)), f.Content, 0o600); err != nil {
			return err
		}
	}
	for name := range managed {
		if want[name] {
			continue
		}
		if err := a.remove(filepath.Join(a.root, filepath.FromSlash(name))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) readTree(root string) ([]kbdoc.MarkdownFile, error) {
	parent, err := a.openRoot()
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	name, err := filepath.Rel(a.root, root)
	if err != nil {
		return nil, err
	}
	dir, err := parent.OpenRoot(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	clone := NewMarkdownAdapter(dir.Name())
	clone.dir, clone.project, clone.noteMax = dir, a.project, a.noteMax
	return clone.scanLegacy()
}

func (a *MarkdownAdapter) loadState() (*markdownState, error) {
	b, _, err := a.readBounded(a.statePath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state markdownState
	if err := json.Unmarshal(b, &state); err != nil {
		return nil, fmt.Errorf("markdown state: %w", err)
	}
	if state.Version != markdownStateVersion || state.Revision < 0 || len(state.Files) > kbdoc.MaxMarkdownFiles {
		return nil, errors.New("markdown state has an unsupported version")
	}
	for name := range state.Files {
		if err := validateMarkdownName(name); err != nil || !a.allows(name) {
			return nil, errors.New("markdown state contains an invalid file name")
		}
	}
	return &state, nil
}

func (a *MarkdownAdapter) saveState(state *markdownState) error {
	state.Version = markdownStateVersion
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return a.writeMarkdownAtomic(a.statePath(), b, 0o600)
}

func (a *MarkdownAdapter) ensureRoot() error {
	if a.root == "" {
		return errors.New("markdown root is empty")
	}
	if a.dir != nil {
		return nil
	}
	return os.MkdirAll(a.root, 0o700)
}

func (a *MarkdownAdapter) validateRoot() error {
	if a.root == "" {
		return errors.New("markdown root is empty")
	}
	return nil
}

func (a *MarkdownAdapter) stateDir() string  { return filepath.Join(a.root, markdownStateDir) }
func (a *MarkdownAdapter) statePath() string { return filepath.Join(a.stateDir(), markdownStateName) }
func (a *MarkdownAdapter) stateFilesDir() string {
	return filepath.Join(a.stateDir(), markdownFilesDir)
}

func (a *MarkdownAdapter) legacyDir(revision int64) string {
	if revision == 0 {
		return filepath.Join(a.stateDir(), markdownLegacyDir)
	}
	return filepath.Join(a.stateDir(), fmt.Sprintf("legacy-%d", revision))
}

func stateFiles(files []kbdoc.MarkdownFile) map[string]markdownStateFile {
	return stateFilesAtRevision(files, 0)
}

func stateFilesAtRevision(files []kbdoc.MarkdownFile, revision int64) map[string]markdownStateFile {
	out := make(map[string]markdownStateFile, len(files))
	for _, f := range files {
		out[f.Name] = markdownStateFile{SHA256: kbdoc.MarkdownSHA256(f.Content), Revision: revision, ModifiedAt: f.ModifiedAt.UTC()}
	}
	return out
}

func cloneStateFiles(in map[string]markdownStateFile) map[string]markdownStateFile {
	out := make(map[string]markdownStateFile, len(in))
	for name, f := range in {
		out[name] = f
	}
	return out
}

func (a *MarkdownAdapter) canonicalFiles(files map[string]markdownStateFile) ([]kbdoc.MarkdownFile, error) {
	out := make([]kbdoc.MarkdownFile, 0, len(files))
	total := 0
	for name, meta := range files {
		file, err := a.readMarkdownFile(filepath.Join(a.stateFilesDir(), filepath.FromSlash(name)), name)
		if err != nil {
			return nil, err
		}
		total += len(file.Content)
		if total > kbdoc.MaxMarkdownTotalBytes || file.SHA256 != meta.SHA256 {
			return nil, markdownConflict("files", "retained Markdown does not match its collection revision")
		}
		file.ReadOnly, file.Revision, file.ModifiedAt = true, meta.Revision, meta.ModifiedAt
		out = append(out, file)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (a *MarkdownAdapter) openRoot() (*os.Root, error) {
	if a.dir != nil {
		return a.dir.OpenRoot(".")
	}
	return os.OpenRoot(a.root)
}

func (a *MarkdownAdapter) readMarkdownFile(path, name string) (kbdoc.MarkdownFile, error) {
	content, info, err := a.readBounded(path)
	if err != nil {
		if os.IsNotExist(err) {
			return kbdoc.MarkdownFile{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "name", Message: "markdown file not found"}
		}
		return kbdoc.MarkdownFile{}, err
	}
	return kbdoc.MarkdownFile{Name: name, Content: content, SHA256: kbdoc.MarkdownSHA256(content), ModifiedAt: info.ModTime().UTC(), ReadOnly: info.Mode().Perm()&0o222 == 0}, nil
}

func (a *MarkdownAdapter) readBounded(path string) ([]byte, os.FileInfo, error) {
	name, err := filepath.Rel(a.root, path)
	if err != nil {
		return nil, nil, err
	}
	root, err := a.openRoot()
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > kbdoc.MaxMarkdownFileBytes {
		return nil, nil, markdownLimit("markdown file is not a bounded regular file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, nil, markdownConflict("name", "markdown file changed while it was opened")
	}
	content, err := io.ReadAll(io.LimitReader(file, kbdoc.MaxMarkdownFileBytes+1))
	if len(content) > kbdoc.MaxMarkdownFileBytes {
		return nil, nil, markdownLimit("markdown file exceeds the file limit")
	}
	return content, opened, err
}

func (a *MarkdownAdapter) remove(path string) error {
	name, err := filepath.Rel(a.root, path)
	if err != nil {
		return err
	}
	root, err := a.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(name)
}

func (a *MarkdownAdapter) writeMarkdownAtomic(path string, content []byte, mode os.FileMode) error {
	if len(content) > kbdoc.MaxMarkdownFileBytes {
		return markdownLimit("markdown file exceeds the file limit")
	}
	name, err := filepath.Rel(a.root, path)
	if err != nil {
		return err
	}
	root, err := a.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmpPath := filepath.Join(dir, ".markdown-"+rand.Text()+".tmp")
	tmp, err := root.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	remove := true
	defer func() {
		if remove {
			_ = root.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpPath, name); err != nil {
		return err
	}
	remove = false
	return nil
}

func validateMarkdownName(name string) error {
	if err := kbdoc.ValidateMarkdownFile(kbdoc.MarkdownFile{Name: name, Content: []byte("x")}); err != nil {
		return err
	}
	if strings.ContainsAny(name, ":\x00") || !filepath.IsLocal(filepath.FromSlash(name)) {
		return &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "name", Message: "host paths are not allowed"}
	}
	return nil
}

func markdownContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func markdownConflict(field, message string) error {
	return &kbdoc.Error{Code: kbdoc.CodeConflict, Field: field, Message: message}
}

func markdownLimit(message string) error {
	return &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "files", Message: message}
}
