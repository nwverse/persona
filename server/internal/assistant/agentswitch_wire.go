package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// What the agents switch (agent_switch.go, agents_switch.go) reads of the rest of the root package, each behind one
// method of its own (#7891): the switch moves into internal/assistant/agentswitch, which reaches them through its
// Host.

// switchStopped: nothing runs agent c now (it stopped, or its terminal went).
func switchStopped(c proto.Session) bool {
	return stoppedAgent(c) || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

// switchNothingRuns is switchStopped, for the switch.
func (s *Service) switchNothingRuns(c proto.Session) bool { return switchStopped(c) }

// switchStoppedAgent is stoppedAgent (agent_control.go), for the switch.
func (s *Service) switchStoppedAgent(c proto.Session) bool { return stoppedAgent(c) }

// switchExitText is exitText (agent_control.go), for the switch.
func (s *Service) switchExitText(text string) bool { return exitText(text) }

// switchAutoContinue is autoContinueSource (agents_work_act.go), for the switch.
func (s *Service) switchAutoContinue() *proto.MessageSource { return autoContinueSource() }

// switchNotDone is outboundNotDone (health.go), for the switch.
func (s *Service) switchNotDone(outcome, declined, nothing string) string {
	return outboundNotDone(outcome, declined, nothing)
}

// switchSendParams is sendParams (tools.go), for the switch.
func (s *Service) switchSendParams(session, text string, dismissNotice bool) map[string]any {
	return sendParams(session, text, dismissNotice)
}

// switchSupervisedElsewhere says whether a conversation other than self supervises the task agent c on am works for
// (supervisedElsewhere, agent_control.go): the switch reads only that, not the task.
func (s *Service) switchSupervisedElsewhere(ctx context.Context, self string, am Device, c proto.Session) (bool, error) {
	_, theirs, err := s.supervisedElsewhere(ctx, self, am, c)
	return theirs, err
}

// switchNodeReady says whether this manager connects computer id (connected) and, when it does, whether its node
// announced capability (announced). The node's word is asked of the physical devices (nodeAnnouncer), which the
// logical devices do not promote.
func (s *Service) switchNodeReady(id, capability string) (connected, announced bool) {
	nodes, _ := s.physicalDevices().(nodeAnnouncer)
	if s.devs == nil || nodes == nil || !s.devs.Has(id) {
		return false, false
	}
	return true, nodes.NodeAnnounced(id, capability)
}

// switchLauncherScopeErr says why launcher is out of computer machine's scope, nil when it is in it (the models'
// LauncherScopeErr).
func (s *Service) switchLauncherScopeErr(ctx context.Context, machine, launcher string) error {
	return s.models().LauncherScopeErr(ctx, machine, launcher)
}
