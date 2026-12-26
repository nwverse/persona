// Package memoryengine coordinates extension memory reads, retention and archive purges.
//
//persona:layer library
package memoryengine

import (
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Runtime identities are pointers. Replacing a process must invalidate its cached capabilities.
type Runtime interface {
	MemoryProcess() *host.Proc
	MemoryEpoch() *uint64
	MemoryState() *RuntimeState
}

type RuntimeState struct {
	warned atomic.Bool
	legacy atomic.Pointer[uint64]
}

// Service connects a persistent tracker to the live registry and runtime lookup.
// RuntimeAt must return nil for missing installations, never a typed nil.
type Service struct {
	Tracker   *Tracker
	Registry  *extension.Registry
	RuntimeAt func(string) Runtime
	Logf      func(string, ...any)
	Notify    func()
	IsMember  func() bool
	Store     any
}

func (s *Service) get(id string) Runtime {
	if s.Registry != nil {
		id = s.Registry.CanonicalID(id)
	}
	return s.RuntimeAt(id)
}

var extensionIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
