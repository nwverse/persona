package registry

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	DevicesWarmKey   = "hub.devices_warm"
	DevicesWarmGrace = 30 * time.Second
	DevicesWarmStale = 2 * time.Minute
)

// WarmState is the exact persisted hand-over shape.
type WarmState = warmState

type warmState struct {
	Machines    map[string]WarmMachine        `json:"machines"`
	Engines     map[string]string             `json:"engines,omitempty"`
	EngineHosts map[string]proto.EngineChoice `json:"engine_hosts,omitempty"`
	SavedAt     time.Time                     `json:"saved_at"`
	Spaces      *sessioncache.SpaceBook       `json:"spaces,omitempty"`
}

// WarmMachine is one machine's last reported runtime snapshot.
type WarmMachine = warmMachine

type warmMachine struct {
	Info       proto.NodeInfo  `json:"info"`
	Sessions   []proto.Session `json:"sessions"`
	Archived   []proto.Session `json:"archived,omitempty"`
	ArchivedBy string          `json:"archived_by,omitempty"`
	Until      time.Time       `json:"until,omitzero"`
}

// WarmMachineView is the runtime part of one machine, read by hub under Machine.mu.
type WarmMachineView = warmMachineView

type warmMachineView struct {
	ID          string
	Managed     bool
	Shown       bool
	Engine      string
	EngineHosts *proto.EngineChoice
	Row         WarmMachine
}

// WarmHost is the narrow runtime/persistence boundary for warm hand-over.
type WarmHost[M any] interface {
	MachineID(m M) string
	EntryStore() SettingsStore
	WarmSpaces() *sessioncache.SpaceBook
	WarmMachineView(m M, savedAt time.Time) WarmMachineView
	EndWarmMachine(m M) bool
	BroadcastMachines()
	SessionsChanged(m M)
	Logf(format string, args ...any)
}

// SettingsStore is the hub setting persistence used by registry workflows.
type SettingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// SaveDevicesWarm persists the same keys and values as the former hub writer.
func (s *service[M, C]) SaveDevicesWarm(ctx context.Context) {
	h := s.host.(WarmHost[M])
	store := h.EntryStore()
	if store == nil {
		return
	}
	saved := WarmState{Machines: map[string]WarmMachine{}, Engines: map[string]string{},
		EngineHosts: map[string]proto.EngineChoice{}, SavedAt: time.Now(), Spaces: h.WarmSpaces()}
	for _, m := range s.MachinesNow() {
		if s.KnownEntry(h.MachineID(m)) == nil {
			continue
		}
		v := h.WarmMachineView(m, saved.SavedAt)
		if !v.Managed {
			continue
		}
		if v.Engine != "" {
			saved.Engines[v.ID] = v.Engine
		}
		if v.EngineHosts != nil {
			saved.EngineHosts[v.ID] = *v.EngineHosts
		}
		if v.Shown {
			saved.Machines[v.ID] = v.Row
		}
	}
	if err := store.PutSetting(ctx, DevicesWarmKey, saved); err != nil {
		h.Logf("warm start: hand over the machines: %v", err)
	}
}

// DevicesWarmEnded ends the grace display for machines no manager reported.
func (s *service[M, C]) DevicesWarmEnded() {
	h := s.host.(WarmHost[M])
	changed := false
	for _, m := range s.MachinesNow() {
		if h.EndWarmMachine(m) {
			changed = true
		}
	}
	if changed {
		h.BroadcastMachines()
		for _, m := range s.MachinesNow() {
			h.SessionsChanged(m)
		}
	}
}
