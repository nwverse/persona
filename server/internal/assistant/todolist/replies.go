package todolist

import (
	"context"
	"sync"
)

const (
	// repliesMost and repliesBytes bound the answers kept: full notes/review lists can exceed 16 MiB; the byte budget
	// still bounds memory.
	repliesMost  = 8
	repliesBytes = MaxResponseBytes
)

// Replies is the last answers of a list, by query K (at most repliesMost of them and repliesBytes in all, the oldest
// going first), and the builds of them under way: a request for a query another request is building waits for that
// build (single flight), then reads what it kept. The zero value is ready. (Moved from the assistant's
// todo_list_cache.go, #38442.)
type Replies[K comparable] struct {
	mu      sync.Mutex
	entries map[K]*Reply
	order   []K
	size    int
	active  map[K]chan struct{}
	stats   CacheStats
}

// Begin waits for a build of key under way, then claims key's build: the answer kept for it (nil for none) and finish,
// which keeps the reply built (nil: keep none) and lets the next request in. Both are nil when ctx ended first.
func (cache *Replies[K]) Begin(ctx context.Context, key K) (*Reply, func(*Reply)) {
	for ctx.Err() == nil {
		cache.mu.Lock()
		if ready := cache.active[key]; ready != nil {
			cache.mu.Unlock()
			select {
			case <-ready:
			case <-ctx.Done():
			}
			continue
		}
		if cache.active == nil {
			cache.active = make(map[K]chan struct{})
		}
		ready := make(chan struct{})
		cache.active[key] = ready
		entry := cache.entries[key]
		cache.mu.Unlock()
		return entry, func(reply *Reply) {
			cache.mu.Lock()
			defer cache.mu.Unlock()
			if reply != entry {
				cache.replace(key, reply)
			}
			delete(cache.active, key)
			close(ready)
		}
	}
	return nil, nil
}

// Entry is the answer kept for key; nil for none.
func (cache *Replies[K]) Entry(key K) *Reply {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.entries[key]
}

// Stats are the cache's counters (Serve records into them).
func (cache *Replies[K]) Stats() *CacheStats { return &cache.stats }

func (cache *Replies[K]) replace(key K, reply *Reply) {
	if previous := cache.entries[key]; previous != nil {
		for index, item := range cache.order {
			if item == key {
				copy(cache.order[index:], cache.order[index+1:])
				cache.order = cache.order[:len(cache.order)-1]
				break
			}
		}
		cache.size -= previous.Size()
		delete(cache.entries, key)
	}
	if reply == nil {
		return
	}
	for len(cache.order) >= repliesMost || cache.size+reply.Size() > repliesBytes {
		oldest := cache.order[0]
		cache.order = cache.order[1:]
		cache.size -= cache.entries[oldest].Size()
		delete(cache.entries, oldest)
		cache.stats.Evict()
	}
	if cache.entries == nil {
		cache.entries = make(map[K]*Reply)
	}
	cache.entries[key] = reply
	cache.order = append(cache.order, key)
	cache.size += reply.Size()
}
