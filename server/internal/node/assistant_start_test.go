//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A conversation freezes its opening instructions at creation: updating prepared instructions or CLAUDE.md
// never restarts the open process until context compaction completes, after which it adopts the current version.
func TestAssistantSendKeepsFrozenInstructionsUntilCompaction(t *testing.T) {
	fakeClaudeHome(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\"}'; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "stacked_bar", "stacked_bar"))
	ctx := context.Background()
	id, err := n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "hello"})
	mustErr(t, err)
	defer func() { n.stopAssistant(id) }()
	f := &cliFixture{n: n}
	first := f.proc(id)
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "ring", "ring"))
	_, err = n.admitAssistant(ctx, assistantMessage{id: id, text: "before compaction"})
	mustErr(t, err)
	w63Check(t, f.proc(id) == first && nowOf(first).Model.FixedInstructions == "stacked_bar", "restarted or altered frozen instructions before compaction")
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	n.processes.ContextCompacted(n.recoveryRecords(), newUUID, id)
	_, err = n.admitAssistant(ctx, assistantMessage{id: id, text: "after compaction"})
	mustErr(t, err)
	p := f.proc(id)
	w63Check(t, p != first && p != nil && nowOf(p).Model.FixedInstructions == "ring", "did not adopt updated instructions after compaction")
}

// closingProxy is a cache proxy that says when its process's cleanup closes it.
type closingProxy struct {
	nodeassistant.WarmProxy
	closed func()
}

func (p closingProxy) CloseListener() { p.closed() }
func (closingProxy) Tripped() bool    { return false }

// A process that exited while another took its conversation leaves the tables and the new answer alone; the last one clears its own.
func TestReplacedProcessLeavesItsSuccessorAlone(t *testing.T) {
	n, p, q := assistantNode(t), startedLike(fakeAssistantProc("conv", 1, "", false, false), func(v *procNow) { v.Cmd, v.Partial = &exec.Cmd{}, "old answer" }), startedLike(fakeAssistantProc("conv", 2, "", false, false), func(v *procNow) { v.Stdin, v.Partial = &stdinBuf{}, "new answer" })
	k := residentOf(n)
	p.WatchedOn(nil, closingProxy{closed: func() { // p's cleanup is still running
		n.seat().Publish(q)
		n.flushPartial(q)
	}}, false)
	q.WatchedOn(nil, nil, false)
	p.WaitedFor()
	n.AssistantExited(p, nil)
	n.flushPartial(p)
	n.seat().Publish(p)
	shown := n.execution().Output().Delta("conv")
	w63Check(t, shown == "new answer" && n.processes.Session("conv") == q && k.holder("conv") == q, "the exited process took over: "+shown)
	p.Stop() // nothing of it runs
	p.CompactionAsked("", time.Now())
	n.rememberAssistantExitError("conv", "a later failure", proto.TurnErrorTransient, q, false)
	mustErr(t, n.compactions().Start(context.Background(), q, time.Now()))
	n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success"}`))
	st, _ := recordtest.Get(n.state, "conv")
	failure := decoratedAssistantRow(n, "conv", proto.StatusIdle)
	w63Check(t, st.Compaction.Running() && failure.TurnError == "a later failure", "the replaced process's late result ended its successor's compaction or cleared its error")
	q.WaitedFor()
	n.AssistantExited(q, nil)
	w63Check(t, n.execution().Output().Delta("conv") == "" && k.holder("conv") == nil, "the last process left something behind")
}
