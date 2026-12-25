package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// KBProjectCacheEntry is one project's resolved metadata plus the list observation it came from. It is
// performance data only: Projects remains the authoritative exit-project list and is what state snapshots hash.
type KBProjectCacheEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"`
	Dirs          []string `json:"dirs,omitempty"`
	MergedInto    string   `json:"merged_into,omitempty"`
	ListUpdatedAt string   `json:"list_updated_at,omitempty"`
	FetchedAt     string   `json:"fetched_at,omitempty"`
}

// KBProjectsCache is the persistent incremental project resolution cache. FullReconciledAt is the last complete
// refresh: until it ages out, an unchanged list row needs no entity Get.
type KBProjectsCache struct {
	FullReconciledAt string                `json:"full_reconciled_at,omitempty"`
	Entries          []KBProjectCacheEntry `json:"entries,omitempty"`
}

// KBProjectsFile is ledger/kb-projects.json. The split store owns Projects; Cache is maintained by the source
// refresh path and preserved across ordinary state saves.
type KBProjectsFile struct {
	Projects []entry.KBProject `json:"projects"`
	Cache    *KBProjectsCache  `json:"cache,omitempty"`
}

// LoadKBProjectsFile reads the project ledger file. A missing or empty file is an empty value.
func LoadKBProjectsFile(dir string) (*KBProjectsFile, error) {
	f := &KBProjectsFile{}
	if dir == "" {
		return f, nil
	}
	b, err := os.ReadFile(splitPath(dir, LedgerKBProjectsFile))
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(b, f); err != nil {
		// A truncated or corrupt ledger (crash mid-append, lost file) is treated
		// as empty and rebuilt from the knowledge base on the next refresh;
		// atomic replacement makes a torn file the only expected corruption.
		return &KBProjectsFile{}, nil
	}
	return f, nil
}

// KBProjectsCoalesceWindow bounds how long consecutive out-of-band project
// cache updates wait before a single atomic replacement. The payload is
// rebuildable metadata, and graceful shutdown flushes immediately.
const KBProjectsCoalesceWindow = 30 * time.Second

