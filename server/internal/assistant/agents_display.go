package assistant

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/botmuxowner"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// The BotMux Owner Union ID (internal/assistant/botmuxowner) is kept with these settings. botmuxOwnerRef is the Service
// field that holds it (Service.botmuxOwnerComp).
type botmuxOwnerRef = atomic.Pointer[botmuxowner.Component]

// botmuxOwner is the Service's BotMux Owner Union ID: made at its first use (New's agentRoutes), a Service a test builds
// as a literal too.
func (s *Service) botmuxOwner() *botmuxowner.Component {
	if c := s.botmuxOwnerComp.Load(); c != nil {
		return c
	}
	s.botmuxOwnerComp.CompareAndSwap(nil, botmuxowner.New(botmuxownerHost{s, s, s}))
	return s.botmuxOwnerComp.Load()
}

// botmuxownerHost is the BotMux Owner Union ID's Host: the Service it forwards to, held in a field (platform_host.go
// says why). Each method reads the Service when it is called, never when the component is made: tests set s.devs after
// New.
type botmuxownerHost struct {
	platform.Base
	platform.Routes
	s *Service
}

func (h botmuxownerHost) FleetOn() bool { return h.s.fleetOn() }
func (h botmuxownerHost) MachinePending(ctx context.Context, machine string) bool {
	return h.s.machinePending(ctx, machine)
}

// Nodes is the Service's devs: nil when it has none (a nil Devices converts to a nil Nodes).
func (h botmuxownerHost) Nodes() botmuxowner.Nodes { return h.s.devs }
