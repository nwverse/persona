package records

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const historyLimit = 256

// BriefStore is what the briefs keep in the database; a store without it keeps them in memory only.
type BriefStore interface {
	ListTaskBriefs(ctx context.Context) ([]db.TaskBriefRow, []db.TaskBriefTodoRow, error)
	CreateTaskBrief(ctx context.Context, r db.TaskBriefRow) (bool, error)
	PutTaskBriefState(ctx context.Context, id string, state json.RawMessage, at time.Time) (bool, error)
	LinkTaskBriefTodo(ctx context.Context, l db.TaskBriefTodoRow) (bool, error)
	UnlinkTaskBriefTodo(ctx context.Context, todoID string) error
}

var _ BriefStore = (*db.DB)(nil)

type briefReader interface {
	TaskBriefWindow(context.Context, time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error)
	TaskBriefsByID(context.Context, []string) ([]db.TaskBriefRow, error)
}

// BriefHistory indexes cold briefs for lists and access checks. Details are read
// on demand. The book lock protects decoded values, including after a writer
// promotes a value into the live book. The cache lock protects membership only.
type BriefHistory[T any] struct {
	headers map[string]db.TaskBriefHeader
	reader  briefReader
	decode  func(db.TaskBriefRow) *T

	mu    sync.Mutex
	cache map[string]*T
	fifo  []string
	next  int
}

// LoadBriefs retains the original full read for stores without window support.
func LoadBriefs[T any](ctx context.Context, store BriefStore, decode func(db.TaskBriefRow) *T) (map[string]*T, *BriefHistory[T], []db.TaskBriefTodoRow, error) {
	var rows []db.TaskBriefRow
	var links []db.TaskBriefTodoRow
	var err error
	var h *BriefHistory[T]
	if reader, ok := store.(briefReader); ok {
		h = &BriefHistory[T]{reader: reader, decode: decode, cache: make(map[string]*T)}
		rows, h.headers, links, err = reader.TaskBriefWindow(ctx, time.Now().Add(-7*24*time.Hour))
	} else {
		rows, links, err = store.ListTaskBriefs(ctx)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	hot := make(map[string]*T, len(rows))
	for _, r := range rows {
		if v := decode(r); v != nil {
			hot[r.ID] = v
		}
	}
	return hot, h, links, nil
}

// Header returns the startup projection. A live book entry always takes precedence.
func (h *BriefHistory[T]) Header(id string) (db.TaskBriefHeader, bool) {
	if h == nil {
		return db.TaskBriefHeader{}, false
	}
	head, ok := h.headers[id]
	return head, ok
}

// ReadLocked temporarily releases the book lock during I/O. A write that
// promoted the brief in the meantime wins, even if the read failed.
func (h *BriefHistory[T]) ReadLocked(ctx context.Context, mu *sync.Mutex, hot map[string]*T, id string) (*T, error) {
	if v := hot[id]; v != nil {
		return v, nil
	}
	if _, ok := h.Header(id); !ok {
		return nil, nil
	}
	h.mu.Lock()
	cached := h.cache[id]
	h.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	mu.Unlock()
	got, err := h.read(ctx, []string{id})
	mu.Lock()
	if v := hot[id]; v != nil {
		return v, nil
	}
	return got[id], err
}

// Batch fetches only selected cold briefs, in one query for a full list. The
// result belongs to this read and does not grow the resident cache past its cap.
func (h *BriefHistory[T]) Batch(ctx context.Context, links map[string]string, selected map[string]bool) (map[string]*T, error) {
	if h == nil || len(h.headers) == 0 {
		return nil, nil
	}
	var ids []string
	seen := map[string]bool{}
	for todo, id := range links {
		if selected != nil {
			if _, ok := selected[todo]; !ok {
				continue
			}
		}
		if _, ok := h.headers[id]; ok && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	return h.read(ctx, ids)
}

func (h *BriefHistory[T]) read(ctx context.Context, ids []string) (map[string]*T, error) {
	out := make(map[string]*T, len(ids))
	h.mu.Lock()
	var missing []string
	for _, id := range ids {
		if v := h.cache[id]; v != nil {
			out[id] = v
		} else {
			missing = append(missing, id)
		}
	}
	h.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := h.reader.TaskBriefsByID(ctx, missing)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if v := h.decode(r); v != nil {
			out[r.ID] = v
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range missing {
		if v := h.cache[id]; v != nil {
			out[id] = v
			continue
		}
		if out[id] == nil {
			return nil, fmt.Errorf("cannot load task brief %q", id)
		}
		if len(h.fifo) < historyLimit {
			h.fifo = append(h.fifo, id)
		} else {
			delete(h.cache, h.fifo[h.next])
			h.fifo[h.next] = id
			h.next = (h.next + 1) % historyLimit
		}
		h.cache[id] = out[id]
	}
	return out, nil
}
