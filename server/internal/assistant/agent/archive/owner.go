package archive

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/nativearchive"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Option configures direct construction-time collaborators on Owner.
type Option func(*Owner)

type collaborators struct {
	managerID       func() string
	workspaces      func() *managedworkspace.Component
	devices         func() ports.Devices
	physicalDevices func() ports.Devices
	agentDirs       func() any
}

// WithCollaborators wires independent Core collaborators and manager identity directly onto Owner without routing them
// through Host. Every collaborator fails closed without panicking when omitted or returning nil:
//   - managerID: manager identifier stamped on archived-list rows (nil returns "").
//   - workspaces: managed-workspace component for ReclaimOnArchiveAsync (nil or nil-returning skips reclaim).
//   - devices: manager connections to computers for direct node calls (nil or nil-returning returns ErrNoDevice).
//   - physicalDevices: physical device layer for native-archive session lookup (nil or nil-returning reports absent).
//   - agentDirs: read-only hidden-folder source for fleetinventory.WithoutBlockedBots (nil hides none).
func WithCollaborators(
	managerID func() string,
	workspaces func() *managedworkspace.Component,
	devices func() ports.Devices,
	physicalDevices func() ports.Devices,
	agentDirs func() any,
) Option {
	return func(o *Owner) {
		o.deps = collaborators{
			managerID:       managerID,
			workspaces:      workspaces,
			devices:         devices,
			physicalDevices: physicalDevices,
			agentDirs:       agentDirs,
		}
	}
}

// Owner serializes archive mutations per manager. The ledger gate precedes the publication lock. Neither is held
// across a node call or a task check. Its fields are private: packages outside archive can only read published
// snapshots or call the narrow operation methods below.
type Owner struct {
	once   sync.Once
	host   Host
	deps   collaborators
	ledger ledger
	native *nativearchive.Component
}

// Connect binds the manager's live dependencies once, including on a cold read before routes are registered. The
// interface is checked by the compiler, so a missing root method fails the build instead of panicking in a callback.
func (o *Owner) Connect(h Host, opts ...Option) *Owner {
	o.once.Do(func() {
		o.host = h
		for _, opt := range opts {
			if opt != nil {
				opt(o)
			}
		}
		o.native = nativearchive.New(nativeHost{o}, new(nativearchive.Book))
	})
	return o
}

func (o *Owner) managerID() string {
	if o.deps.managerID == nil {
		return ""
	}
	return o.deps.managerID()
}

func (o *Owner) reclaimOnArchiveAsync(ctx context.Context, machine, id, dir string) {
	if o.deps.workspaces == nil {
		return
	}
	if mw := o.deps.workspaces(); mw != nil {
		mw.ReclaimOnArchiveAsync(ctx, machine, id, dir)
	}
}

func (o *Owner) physicalSession(machine, id string) (proto.Session, bool) {
	if o.deps.physicalDevices == nil {
		return proto.Session{}, false
	}
	if phys := o.deps.physicalDevices(); phys != nil {
		return phys.Session(machine, id)
	}
	return proto.Session{}, false
}

func (o *Owner) nodeCall(ctx context.Context, machine, method string, params, out any) error {
	var devs ports.Devices
	if o.deps.devices != nil {
		devs = o.deps.devices()
	}
	if devs == nil {
		return assistantwire.ErrNoDevice
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if method == assistantwire.DeviceSessionModes && devicewire.ModeActorOf(ctx) == nil {
		ctx = devicewire.WithModeActor(ctx, devicewire.AssistantModeActor())
	}
	res, err := devs.CallNode(ctx, machine, method, raw)
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

func (o *Owner) agentDirs() any {
	if o.deps.agentDirs == nil {
		return nil
	}
	return o.deps.agentDirs()
}
