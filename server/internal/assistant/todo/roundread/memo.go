// Package roundread memoizes immutable display reads within one projection round. A round is request- or build-scoped;
// values must never be reused across a write/CAS boundary or handed to dispatch.
//
//persona:layer library
package roundread

import (
	"context"
	"sync"
)

type state struct {
	mu    sync.Mutex
	slots map[string]*slot
}

type slot struct {
	once  sync.Once
	value any
	err   error
}

type key struct{}

// With installs an empty round memo. A context that already carries one is unchanged, so nested projections share it.
func With(ctx context.Context) context.Context {
	if ctx.Value(key{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, &state{slots: map[string]*slot{}})
}

// Keep puts into this round a value read for name beforehand, in a batch with others, so Do answers it without a fetch.
// A name this round has read or kept already stays as it is; without With there is no round and nothing is kept.
func Keep[T any](ctx context.Context, name string, value T) {
	st, ok := ctx.Value(key{}).(*state)
	if !ok {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.slots[name] == nil {
		sl := &slot{value: value}
		sl.once.Do(func() {})
		st.slots[name] = sl
	}
}

// Has reports whether this round has read or kept name, or is reading it.
func Has(ctx context.Context, name string) bool {
	st, ok := ctx.Value(key{}).(*state)
	if !ok {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.slots[name] != nil
}

// Do runs fetch once for name in this round and shares its value and error with every caller. Without With it simply
// calls fetch, which keeps background and test contexts safe. Concurrent first callers share one fetch.
func Do[T any](ctx context.Context, name string, fetch func() (T, error)) (T, error) {
	st, ok := ctx.Value(key{}).(*state)
	if !ok {
		return fetch()
	}
	st.mu.Lock()
	sl := st.slots[name]
	if sl == nil {
		sl = &slot{}
		st.slots[name] = sl
	}
	st.mu.Unlock()
	sl.once.Do(func() { sl.value, sl.err = fetch() })
	value, _ := sl.value.(T)
	return value, sl.err
}
