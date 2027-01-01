package assistant

import (
	"context"
	"sync"
)

// ExternalStarts holds only pending sends. Stop cancels the current generation before waiting for the typing lock;
// sends registered afterwards are a new user operation and are not canceled by an older Stop or deferred cleanup.
type ExternalStarts struct {
	mu      sync.Mutex
	pending map[string]map[*ExternalStartup]struct{}
}

// ExternalStartup is one initialization that may still launch and kill an external adapter.
type ExternalStartup struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	// kill ends the adapter this startup launched while it has not detached yet (nil: none launched).
	kill func()
	// detached is the atomic handoff from initialization to a live conversation. Cancellation after that handoff must
	// not kill a process simply because the RPC that started it ended.
	detached bool
}

type externalStartupKey struct{}

// BeginExternalStart registers one pending initialization on this connection generation.
func (o *Owner) BeginExternalStart(ctx context.Context, id string) (context.Context, func()) {
	return o.external.Begin(ctx, id)
}

// ExternalStartPending says id has an initialization whose cancellation belongs to this send generation.
func (o *Owner) ExternalStartPending(id string) bool { return o.external.Has(id) }

// CancelExternalStarts ends every pending initialization of id; later registrations remain independent.
func (o *Owner) CancelExternalStarts(id string) { o.external.Cancel(id) }

// Begin registers one pending initialization and returns its cancellation and cleanup.
func (r *ExternalStarts) Begin(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s := &ExternalStartup{ctx: ctx, cancel: cancel}
	r.mu.Lock()
	if r.pending == nil {
		r.pending = map[string]map[*ExternalStartup]struct{}{}
	}
	if r.pending[id] == nil {
		r.pending[id] = map[*ExternalStartup]struct{}{}
	}
	r.pending[id][s] = struct{}{}
	r.mu.Unlock()
	watch := context.AfterFunc(ctx, s.killPending)
	return context.WithValue(ctx, externalStartupKey{}, s), func() {
		r.mu.Lock()
		delete(r.pending[id], s)
		if len(r.pending[id]) == 0 {
			delete(r.pending, id)
		}
		r.mu.Unlock()
		cancel()
		s.killPending()
		watch()
	}
}

// Has says id still has an initialization whose cancellation belongs to the current send generation.
func (r *ExternalStarts) Has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending[id]) > 0
}

// Cancel ends every pending initialization of id; one registered afterwards is a new operation.
func (r *ExternalStarts) Cancel(id string) {
	r.mu.Lock()
	pending := make([]*ExternalStartup, 0, len(r.pending[id]))
	for s := range r.pending[id] {
		pending = append(pending, s)
	}
	r.mu.Unlock()
	for _, s := range pending {
		s.cancel()
	}
}

// ExternalStartupOf returns the startup carried by ctx, or nil for another launcher.
func ExternalStartupOf(ctx context.Context) *ExternalStartup {
	s, _ := ctx.Value(externalStartupKey{}).(*ExternalStartup)
	return s
}

// Launched has a cancellation kill what was started: a later one, or one that came while it started.
func (s *ExternalStartup) Launched(kill func()) {
	s.mu.Lock()
	s.kill = kill
	s.mu.Unlock()
	if s.ctx.Err() != nil {
		s.killPending()
	}
}

func (s *ExternalStartup) killPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detached || s.kill == nil {
		return
	}
	s.kill()
	s.kill = nil
}

// Detach hands a successfully started conversation to its live process. A canceled initialization cannot detach.
func (s *ExternalStartup) Detach() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.detached, s.kill = true, nil
	return nil
}
