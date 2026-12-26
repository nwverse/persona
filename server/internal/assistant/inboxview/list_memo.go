package inboxview

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ListMemo keeps each listed item's JSON bytes (full and chain=last lean) plus the latest complete
// ordered list (Current), all guarded by the caller's inbox lock. Encoding runs outside that lock;
// in-flight rows hold a monotonic token so any concurrent Forget, pointer replacement, or newer
// reservation prevents stale bytes from being backfilled.
type ListMemo[T any] struct {
	current Current
	kept    map[string]listedEntry[T]
	tok     uint64 // last token handed to an encoding in flight
	encoded int    // items encoded for a GET so far (tests)
}

type listedEntry[T any] struct {
	it   *T
	raw  []byte
	lean []byte
	tok  uint64
}

// ListBatch holds one GET's list rows prepared under the inbox lock and encoded after unlocking.
// It carries no reference to ListMemo so lock-free encoding cannot touch shared cache state.
type ListBatch[T any] struct {
	rows   []listRow[T]
	lean   bool
	misses int
}

type listRow[T any] struct {
	id   string // copied under the lock; a concurrent post can replace the item
	it   *T
	at   time.Time
	raw  []byte
	copy *T
	tok  uint64
}

// EncodedRow is one newly marshaled item ready to backfill into ListMemo under the inbox lock.
type EncodedRow[T any] struct {
	id   string
	it   *T
	raw  []byte
	lean []byte
	tok  uint64
}

// Forget drops the kept bytes for id and invalidates the ordered list cache. Called under the inbox lock.
func (m *ListMemo[T]) Forget(id string) {
	delete(m.kept, id)
	m.current.Invalidate(id)
}

// Sweep removes cached entries whose item pointer disappeared without an explicit Forget. Called under the inbox lock.
func (m *ListMemo[T]) Sweep(items map[string]*T) {
	if len(m.kept) <= len(items) {
		return
	}
	for id, e := range m.kept {
		if items[id] != e.it {
			delete(m.kept, id)
		}
	}
}

// VerifyKept checks every cached row against verify and forgets any entry whose live pointer changed.
// Called under the inbox lock in test verification mode before LookupList can serve a whole-list hit.
func (m *ListMemo[T]) VerifyKept(items map[string]*T, verify func(it *T, raw, lean []byte)) {
	if verify == nil {
		return
	}
	for id, e := range m.kept {
		if e.it != items[id] {
			m.Forget(id)
		} else if e.raw != nil {
			verify(e.it, e.raw, e.lean)
		}
	}
}

// Sources returns cached in-memory source presence when the ordered list is clean for count items.
func (m *ListMemo[T]) Sources(count int) (assistantwire.InboxStoredSources, bool) {
	return m.current.Sources(count)
}

// LookupList checks whether the complete ordered list cache can serve r directly. Called under the inbox lock.
func (m *ListMemo[T]) LookupList(r *Read, shape Shape, count int, cutoff time.Time, hints *Hints) ([][]byte, []string, bool) {
	return m.current.Lookup(r, shape, count, cutoff, hints)
}

// TakeEncoded returns the number of cache-miss items encoded since the last call and resets the counter (tests).
func (m *ListMemo[T]) TakeEncoded() int {
	n := m.encoded
	m.encoded = 0
	return n
}

// BeginBatch initializes the per-item byte map if needed and prepares a batch for one list read.
// Called under the inbox lock.
func (m *ListMemo[T]) BeginBatch(bookCap, rowCap int, lean bool) *ListBatch[T] {
	if m.kept == nil {
		m.kept = make(map[string]listedEntry[T], bookCap)
	}
	return &ListBatch[T]{
		rows: make([]listRow[T], 0, rowCap),
		lean: lean,
	}
}

// Reserve adds a cacheable row to batch under the inbox lock. Hits reuse kept bytes (running verifyHit
// when set); misses copy the item through listed and reserve an in-flight token in m.kept.
func (m *ListMemo[T]) Reserve(batch *ListBatch[T], id string, it *T, at time.Time, listed func(*T) T, verifyHit func(*T, []byte, []byte)) {
	if e := m.kept[id]; e.it == it && e.raw != nil {
		raw := e.raw
		if batch.lean {
			raw = e.lean
		}
		if verifyHit != nil {
			verifyHit(it, e.raw, e.lean)
		}
		batch.rows = append(batch.rows, listRow[T]{id: id, at: at, raw: raw})
		return
	}
	c := listed(it)
	m.tok++
	m.kept[id] = listedEntry[T]{it: it, tok: m.tok}
	batch.rows = append(batch.rows, listRow[T]{id: id, it: it, at: at, copy: &c, tok: m.tok})
	batch.misses++
}

