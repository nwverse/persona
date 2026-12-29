package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

// QueueRecovery belongs to one live Codex connection. Refreshes can race
// queue notifications, so use a fresh list under the same lock as cleanup.
type QueueRecovery struct {
	action sync.Mutex
	mu     sync.Mutex
	moves  []*QueueMove
}

// Begin serializes background repair with edits and steering. The session
// write lock alone does not cover queue/changed notifications.
func (r *QueueRecovery) Begin() func() {
	r.action.Lock()
	return r.action.Unlock
}

func (r *QueueRecovery) Track(m *QueueMove) {
	if m == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moves = append(r.moves, m)
}

// Resolve only the original and its exact replacement. A failed old delete
// is retried by ID when both are present, never by deleting the new copy.
func (m *QueueMove) reconcile(ctx context.Context, call CodexQueueCallFunc, entries []CodexQueueEntry) bool {
	id := m.copyID
	if id == "" {
		for _, e := range entries {
			if e.ClientUserMessageID() != m.client {
				continue
			}
			if id != "" || e.ID() == "" || e.ID() == m.original {
				return false
			}
			id = e.ID()
		}
		if id == "" {
			return false
		}
		// No delete was ever issued for the original on this path.
		// If it was consumed before a late append, withdraw our copy too.
		m.withdrawCopy = true
		m.copyID = id
	}
	if !codexQueueHasID(entries, id) {
		return true
	}
	if !m.withdrawCopy && !codexQueueHasID(entries, m.original) {
		return true
	}
	if m.finishOriginal {
		id = m.original
	}
	_, err := deleteQueueEntry(ctx, call, m.thread, id)
	return err == nil
}

func (r *QueueRecovery) snapshot(ctx context.Context, call CodexQueueCallFunc, thread string) ([]string, []string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return nil, nil, "", err
	}
	if len(r.moves) > 0 {
		left := r.moves[:0]
		for _, m := range r.moves {
			if m.thread != thread || !m.reconcile(ctx, call, entries) {
				left = append(left, m)
			}
		}
		r.moves = left
		entries, err = ListCodexQueue(ctx, call, thread)
		if err != nil {
			return nil, nil, "", err
		}
	}
	return ListedCodexQueueTexts(entries), nil, CodexQueueRevision(thread, entries), nil
}

// QueueCall keeps the original JSON (including attachments) intact.
func QueueCall(call func(context.Context, string, any, any) error) CodexQueueCallFunc {
	return func(ctx context.Context, method string, raw json.RawMessage, out any) error {
		return call(ctx, method, raw, out)
	}
}

func RememberCodexQueue[R any](ctx context.Context, cache *codexqueue.WireCache[R], r *QueueRecovery, call CodexQueueCallFunc, thread string) {
	texts, _, revision, err := r.snapshot(ctx, call, thread)
	if err == nil {
		cache.RememberRevision(thread, texts, revision, time.Now())
	}
}

func RefreshCodexQueue[R any](cache *codexqueue.WireCache[R], remote R, thread string, read func(R) (*QueueRecovery, CodexQueueCallFunc), notify func()) {
	cache.RefreshRevision(thread, remote, func(remote R, thread string) ([]string, []string, string, error) {
		r, call := read(remote)
		defer r.Begin()()
		return r.snapshot(context.Background(), call, thread)
	}, func(R, []string) { notify() })
}
