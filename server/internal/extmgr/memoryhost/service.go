// Package memoryhost coordinates memory providers, read leases, and archive writes.
//
//persona:layer application
package memoryhost

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// Runtime identifies a single installation process. Implementations must be
// comparable by identity. A missing runtime must be a nil interface.
type Runtime interface {
	MemoryProcess() *host.Proc
	MemoryEpoch() *uint64
	MemorySignals() *Signals
}

// Signals belong to the runtime, never to a replacement at the same ID.
type Signals struct {
	roster atomic.Pointer[rawRoster]
	raw    atomic.Pointer[map[string][]string]
	warned atomic.Bool
	legacy atomic.Pointer[uint64]
}

// Sources binds the shared tracker to the current extension registry.
type Sources struct {
	evidence     func(context.Context, map[string]string) (map[string][]string, func(string) bool)
	sameRevision func(*extension.Extension, *extension.Extension) bool
	tracker      *Tracker
	registry     *extension.Registry
	lookup       func(string) Runtime
	notify       func()
	logf         func(string, ...any)
}

func (ps *Sources) get(id string) Runtime {
	if ps.registry != nil {
		id = ps.registry.CanonicalID(id)
	}
	return ps.lookup(id)
}

// Service uses live accessors so startup and revocation are checked on the
// same side of the read fence as the provider call.
type Service struct {
	sources *Sources
	store   any
	member  func() bool
	started func() bool
	config  *Config
}

// NewSources connects the manager's live registry and process lookup to a
// tracker that is shared across calls and survives individual process restarts.
func NewSources(reg *extension.Registry, tracker *Tracker, lookup func(string) Runtime, same func(*extension.Extension, *extension.Extension) bool, notify func(), logf func(string, ...any)) *Sources {
	return &Sources{registry: reg, tracker: tracker, lookup: lookup, sameRevision: same, notify: notify, logf: logf}
}

func New(sources *Sources, store any, member, started func() bool, cfg *Config) *Service {
	return &Service{sources: sources, store: store, member: member, started: started, config: cfg}
}

// Callbacks belong to the manager across provider generations.
type Callbacks struct {
	memorySourcesChangedCb atomic.Pointer[func(context.Context)]
	conversationEvidence   atomic.Pointer[func(context.Context, map[string]string) (map[string][]string, func(string) bool)]
}

func (h *Callbacks) NotifyChanged(ctx context.Context) {
	if cb := h.memorySourcesChangedCb.Load(); cb != nil && *cb != nil {
		(*cb)(ctx)
	}
}

func (h *Callbacks) BindSources(sources *Sources) {
	if fn := h.conversationEvidence.Load(); sources != nil && fn != nil {
		sources.evidence = *fn
	}
}

// OnMemorySourcesChanged registers a non-blocking callback invoked whenever a running memory extension reports a
// live data mutation via the "memory.changed" event so downstream caches can refresh immediately without waiting
// for the periodic polling interval.
func (h *Callbacks) OnMemorySourcesChanged(fn func(context.Context)) {
	if fn == nil {
		h.memorySourcesChangedCb.Store(nil)
		return
	}
	h.memorySourcesChangedCb.Store(&fn)
}

func (h *Callbacks) BindConversationEvidence(fn func(context.Context, map[string]string) (map[string][]string, func(string) bool)) {
	h.conversationEvidence.Store(&fn)
}
