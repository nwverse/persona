package convtags

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

const BookKey = "assistant.conversation_tags"

// Records is the stored book, keyed by conversation ID. A published record is immutable; edits replace it.
type Records map[string]*record

type record struct {
	MachineID string    `json:"machine_id"`
	Tags      []string  `json:"tags"`
	At        time.Time `json:"at"`
	By        string    `json:"by"`
}

func (r *record) tags() []string {
	if r == nil {
		return nil
	}
	return r.Tags
}

func (rs Records) put(machine, id string, tags []string, by string) {
	if len(tags) == 0 {
		delete(rs, id)
		return
	}
	rs[id] = &record{MachineID: machine, Tags: slices.Clone(tags), At: time.Now().UTC(), By: by}
}

// Book is the local last-published copy. A nil map is cold; a loaded empty book is non-nil.
type Book struct {
	mu      sync.Mutex
	records Records
}

// Cached snapshots the current records without loading the book. Writers never mutate a record in a snapshot.
func (b *Book) Cached() (Records, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.records), b.records != nil
}

// Records snapshots the current map, loading it only on a cold read. A failed read leaves it cold.
func (b *Book) Records(ctx context.Context, h platform.Base) (Records, bool) {
	if records, ok := b.Cached(); ok {
		return records, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.loadLocked(ctx, h.Store()); err != nil {
		h.Logf("load conversation tags: %v", err)
		return nil, false
	}
	return maps.Clone(b.records), true
}

func (b *Book) loadLocked(ctx context.Context, st platform.Store) error {
	if b.records != nil {
		return nil
	}
	records, err := readBook(ctx, st)
	if err == nil {
		b.records = records
	}
	return err
}

func readBook(ctx context.Context, st platform.Store) (Records, error) {
	var rows Records
	if st != nil {
		if _, err := st.Setting(ctx, BookKey, &rows); err != nil {
			return nil, err
		}
	}
	if rows == nil {
		rows = Records{}
	}
	return rows, nil
}