// AddUncached adds a row whose listed form depends on another item (for example a linked duplicate)
// so it is marshaled outside the lock without populating the item-local memo.
func (b *ListBatch[T]) AddUncached(id string, at time.Time, listedCopy *T) {
	b.rows = append(b.rows, listRow[T]{id: id, at: at, copy: listedCopy})
}

// Misses returns the count of cache-miss rows reserved in this batch.
func (b *ListBatch[T]) Misses() int { return b.misses }

// NeedsCommit reports whether Commit must be called under the inbox lock after Encode succeeds.
func (b *ListBatch[T]) NeedsCommit(r *Read) bool { return b.misses > 0 || r != nil }

// Encode sorts rows newest-first, marshals any uncached or missed copies (both full and chain=last lean
// when makeLean returns non-nil), and splices single-edit reads. Called outside the inbox lock.
func (b *ListBatch[T]) Encode(withIDs bool, r *Read, hints *Hints, makeLean func(*T) *T) (ids []string, out [][]byte, encoded []EncodedRow[T], ok bool) {
	slices.SortFunc(b.rows, func(x, y listRow[T]) int { return CompareListRows(x.at, x.id, y.at, y.id) })
	out = make([][]byte, len(b.rows))
	if b.misses > 0 {
		encoded = make([]EncodedRow[T], 0, b.misses)
	}
	if withIDs {
		ids = make([]string, len(b.rows))
	}
	for i := range b.rows {
		row := &b.rows[i]
		if withIDs {
			ids[i] = row.id
		}
		if row.copy != nil {
			raw, err := json.Marshal(row.copy) // by pointer, matching []T element marshaling
			if err != nil {
				return nil, nil, nil, false
			}
			lean := raw
			if makeLean != nil {
				if l := makeLean(row.copy); l != nil {
					if lean, err = json.Marshal(l); err != nil {
						return nil, nil, nil, false
					}
				}
			}
			if row.tok != 0 {
				encoded = append(encoded, EncodedRow[T]{id: row.id, it: row.it, raw: raw, lean: lean, tok: row.tok})
			}
			row.raw = raw
			if b.lean {
				row.raw = lean
			}
		}
		out[i] = row.raw
	}
	ids, out = r.Splice(ids, out, hints)
	return ids, out, encoded, true
}

// Commit backfills newly encoded rows whose in-flight token and live pointer are still current,
// records miss encodings, and publishes the ordered list to Current. Called under the inbox lock.
func (m *ListMemo[T]) Commit(encoded []EncodedRow[T], misses int, r *Read, ids []string, out [][]byte, hints *Hints) {
	for _, row := range encoded {
		if e, ok := m.kept[row.id]; ok && e.it == row.it && e.raw == nil && e.tok == row.tok {
			m.kept[row.id] = listedEntry[T]{it: row.it, raw: row.raw, lean: row.lean}
		}
	}
	m.encoded += misses
	m.current.Publish(r, ids, out, hints)
}

// LeanChain trims a completed item's chain to its newest entry for chain=last responses (#4742).
// It returns ok=false when the item is open or has fewer than two chain entries, meaning the full
// and lean JSON bytes are identical.
func LeanChain[E any](done bool, chain []E) (trimmed []E, count int, ok bool) {
	if !done || len(chain) < 2 {
		return nil, 0, false
	}
	return chain[len(chain)-1:], len(chain), true
}

// VerifyListed checks both full and chain=last cached encodings against fresh marshaling of listed.
func VerifyListed[T any](v *Verification, id string, kept, keptLean []byte, listed T, makeLean func(*T) *T) {
	lean := &listed
	if makeLean != nil {
		if l := makeLean(&listed); l != nil {
			lean = l
		}
	}
	v.Check(id, kept, &listed)
	v.Check(id, keptLean, lean)
}