// UpdateKBProjectsFile updates only the performance cache in the project ledger. The authoritative Projects slice is
// always preserved: source refreshes that do not hold the store lock must never change it. It writes neither
// state.json nor the authoritative project list, and synchronizes the split manifest's hash row after the write.
//
// Identical canonical content short-circuits before any atomic replacement. When a coalescing window is enabled the
// changed payload is marked dirty and flushed after the bounded window (or synchronously by FlushKBProjectsFile /
// Close); otherwise it is written immediately. Callers must hold no store lock; saveMu serializes the write.
func (s *Store) UpdateKBProjectsFile(_ []entry.KBProject, cache *KBProjectsCache) (bool, error) {
	if s == nil || s.Dir == "" || cache == nil {
		return false, nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.txnActive.Load() {
		return false, ErrTxnActive
	}
	b, n, err := s.encodeKBProjectsUpdateLocked(cache)
	if err != nil || b == nil {
		return false, err
	}

	s.kbMu.Lock()
	window := s.kbWindow
	if window <= 0 {
		s.kbMu.Unlock()
		if err := s.commitKBProjectsWriteLocked(b, n); err != nil {
			return true, err
		}
		return true, nil
	}
	// Coalesce consecutive refreshes inside the bounded window onto the newest
	// canonical payload; one timer flushes the latest state.
	s.kbDirty = true
	s.kbPending = append([]byte(nil), b...)
	s.kbPendingN = n
	s.kbLastCanonical = append([]byte(nil), b...)
	if s.kbTimer == nil {
		s.kbTimer = time.AfterFunc(window, func() {
			_ = s.FlushKBProjectsFile()
		})
	}
	s.kbMu.Unlock()
	return true, nil
}

// EnableKBProjectsCoalescing sets the bounded merge window for out-of-band
// project-cache writes. A non-positive window restores immediate writes.
func (s *Store) EnableKBProjectsCoalescing(window time.Duration) {
	if s == nil {
		return
	}
	s.kbMu.Lock()
	defer s.kbMu.Unlock()
	s.kbWindow = window
}

// KBProjectsWriteCount reports the number of actual atomic ledger replacements
// since the store opened (test and observability hook).
func (s *Store) KBProjectsWriteCount() int64 {
	if s == nil {
		return 0
	}
	return s.kbWrites.Load()
}

// FlushKBProjectsFile synchronously writes any coalesced pending project cache
// payload and its manifest row. It is safe to call with nothing pending.
func (s *Store) FlushKBProjectsFile() error {
	if s == nil {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	return s.flushKBProjectsLocked()
}

func (s *Store) flushKBProjectsLocked() error {
	s.kbMu.Lock()
	if !s.kbDirty || len(s.kbPending) == 0 {
		s.kbDirty = false
		s.kbPending = nil
		if s.kbTimer != nil {
			s.kbTimer.Stop()
			s.kbTimer = nil
		}
		s.kbMu.Unlock()
		return nil
	}
	b := append([]byte(nil), s.kbPending...)
	n := s.kbPendingN
	s.kbDirty = false
	s.kbPending = nil
	if s.kbTimer != nil {
		s.kbTimer.Stop()
		s.kbTimer = nil
	}
	s.kbMu.Unlock()
	return s.commitKBProjectsWriteLocked(b, n)
}

// encodeKBProjectsUpdateLocked merges cache into the latest ledger content and
// returns canonical bytes only when they differ from the last persisted or
// pending content. The caller holds saveMu.
func (s *Store) encodeKBProjectsUpdateLocked(cache *KBProjectsCache) ([]byte, int, error) {
	path := splitPath(s.Dir, LedgerKBProjectsFile)
	f := &KBProjectsFile{}
	var raw []byte

	s.kbMu.Lock()
	pending := s.kbPending
	lastCanonical := s.kbLastCanonical
	s.kbMu.Unlock()

	if len(pending) > 0 {
		raw = pending
	} else {
		bytesOnDisk, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, 0, err
		}
		raw = bytesOnDisk
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, f); err != nil {
			// Atomic replacement makes a torn file unlikely; a malformed one is
			// rebuilt from the authoritative projects/cache refresh.
			f = &KBProjectsFile{}
		}
	}
	if cache != nil {
		f.Cache = cache
	}
	b, err := encodeJSONValue(f)
	if err != nil {
		return nil, 0, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(lastCanonical) > 0 && bytes.Equal(bytes.TrimSpace(lastCanonical), bytes.TrimSpace(b)) {
		return nil, len(f.Projects), nil
	}
	if len(lastCanonical) == 0 && bytes.Equal(trimmed, bytes.TrimSpace(b)) {
		s.kbMu.Lock()
		s.kbLastCanonical = append([]byte(nil), b...)
		s.kbMu.Unlock()
		return nil, len(f.Projects), nil
	}
	return b, len(f.Projects), nil
}

// commitKBProjectsWriteLocked atomically replaces the project ledger and
// synchronizes its split-manifest row. The caller holds saveMu.
func (s *Store) commitKBProjectsWriteLocked(b []byte, records int) error {
	path := splitPath(s.Dir, LedgerKBProjectsFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(path, b); err != nil {
		return err
	}
	s.kbWrites.Add(1)
	s.kbMu.Lock()
	s.kbLastCanonical = append([]byte(nil), b...)
	s.kbMu.Unlock()

	if s.split == nil {
		return nil
	}
	rt := s.split
	sum := splitSHA256Hex(b)
	row := SplitFile{Bytes: int64(len(b)), Records: records, SHA256: sum}
	if rt.sums == nil {
		rt.sums = map[string]string{}
	}
	if rt.sizes == nil {
		rt.sizes = map[string]int64{}
	}
	if rt.files == nil {
		rt.files = map[string]SplitFile{}
	}
	rt.sums[LedgerKBProjectsFile] = sum
	rt.sizes[LedgerKBProjectsFile] = int64(len(b))
	rt.files[LedgerKBProjectsFile] = row
	if rt.man != nil {
		if err := rt.writeManifestLedgerRowUpdate(s.nowTime(), rt.man.Seq, LedgerKBProjectsFile, row); err != nil {
			return err
		}
	}
	return nil
}

// RebuildKBProjectsFile rewrites the project ledger from authoritative project
// data (typically re-fetched from the knowledge base after the file is missing
// or unusable). It is idempotent: identical content performs no replacement.
// The caller must hold no store lock; saveMu is acquired internally.
func (s *Store) RebuildKBProjectsFile(projects []entry.KBProject, cache *KBProjectsCache) (bool, error) {
	if s == nil || s.Dir == "" {
		return false, nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.txnActive.Load() {
		return false, ErrTxnActive
	}
	f := &KBProjectsFile{Projects: projects, Cache: cache}
	if cache == nil {
		// Recovery of the authoritative list must not discard a cache that a
		// concurrent refresh just rebuilt.
		if old, err := LoadKBProjectsFile(s.Dir); err == nil && old != nil {
			f.Cache = old.Cache
		}
	}
	b, err := encodeJSONValue(f)
	if err != nil {
		return false, err
	}
	path := splitPath(s.Dir, LedgerKBProjectsFile)
	raw, rerr := os.ReadFile(path)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return false, rerr
	}
	if bytes.Equal(bytes.TrimSpace(raw), b) {
		s.kbMu.Lock()
		s.kbLastCanonical = append([]byte(nil), b...)
		s.kbMu.Unlock()
		return false, nil
	}
	// Discard any coalesced cache-only payload: the rebuild is authoritative.
	s.kbMu.Lock()
	s.kbDirty = false
	s.kbPending = nil
	if s.kbTimer != nil {
		s.kbTimer.Stop()
		s.kbTimer = nil
	}
	s.kbMu.Unlock()
	if err := s.commitKBProjectsWriteLocked(b, len(projects)); err != nil {
		return true, err
	}
	return true, nil
}

// StageKBProjectsCache hands the daily pass's cache update to the Stage 5 ledger write. The cache is consumed once by
// writeSidecars; BeginTxn, AbortTxn and reload discard a value that cannot commit.
func (s *Store) StageKBProjectsCache(cache *KBProjectsCache) {
	if s == nil || cache == nil {
		return
	}
	cp := cloneKBProjectsCache(cache)
	s.saveMu.Lock()
	s.stagedKBCache = cp
	s.saveMu.Unlock()
}

func cloneKBProjectsCache(cache *KBProjectsCache) *KBProjectsCache {
	if cache == nil {
		return nil
	}
	cp := &KBProjectsCache{FullReconciledAt: cache.FullReconciledAt,
		Entries: make([]KBProjectCacheEntry, len(cache.Entries))}
	for i, ce := range cache.Entries {
		ce.Aliases = append([]string(nil), ce.Aliases...)
		ce.Dirs = append([]string(nil), ce.Dirs...)
		cp.Entries[i] = ce
	}
	return cp
}

// preserveKBProjectsCacheOnSave keeps the separately maintained cache when a state save rewrites Projects.
// Cache data never participates in state fingerprints or rehydration equality.
func preserveKBProjectsCacheOnSave(dir string, b []byte) []byte {
	old, err := LoadKBProjectsFile(dir)
	if err != nil || old == nil || old.Cache == nil {
		return b
	}
	return mergeKBProjectsCache(b, old.Cache)
}

func mergeKBProjectsCache(b []byte, cache *KBProjectsCache) []byte {
	if cache == nil {
		return b
	}
	var f KBProjectsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return b
	}
	f.Cache = cache
	nb, err := encodeJSONValue(&f)
	if err != nil {
		return b
	}
	return nb
}
