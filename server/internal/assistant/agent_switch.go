package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agents switch's side of the root package (#7891, internal/assistant/agentswitch). The agent_switch tool (#5973)
// moves a running Claude Code agent to another launcher and goes on with it, sending the switch with apply_switch
// (agentswitch/agent_switch.go); agents_switch (#6008) moves many at once and queues the busy ones for the end of their
// turns (agentswitch/agents_switch.go). Here are switchStopped, which root files outside the switch read too, the
// component wiring with its direct collaborators, and the narrow Host adapter.

// agentSwitch returns the Service's agents switch wired with its direct outbound gate and launcher scope checker.
func (s *Service) agentSwitch() *agentswitch.Component {
	return agentswitch.New(agentSwitchHost{s}, &s.switchQ,
		agentswitch.WithOutboundGate(s.outboundGate()),
		agentswitch.WithLauncherScope(s.models()),
	)
}

// switchStopped: nothing runs agent c now (it stopped, or its terminal went). investigation_findings.go,
// start_auto_retry.go, supervise_duplicates.go, task_workspace_queue.go and tasks_start.go read it too.
func switchStopped(c proto.Session) bool {
	return stoppedAgent(c) || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

// agentSwitchHost is the agents switch's Host: the Service it forwards to, held in a field so that the compiler
// writes the adapter no wrapper for each of the Service's methods.
type agentSwitchHost struct{ s *Service }

var _ agentswitch.Host = agentSwitchHost{}

func (h agentSwitchHost) Store() Store                    { return h.s.store() }
func (h agentSwitchHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h agentSwitchHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h agentSwitchHost) Hello(ctx context.Context) Hello         { return h.s.hello(ctx) }
func (h agentSwitchHost) DeviceList(ctx context.Context) []Device { return h.s.devices(ctx) }
func (h agentSwitchHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return h.s.sessions(ctx, machine)
}
func (h agentSwitchHost) FindAgent(ctx context.Context, machine, id string) (Device, proto.Session, error) {
	return h.s.findAgent(ctx, machine, id)
}
func (h agentSwitchHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.s.decoratedSession(machine, sid)
}
func (h agentSwitchHost) PendingInteractions() []proto.Interaction { return h.s.pendingInteractions() }

// SupervisedElsewhere is supervisedElsewhere's answer without the task (agent_control.go): the switch reads only
// whether a conversation other than self supervises the task agent c works for.
func (h agentSwitchHost) SupervisedElsewhere(ctx context.Context, self string, am Device, c proto.Session) (bool, error) {
	_, theirs, err := h.s.supervisedElsewhere(ctx, self, am, c)
	return theirs, err
}

// NodeReady asks the node's word of the physical devices (nodeAnnouncer), which the logical devices do not promote:
// whether this manager connects computer id, and, when it does, whether its node announced capability.
func (h agentSwitchHost) NodeReady(id, capability string) (connected, announced bool) {
	nodes, _ := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	if h.s.devs == nil || nodes == nil || !h.s.devs.Has(id) {
		return false, false
	}
	return true, nodes.NodeAnnounced(id, capability)
}
