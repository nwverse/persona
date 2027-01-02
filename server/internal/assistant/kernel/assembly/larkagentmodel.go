package assembly

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/larkagentmodel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// LarkAgentModelPorts are the origin and logical-switch questions an existing Lark /agent conversation asks beyond
// platform.Base and its construction-time collaborators. The exported alias names an unexported constructor record,
// keeping the composition API explicit without adding an exported-field record to the domain ratchet.
type LarkAgentModelPorts = larkAgentModelPorts

type larkAgentModelPorts struct {
	LarkAgentConversation func(ctx context.Context, machine, sid string) bool
	LarkxChannelOrigin    func(ctx context.Context, machine, sid string) bool
	LogicalEngine         func(ctx context.Context, machine, launcher string) (string, bool, error)
	LogicalSendModel      func(ctx context.Context, machine, session string, p map[string]any) (bool, error)
}

// NewLarkAgentModel constructs the Lark /agent model follower on the root's narrow ports and construction-time options.
func NewLarkAgentModel(base platform.Base, p LarkAgentModelPorts, opts ...larkagentmodel.Option) *larkagentmodel.Component {
	requirePorts("NewLarkAgentModel",
		portCheck{"Base", base != nil},
		portCheck{"LarkAgentConversation", p.LarkAgentConversation != nil},
		portCheck{"LarkxChannelOrigin", p.LarkxChannelOrigin != nil},
		portCheck{"LogicalEngine", p.LogicalEngine != nil},
		portCheck{"LogicalSendModel", p.LogicalSendModel != nil},
	)
	return larkagentmodel.New(larkAgentModelHost{Base: base, larkAgentModelPorts: p}, opts...)
}

type larkAgentModelHost struct {
	platform.Base
	larkAgentModelPorts
}

var _ larkagentmodel.Host = larkAgentModelHost{}

func (h larkAgentModelHost) LarkAgentConversation(ctx context.Context, machine, sid string) bool {
	return h.larkAgentModelPorts.LarkAgentConversation(ctx, machine, sid)
}

func (h larkAgentModelHost) LarkxChannelOrigin(ctx context.Context, machine, sid string) bool {
	return h.larkAgentModelPorts.LarkxChannelOrigin(ctx, machine, sid)
}

func (h larkAgentModelHost) LogicalEngine(ctx context.Context, machine, launcher string) (string, bool, error) {
	return h.larkAgentModelPorts.LogicalEngine(ctx, machine, launcher)
}

func (h larkAgentModelHost) LogicalSendModel(ctx context.Context, machine, session string, p map[string]any) (bool, error) {
	return h.larkAgentModelPorts.LogicalSendModel(ctx, machine, session, p)
}
