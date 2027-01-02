package assistant

import (
	"os/exec"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// A send that failed stops the process it was bound to, never the one another start put in its place meanwhile.
func TestAFailedSendLeavesTheReplacementAlone(t *testing.T) {
	n := seatAt(nil, "sender")
	start := agentexec.ProcessStart{ID: "conv", Agent: "claude", Stdin: &quietStdin{}, Cmd: &exec.Cmd{}}
	p, q := NewProcess(start, agentexec.ProcessRun{}, modelswitch.Execution{}, nil), NewProcess(start, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	n.Publish(p)
	n.Publish(q)
	n.StopBound(p)
	if n.owner.Session("conv") != q || q.Stopped() || p.Stopped() {
		t.Fatalf("the failed send reached the replacement: kept %v, stopped %v", n.owner.Session("conv") == q, q.Stopped())
	}
	if n.StopBound(q); n.owner.Has("conv") || !q.Stopped() {
		t.Fatal("a failed send left its own process running")
	}
}

func TestRetirementRechecksCurrentConversation(t *testing.T) {
	n := seatAt(newTestResident(), "sender")
	old, next := appServer("conv", "old"), appServer("conv", "next")
	n.Publish(old)
	n.Publish(next)
	if p, _ := n.TakeUnlessTurning("conv", old); p != nil {
		t.Fatal("retry took a replacement")
	}
	if r := n.ReleaseIdle("conv", old, time.Now(), false, false, true); r.LetGo() {
		t.Fatal("idle sweep released a replacement")
	}
	if n.owner.Session("conv") != next || n.owner.Provisional("next") != next || n.Holder("conv") != next {
		t.Fatal("the replacement lost an index")
	}
}

func TestExplicitCloseAfterAdoptionClearsTheInventoryOnce(t *testing.T) {
	r := newTestResident()
	first, second := seatAt(r, "first"), seatAt(r, "second")
	p := appServer("conv", "key")
	first.Publish(p)
	first.HandOver()
	if len(second.TakeOver()) != 1 {
		t.Fatal("the conversation did not move")
	}
	if got, here := first.TakeForClose("conv"); got != nil || here || second.Holder("conv") != p {
		t.Fatal("the old connection must leave the process in place and request a retry")
	}
	_, before, _ := p.ObservedTasks()
	if got, here := second.TakeForClose("conv"); got != p || !here || second.Holder("conv") != nil || second.owner.Provisional("key") != nil {
		t.Fatal("explicit close left the process registered")
	}
	if got, here := second.TakeForClose("conv"); got != nil || !here {
		t.Fatal("closing an absent process must finish without retrying")
	}
	p.ForgetTaskInventory()
	if _, after, err := p.ObservedTasks(); err == nil || after != before+1 {
		t.Fatalf("explicit close changed the task revision from %d to %d, error %v", before, after, err)
	}
}
