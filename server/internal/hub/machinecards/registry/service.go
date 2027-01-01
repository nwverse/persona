package registry

import (
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// Service owns the machine roster, manager report state and move locks.
type Service[M comparable, C comparable] = service[M, C]

type service[M comparable, C comparable] struct {
	host            Host[M, C]
	devices         deviceState[C]
	fleet           fleet[M]
	moves           moves
	machineAdd      sync.Mutex
	machineEventsMu sync.Mutex
}

// Host is the narrow communication/runtime adapter implemented by hub.
type Host[M any, C any] interface {
	CarrierManager() string
	InitialEntries() []Entry
	ConnectionManager(c C) string
	ConversationMachine(sid string) string
	MachinesWithSession(sid string) []M
	MachineID(m M) string
	HubIdentity() (id, name string)
	MachineLeaving(id string) bool
	MachineSnapshot(m M) proto.Machine
	MachineKind(m M) string
	MachineOwnerOrCarrier(m M) string
	WithMachineTrust(s *proto.Machine, kind string)
}

// New creates a single live roster for the lifetime of a hub.
func New[M comparable, C comparable](host Host[M, C]) *Service[M, C] {
	return &service[M, C]{host: host, fleet: fleet[M]{byID: map[string]M{}}}
}

// WithAddOrReuse serializes pairing add and existing-entry reuse. Link-switch
// exclusion inside this transaction must be non-blocking.
func (s *service[M, C]) WithAddOrReuse(fn func()) { s.withAdd(fn) }

// WithRename serializes reading and writing one whole machine entry.
func (s *service[M, C]) WithRename(fn func()) { s.withAdd(fn) }

func (s *service[M, C]) withAdd(fn func()) { s.machineAdd.Lock(); defer s.machineAdd.Unlock(); fn() }

// Fleet is the ordered roster and id index of one generation.
type fleet[M any] struct {
	mu       sync.Mutex
	machines []M
	byID     map[string]M
}

// Moves orders manager removal against moves to and from it.
type moves struct {
	managers sync.RWMutex
}

// WithManagerRemoval serializes exclusive manager removal against moves.
func (s *service[M, C]) WithManagerRemoval(fn func() error) error {
	s.moves.managers.Lock()
	defer s.moves.managers.Unlock()
	return fn()
}

// ManagerLinkReady reports the assistant's first-report readiness.
func (s *service[M, C]) ManagerLinkReady(owner string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.upOpen[owner] && !d.fresh[owner]
}

// WithSourceMove excludes manager removal while federation moves a source.
// Federation serializes moves of the same source within this interval.
func (s *service[M, C]) WithSourceMove(move func() (string, error)) (string, error) {
	s.moves.managers.RLock()
	defer s.moves.managers.RUnlock()
	return move()
}
