//go:build !node_shard || node_assistant

package node

import (
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdoptSpareWithMatchingPolicy(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "dsh"} {
		t.Run(agent, func(t *testing.T) {
			n := assistantNode(t)
			p := testProc(agentexec.ProcessStart{ID: "spare", Agent: agent, Launcher: agent, Cwd: n.home, Born: time.Now(), Fingerprint: n.executionFingerprint(agent, modelExecution{})})
			n.processes.KeepSpare(p)
			if n.adoptSpare(n.home, agent) != p || n.processes.Spare() != nil || n.processes.Session(p.ID()) != p {
				t.Fatal("matching spare did not become the conversation")
			}
		})
	}
}

// A spare that becomes a conversation's is known as an assistant's at every moment: a tool call it makes while it is
// adopted would else be answered as an ordinary Agent's. Run with -race.
func TestAdoptedSpareIsKnownAtEveryMoment(t *testing.T) {
	n := assistantNode(t)
	start := agentexec.ProcessStart{ID: "spare", Agent: "dsh", Launcher: "dsh", Cwd: n.home, Born: time.Now(), Fingerprint: n.executionFingerprint("dsh", modelExecution{}), Cmd: &exec.Cmd{Process: &os.Process{Pid: 7100}}}
	n.processes.KeepSpare(testProc(start))
	done := make(chan struct{})
	var readers sync.WaitGroup
	var lost atomic.Int64
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, known := n.Assistants().Local("spare"); !known || len(n.Assistants().PIDRoots()) == 0 {
					lost.Add(1)
				}
			}
		})
	}
	for range 500 {
		if n.adoptSpare(n.home, "dsh") == nil {
			t.Error("the spare was not adopted")
			break
		}
		n.mu.Lock()
		n.processes.KeepSpare(testProc(start)) // the next one, before the last leaves
		n.processes.Forget("spare", "", n.processes.Session("spare"))
		n.mu.Unlock()
	}
	close(done)
	readers.Wait()
	if lost.Load() > 0 {
		t.Fatalf("nobody knew the process %d times", lost.Load())
	}
}

func TestMainWriteBoundaryRejectsSpareWithPreviousProfile(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			n := assistantNode(t)
			main := modelExecution{IsMain: true}
			proc := testProc(agentexec.ProcessStart{ID: "spare", Agent: agent, Launcher: agent, Cwd: n.home, Born: time.Now(), Fingerprint: n.executionFingerprint(agent, main)})
			n.mu.Lock()
			n.processes.KeepSpare(proc)
			n.setPolicy(n.policyConfig(), time.Now())
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteEnforce })
			n.mu.Unlock()
			if got := n.adoptSpare(n.home, agent, main); got != nil || n.processes.Spare() != proc {
				t.Fatal("enabled side adopted an unprotected spare")
			}
			protected := n.assistantWriteLaunchPolicy(t.Context(), main)
			proc = startedLike(proc, func(s *procNow) { s.WritePolicy = protected })
			n.mu.Lock()
			n.processes.KeepSpare(proc)
			n.editPolicy(func(c *proto.AssistantLark) { c.WriteBoundary.Mode = proto.AssistantWriteOff })
			n.mu.Unlock()
			if got := n.adoptSpare(n.home, agent, main); got != nil || n.processes.Spare() != proc {
				t.Fatal("rollback adopted a protected spare")
			}
		})
	}
}
