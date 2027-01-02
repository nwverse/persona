package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/autofresh"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
)

// AutoFreshPorts are the settings and direction questions the idle segment rotation asks of the root. The exported
// alias names an unexported constructor record, keeping the composition API explicit without adding an exported-field
// record to the domain ratchet.
type AutoFreshPorts = autoFreshPorts

type autoFreshPorts struct {
	Policy        func() segmentrotate.Policy
	Roles         func(ctx context.Context) autofresh.Roles
	Rotates       func(ctx context.Context, machine string, sid string) bool
	TargetMachine func(ctx context.Context, sid string) string
}

// NewAutoFresh constructs the idle rotation on the root's narrow ports and wired collaborators.
func NewAutoFresh(base platform.Base, p AutoFreshPorts, opts ...autofresh.Option) *autofresh.Component {
	requirePorts("NewAutoFresh",
		portCheck{"Base", base != nil},
		portCheck{"Policy", p.Policy != nil},
		portCheck{"Roles", p.Roles != nil},
		portCheck{"Rotates", p.Rotates != nil},
		portCheck{"TargetMachine", p.TargetMachine != nil},
	)
	return autofresh.New(autoFreshHost{Base: base, autoFreshPorts: p}, opts...)
}

type autoFreshHost struct {
	platform.Base
	autoFreshPorts
}

var _ autofresh.Host = autoFreshHost{}

func (h autoFreshHost) Policy() segmentrotate.Policy { return h.autoFreshPorts.Policy() }

func (h autoFreshHost) Roles(ctx context.Context) autofresh.Roles {
	return h.autoFreshPorts.Roles(ctx)
}

func (h autoFreshHost) Rotates(ctx context.Context, machine string, sid string) bool {
	return h.autoFreshPorts.Rotates(ctx, machine, sid)
}

func (h autoFreshHost) TargetMachine(ctx context.Context, sid string) string {
	return h.autoFreshPorts.TargetMachine(ctx, sid)
}

// RegisterAutoFresh registers the rotation's minute loop through the kernel.
func RegisterAutoFresh(reg *seam.Registry, component *autofresh.Component) {
	reg.Register(autoFreshModule{component: component})
}

type autoFreshModule struct{ component *autofresh.Component }

func (m autoFreshModule) Name() seam.ModuleName { return seam.NewModuleName("auto-fresh") }

func (m autoFreshModule) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("auto-fresh-segment"), m.component.Loop)
}
