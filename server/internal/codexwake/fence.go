package codexwake

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// FenceTTL bounds a wake fence when the wait-cleared sync that removes it is lost. It covers the
// bounded wake recovery attempts and the wake turn that follows (#30468, #33849).
const FenceTTL = 10 * time.Minute

// FenceBaseGeneration reduces a resume generation to the bare wait generation the pause sync
// carries. It strips the "wake:" resume namespace and any ":retryN" recovery suffix.
func FenceBaseGeneration(generation string) string {
	generation = strings.TrimPrefix(generation, "wake:")
	if i := strings.LastIndex(generation, ":retry"); i >= 0 {
		suffix := generation[i+len(":retry"):]
		if suffix != "" && allDigits(suffix) {
			generation = generation[:i]
		}
	}
	return generation
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// FenceRecord is the durable wake fence record, shared with the wire contract and the Postgres
// adapter so this library declares no exported-field record of its own.
type FenceRecord = assistantwire.CodexWakeFence

// FenceStore is implemented by the Postgres store. A nil store selects memory for unit tests.
type FenceStore interface {
	PutCodexWakeFence(context.Context, FenceRecord) error
	GetCodexWakeFence(context.Context, string, string) (FenceRecord, bool, error)
	DeleteCodexWakeFence(context.Context, string, string) error
}

// AsFenceStore narrows the manager's generic store to the fence capability; nil/unsupported yields nil.
func AsFenceStore(v any) FenceStore { st, _ := v.(FenceStore); return st }

type fence struct {
	base    string
	expires time.Time
}

// FenceBook holds the active wake fences. The in-process map is the fast layer; when a FenceStore
// is supplied the fence is persisted in the codex_wake storage family, so a manager restart or hot
// deploy keeps it and the reconnect reconciliation cannot re-pause the wake work (#33849). The zero
// book is ready to use without a store.
type FenceBook struct {
	mu     sync.Mutex
	fences map[Key]fence
}

// Arm records a confirmed resume for one wake generation and persists the fence. A store error is
// returned after the in-process fence is armed, so the current process stays protected.
func (b *FenceBook) Arm(ctx context.Context, store FenceStore, k Key, generation string, now time.Time) error {
	base := FenceBaseGeneration(generation)
	if base == "" {
		return nil
	}
	expires := now.Add(FenceTTL)
	b.mu.Lock()
	if b.fences == nil {
		b.fences = map[Key]fence{}
	}
	b.fences[k] = fence{base: base, expires: expires}
	b.mu.Unlock()
	if store == nil {
		return nil
	}
	return store.PutCodexWakeFence(ctx, FenceRecord{
		Machine: string(k.Machine), Session: string(k.Session), Base: base, Expires: expires, Updated: now.UTC(),
	})
}

// Fenced reports whether a pause generation belongs to a just-resumed wake episode. An expired
// fence is removed and no longer blocks the pause. On an in-memory miss it consults the durable
// row so a restarted manager still honors a fence armed before the restart.
func (b *FenceBook) Fenced(ctx context.Context, store FenceStore, k Key, generation string, now time.Time) (bool, error) {
	b.mu.Lock()
	f, ok := b.fences[k]
	if ok {
		if now.After(f.expires) {
			delete(b.fences, k)
			ok = false
		} else if f.base == generation {
			b.mu.Unlock()
			return true, nil
		}
	}
	b.mu.Unlock()
	if store == nil {
		return false, nil
	}
	row, exists, err := store.GetCodexWakeFence(ctx, string(k.Machine), string(k.Session))
	if err != nil || !exists || row.Base == "" {
		return false, err
	}
	if row.Expires.IsZero() || now.After(row.Expires) || row.Base != generation {
		return false, nil
	}
	b.mu.Lock()
	if b.fences == nil {
		b.fences = map[Key]fence{}
	}
	b.fences[k] = fence{base: row.Base, expires: row.Expires}
	b.mu.Unlock()
	return true, nil
}

// Clear drops the fence once the task snapshot leaves the wait. It reports whether a fence was
// present in memory or in the durable row.
func (b *FenceBook) Clear(ctx context.Context, store FenceStore, k Key) (bool, error) {
	b.mu.Lock()
	_, inMemory := b.fences[k]
	delete(b.fences, k)
	b.mu.Unlock()
	if store == nil {
		return inMemory, nil
	}
	_, exists, err := store.GetCodexWakeFence(ctx, string(k.Machine), string(k.Session))
	if err != nil {
		return inMemory, err
	}
	if !exists {
		return inMemory, nil
	}
	if err := store.DeleteCodexWakeFence(ctx, string(k.Machine), string(k.Session)); err != nil {
		return inMemory, err
	}
	return true, nil
}
