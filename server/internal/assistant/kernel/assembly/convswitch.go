package assembly

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConvSwitchPorts are the root questions the conversation switch book asks beyond platform.Base, platform.Routes,
// and its construction-time collaborators. The exported alias names an unexported constructor record, keeping the
// composition API explicit without adding an exported-field record to the domain ratchet.
type ConvSwitchPorts = convSwitchPorts

type convSwitchPorts struct {
	AccessibleConversationOnMachine func(ctx context.Context, machine, self, id string) (proto.Session, error)
	DirectionMachine                func(ctx context.Context, id string) string
	KnownSpace                      func(ctx context.Context, self string) (string, error)
	LimitFallbackStatus             func(ctx context.Context, item convswitch.ConversationSwitchItem, row proto.Session, fb convswitch.ConversationSwitchFallback) (valid, held bool)
	MachineID                       func(ctx context.Context) string
}

// NewConvSwitch constructs the conversation switch book on the root's narrow ports and construction-time options.
func NewConvSwitch(base platform.Base, routes platform.Routes, sameMachine func(string, string) bool, p ConvSwitchPorts,
	opts ...convswitch.Option) *convswitch.Component {
	requirePorts("NewConvSwitch",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"SameMachine", sameMachine != nil},
		portCheck{"AccessibleConversationOnMachine", p.AccessibleConversationOnMachine != nil},
		portCheck{"DirectionMachine", p.DirectionMachine != nil},
		portCheck{"KnownSpace", p.KnownSpace != nil},
		portCheck{"LimitFallbackStatus", p.LimitFallbackStatus != nil},
		portCheck{"MachineID", p.MachineID != nil},
	)
	return convswitch.NewWithMachines(convSwitchHost{Base: base, Routes: routes, convSwitchPorts: p}, sameMachine, opts...)
}

type convSwitchHost struct {
	platform.Base
	platform.Routes
	convSwitchPorts
}

var _ convswitch.Host = convSwitchHost{}

func (h convSwitchHost) AccessibleConversationOnMachine(ctx context.Context, machine, self, id string) (proto.Session, error) {
	return h.convSwitchPorts.AccessibleConversationOnMachine(ctx, machine, self, id)
}
func (h convSwitchHost) DirectionMachine(ctx context.Context, id string) string {
	return h.convSwitchPorts.DirectionMachine(ctx, id)
}
func (h convSwitchHost) KnownSpace(ctx context.Context, self string) (string, error) {
	return h.convSwitchPorts.KnownSpace(ctx, self)
}
func (h convSwitchHost) LimitFallbackStatus(ctx context.Context, item convswitch.ConversationSwitchItem,
	row proto.Session, fb convswitch.ConversationSwitchFallback) (valid, held bool) {
	return h.convSwitchPorts.LimitFallbackStatus(ctx, item, row, fb)
}
func (h convSwitchHost) MachineID(ctx context.Context) string {
	return h.convSwitchPorts.MachineID(ctx)
}

// RegisterConvSwitch registers batch and logical-switch routes and the conversations_switch tool.
// Explicit switch starts and operation receipts go through the wired ConversationSwitch collaborator.
func RegisterConvSwitch(reg *seam.Registry, component *convswitch.Component) {
	reg.Register(convSwitchModule{component: component})
}

type convSwitchModule struct {
	component *convswitch.Component
}

func (m convSwitchModule) Name() seam.ModuleName { return seam.NewModuleName("conversation-switch") }
func (m convSwitchModule) Register(k seam.Kernel) {
	routes := kernelRoutes{k}
	m.component.RoutesOn(routes)
	m.component.LogicalRoutesOn(routes)
	k.Tool(seam.NewTool("conversations_switch", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
}
