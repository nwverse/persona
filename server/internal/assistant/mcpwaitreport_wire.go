package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type mcpWaitNotifier interface {
	Notify(devicewire.NodeEvent)
}

// mcpWaitContext opts in an mcp.call that asked for wait updates (mcpWaitCalls.open). Only the physical devices have
// Notify (logical_devices.go): without it the call keeps the unknown fallback.
func (s *Service) mcpWaitContext(ctx context.Context, machine, callID string, enabled bool) context.Context {
	var notify func(devicewire.NodeEvent)
	if notifier, ok := s.physicalDevices().(mcpWaitNotifier); ok {
		notify = notifier.Notify
	}
	return s.mcpWaits.open(ctx, notify, machine, callID, enabled)
}

// mcpWaitElicitContext joins a computer.elicit to its live mcp.call (mcpWaitCalls.join).
func (s *Service) mcpWaitElicitContext(ctx context.Context, callID string) context.Context {
	return s.mcpWaits.join(ctx, callID)
}

// endMCPWait ends the mcp.call's registration (mcpWaitCalls.end).
func (s *Service) endMCPWait(ctx context.Context) { s.mcpWaits.end(ctx) }
