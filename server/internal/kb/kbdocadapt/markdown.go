package kbdocadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	root string
	mu   *sync.Mutex
}

var markdownLocks sync.Map // clean root -> *sync.Mutex, shared by every adapter instance in this process

type markdownState struct {
	Version     int                          `json:"version"`
	Revision    int64                        `json:"revision"`
	Mode        kbdoc.MarkdownMode           `json:"mode"`
	Writer      kbdoc.MarkdownWriter         `json:"writer"`
	Pending     bool                         `json:"pending,omitempty"`
	Files       map[string]markdownStateFile `json:"files,omitempty"`
	Candidates  map[string]markdownStateFile `json:"candidates,omitempty"`
	LastKey     string                       `json:"last_key,omitempty"`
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
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownFile{}, err
	}
	path := filepath.Join(a.root, name)
	if state != nil && (state.Mode == kbdoc.MarkdownManaged || state.Mode == kbdoc.MarkdownReadOnly) {
		path = filepath.Join(a.stateFilesDir(), filepath.FromSlash(name))
	}
	return readMarkdownFile(a.root, path, name)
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
	files, err := a.scanLegacy()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if !in.Online {
		if state == nil {
			state = &markdownState{Version: markdownStateVersion, Revision: current.Revision, Files: stateFiles(files)}
		}
		state.Mode = kbdoc.MarkdownPending
		state.Writer = kbdoc.MarkdownWriterNone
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
	if err := a.saveLegacy(files); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := a.publishCanonical(files); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	next := current.Revision + 1
	if next == 0 {
		next = 1
	}
	if state == nil {
		state = &markdownState{Version: markdownStateVersion}
	}
	state.Version = markdownStateVersion
	state.Revision = next
	state.Mode = kbdoc.MarkdownManaged
	state.Writer = in.Writer
	state.Pending = false
	state.Files = stateFilesAtRevision(files, next)
	state.Candidates = nil
	state.LastKey, state.LastReceipt = "", nil
	if err := a.saveState(state); err != nil {
		return kbdoc.MarkdownReceipt{}, err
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
	state, err := a.loadState()
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if state == nil || state.Mode != kbdoc.MarkdownManaged || state.Writer != kbdoc.MarkdownWriterBuiltin {
		return kbdoc.MarkdownReceipt{}, markdownConflict("writer", "managed Markdown writer is not active")
	}
	if c.BaseRevision != state.Revision {
		return kbdoc.MarkdownReceipt{}, markdownConflict("revision", "markdown revision is stale")
	}
	if c.IdempotencyKey != "" && c.IdempotencyKey == state.LastKey && state.LastReceipt != nil {
		return *state.LastReceipt, nil
	}
	current, err := a.snapshotWithState(state)
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if len(current.ExternalEdits) > 0 {
		return kbdoc.MarkdownReceipt{}, markdownConflict("owner_edit", "compatibility projection has an owner edit candidate")
	}

	oldFiles := stateFilesToMarkdown(a.root, state.Files, a.stateFilesDir())
	backup := filepath.Join(a.stateDir(), fmt.Sprintf("rollback-%d", state.Revision))
	if err := a.saveRollback(backup, oldFiles); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	nextFiles := cloneStateFiles(state.Files)
	for _, name := range c.Delete {
		delete(nextFiles, name)
	}
	nextRevision := state.Revision + 1
	for _, f := range c.Files {
		if err := a.writeManagedFile(f); err != nil {
			_ = a.rollbackCommit(backup, oldFiles, c.Files)
			return kbdoc.MarkdownReceipt{}, err
		}
		nextFiles[f.Name] = markdownStateFile{SHA256: kbdoc.MarkdownSHA256(f.Content), Revision: nextRevision, ModifiedAt: f.ModifiedAt.UTC()}
	}
	for _, name := range c.Delete {
		if err := a.removeManagedFile(name); err != nil {
			_ = a.rollbackCommit(backup, oldFiles, c.Files)
			return kbdoc.MarkdownReceipt{}, err
		}
	}
	state.Revision = nextRevision
	state.Files = nextFiles
	state.Candidates = nil
	state.LastKey = c.IdempotencyKey
	receipt := kbdoc.MarkdownReceipt{Revision: nextRevision, Mode: state.Mode, Writer: state.Writer, Changed: len(c.Files) > 0 || len(c.Delete) > 0}
	state.LastReceipt = &receipt
	if err := a.saveState(state); err != nil {
		_ = a.rollbackCommit(backup, oldFiles, c.Files)
		return kbdoc.MarkdownReceipt{}, err
	}
	return receipt, nil
}

// Handoff changes the active writer under CAS. Moving to none keeps all
// projections and puts the collection into read-only mode.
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
	if h.To == kbdoc.MarkdownWriterBuiltin && state.Mode != kbdoc.MarkdownManaged {
		return kbdoc.MarkdownReceipt{}, markdownConflict("mode", "builtin writer requires managed mode")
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
	state.LastKey, state.LastReceipt = "", nil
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

// Rollback restores the exact pre-migration source tree and removes the active
// state marker. Canonical managed files remain under the hidden directory so a
// later re-import can be audited or retried without data loss.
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
	legacy, err := a.readTree(filepath.Join(a.stateDir(), markdownLegacyDir))
	if err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := a.replaceProjection(legacy, state.Files); err != nil {
		return kbdoc.MarkdownReceipt{}, err
	}
	if err := os.Remove(a.statePath()); err != nil && !os.IsNotExist(err) {
		return kbdoc.MarkdownReceipt{}, err
	}
	next := state.Revision + 1
	return kbdoc.MarkdownReceipt{Revision: next, Mode: kbdoc.MarkdownLegacy, Writer: kbdoc.MarkdownWriterLegacy, Changed: true, Files: legacy}, nil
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
	files := stateFilesToMarkdown(a.root, state.Files, a.stateFilesDir())
	snapshot := kbdoc.MarkdownSnapshot{Revision: state.Revision, Mode: state.Mode, Writer: state.Writer, Pending: state.Pending, Files: files}
	if state.Mode == kbdoc.MarkdownPending {
		legacy, err := a.scanLegacy()
		if err != nil {
			return kbdoc.MarkdownSnapshot{}, err
		}
		snapshot.Files = legacy
		return snapshot, nil
	}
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
	var files []kbdoc.MarkdownFile
	total := 0
	err := filepath.WalkDir(a.root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) && path == a.root {
				return fs.SkipAll
			}
			return walkErr
		}
		if path == a.stateDir() {
			return fs.SkipDir
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			return nil
		}
		if len(files) >= kbdoc.MaxMarkdownFiles {
			return markdownLimit("too many markdown files")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		name, err := filepath.Rel(a.root, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if err := validateMarkdownName(name); err != nil {
			return err
		}
		if info.Size() > kbdoc.MaxMarkdownFileBytes {
			return markdownLimit("markdown file exceeds the file limit")
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += len(content)
		if total > kbdoc.MaxMarkdownTotalBytes {
			return markdownLimit("markdown collection exceeds the aggregate limit")
		}
		files = append(files, kbdoc.MarkdownFile{Name: name, Content: content, SHA256: kbdoc.MarkdownSHA256(content), ModifiedAt: info.ModTime().UTC(), ReadOnly: info.Mode().Perm()&0o222 == 0})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func (a *MarkdownAdapter) writeManagedFile(f kbdoc.MarkdownFile) error {
	canonical := filepath.Join(a.stateFilesDir(), filepath.FromSlash(f.Name))
	if err := writeMarkdownAtomic(canonical, f.Content, 0o600); err != nil {
		return err
	}
	projection := filepath.Join(a.root, filepath.FromSlash(f.Name))
	if err := writeMarkdownAtomic(projection, f.Content, 0o444); err != nil {
		return err
	}
	return nil
}

func (a *MarkdownAdapter) removeManagedFile(name string) error {
	for _, path := range []string{filepath.Join(a.stateFilesDir(), filepath.FromSlash(name)), filepath.Join(a.root, filepath.FromSlash(name))} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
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

func (a *MarkdownAdapter) saveLegacy(files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		if err := writeMarkdownAtomic(filepath.Join(a.stateDir(), markdownLegacyDir, filepath.FromSlash(f.Name)), f.Content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) saveRollback(dir string, files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		if err := writeMarkdownAtomic(filepath.Join(dir, filepath.FromSlash(f.Name)), f.Content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) restoreRollback(dir string, files []kbdoc.MarkdownFile) error {
	for _, f := range files {
		content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Name)))
		if err != nil {
			return err
		}
		if err := a.writeManagedFile(kbdoc.MarkdownFile{Name: f.Name, Content: content}); err != nil {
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
		if err := writeMarkdownAtomic(filepath.Join(a.root, filepath.FromSlash(f.Name)), f.Content, 0o600); err != nil {
			return err
		}
	}
	for name := range managed {
		if want[name] {
			continue
		}
		if err := os.Remove(filepath.Join(a.root, filepath.FromSlash(name))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (a *MarkdownAdapter) readTree(root string) ([]kbdoc.MarkdownFile, error) {
	clone := NewMarkdownAdapter(root)
	return clone.scanLegacy()
}

func (a *MarkdownAdapter) loadState() (*markdownState, error) {
	b, err := os.ReadFile(a.statePath())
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
	if state.Version != markdownStateVersion || state.Files == nil {
		return nil, errors.New("markdown state has an unsupported version")
	}
	return &state, nil
}

func (a *MarkdownAdapter) saveState(state *markdownState) error {
	state.Version = markdownStateVersion
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writeMarkdownAtomic(a.statePath(), b, 0o600)
}

func (a *MarkdownAdapter) ensureRoot() error {
	if a.root == "" {
		return errors.New("markdown root is empty")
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

func stateFilesToMarkdown(root string, files map[string]markdownStateFile, canonical string) []kbdoc.MarkdownFile {
	out := make([]kbdoc.MarkdownFile, 0, len(files))
	for name, meta := range files {
		content, err := os.ReadFile(filepath.Join(canonical, filepath.FromSlash(name)))
		if err != nil {
			content, _ = os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		}
		out = append(out, kbdoc.MarkdownFile{Name: name, Content: content, SHA256: meta.SHA256, Revision: meta.Revision, ModifiedAt: meta.ModifiedAt, ReadOnly: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func readMarkdownFile(root, path, name string) (kbdoc.MarkdownFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return kbdoc.MarkdownFile{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "name", Message: "markdown file not found"}
		}
		return kbdoc.MarkdownFile{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > kbdoc.MaxMarkdownFileBytes {
		return kbdoc.MarkdownFile{}, markdownLimit("markdown file is not a bounded regular file")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return kbdoc.MarkdownFile{}, err
	}
	return kbdoc.MarkdownFile{Name: name, Content: content, SHA256: kbdoc.MarkdownSHA256(content), ModifiedAt: info.ModTime().UTC(), ReadOnly: info.Mode().Perm()&0o222 == 0}, nil
}

func writeMarkdownAtomic(path string, content []byte, mode os.FileMode) error {
	if len(content) > kbdoc.MaxMarkdownFileBytes {
		return markdownLimit("markdown file exceeds the file limit")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".markdown-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	remove := true
	defer func() {
		if remove {
			_ = os.Remove(tmpPath)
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
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	remove = false
	return nil
}

func validateMarkdownName(name string) error {
	if err := kbdoc.ValidateMarkdownFile(kbdoc.MarkdownFile{Name: name, Content: []byte("x")}); err != nil {
		return err
	}
	if strings.Contains(name, "\\") {
		return &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "name", Message: "host path separators are not allowed"}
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
