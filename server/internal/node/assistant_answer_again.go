package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) answerAgainCurrent(ctx context.Context, id string) error {
	return turnresume.AnswerAgainCurrent(ctx, n, id, turnresume.AnswerAgainFrom(ctx))
}

func (n *Node) StopCause(id string) proto.StopCause            { return n.stopCause(id) }
func (n *Node) Refusal(code, reason string) error              { return refusal(code, reason, nil) }
func (n *Node) PeerCall() turnresume.PeerCall                  { return n.peer }
func (n *Node) Transcript(id string) (*transcript.File, error) { return n.file(id) }
func (n *Node) Refresh(id string, f *transcript.File) error    { return n.refresh(id, f) }
func (n *Node) EchoTag(id string, items []proto.Item) []proto.Item {
	return n.echoes.tag(id, echoInTranscript, items)
}

func (n *Node) RunnerSlot(id string) (<-chan struct{}, bool, bool) {
	s := runnerSlots.owner(id)
	if s == nil {
		return nil, false, false
	}
	return s.done, s.childFinished(), true
}

// ProcState is the single locked read turnresume needs for liveness, the
// no-tools fence and turn busyness.
func (n *Node) ProcState(id string) (alive, toolsDisabled, busy bool) {
	n.mu.Lock()
	p := n.procs[id]
	n.mu.Unlock()
	if p == nil {
		return false, false, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.alive(), p.model.TurnResumeToolsDisabled, p.workingLocked() || p.stopReason != "" || p.turnError != ""
}
