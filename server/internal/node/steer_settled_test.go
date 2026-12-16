package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantSteerSettledAcceptsInterrupted(t *testing.T) {
	n := remoteTestNode(t)

	t.Run("busy flag cleared", func(t *testing.T) {
		p := &assistantProc{}
		p.mu.Lock()
		p.busy = false
		p.mu.Unlock()
		if !n.assistantSteerSettled("s1", p) {
			t.Fatal("a cleared busy flag is settled")
		}
	})

	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted, proto.StatusOffline} {
		t.Run("live status "+status, func(t *testing.T) {
			p := &assistantProc{}
			p.mu.Lock()
			p.busy = true
			p.mu.Unlock()
			n.agents = map[string]host.Agent{"s1": {Agent: "claude", AgentStatus: status, PaneID: "w1:p1"}}
			if !n.assistantSteerSettled("s1", p) {
				t.Fatalf("rest status %q must count as settled while busy is still set", status)
			}
		})
	}

	t.Run("still working is not settled", func(t *testing.T) {
		p := &assistantProc{}
		p.mu.Lock()
		p.busy = true
		p.mu.Unlock()
		n.agents = map[string]host.Agent{"s1": {Agent: "claude", AgentStatus: proto.StatusWorking, PaneID: "w1:p1"}}
		if n.assistantSteerSettled("s1", p) {
			t.Fatal("working must not count as settled")
		}
	})
}

// An interrupt whose cancellation is visible immediately must return success
// without waiting for the full settlement window (#33479).
func TestInterruptForSteerImmediateInterruptedSettlement(t *testing.T) {
	n := remoteTestNode(t)
	p := &assistantProc{}
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	n.agents = map[string]host.Agent{"s1": {Agent: "claude", AgentStatus: proto.StatusInterrupted, PaneID: "w1:p1"}}
	err := interruptForSteer(context.Background(), func(context.Context) (bool, error) {
		return false, nil
	}, func(context.Context) bool { return n.assistantSteerSettled("s1", p) })
	if err != nil {
		t.Fatalf("interrupted state must settle the steer, got %v", err)
	}
}
