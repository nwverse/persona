package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) runtimeEchoOrigin(id string) (key string, serial int, gen uint64, isRuntime bool) {
	if n.runtimes != nil && n.runtimeTranscript(id) == "" {
		if h, g, ok := n.runtimes.OwnerConnGen(id); ok {
			return n.runtimeTrackKey(h, g, id), h.Serial(), g, true
		}
		if h, g, _, ok := n.runtimes.BelongsGen(id); ok && h != nil {
			return n.runtimeTrackKey(h, g, id), h.Serial(), g, true
		}
	}
	return id, 0, 0, false
}

func (n *Node) messages() stream.Messages {
	return stream.NewMessages(&n.echoes, n.peer, n.state, n.runtimes, n.execution().Deliveries(), n.runtimeEchoOrigin, n, assistantRuntimeDriver{n: n})
}
func (n *Node) EchoTranscript(id string) (*transcript.File, error) {
	f, err := n.files().Open(id)
	if err != nil {
		return nil, err
	}
	return f, n.output().Refresh(id, f)
}
func (n *Node) EchoWithdrawal(id, msg string) {
	if n.codexWithdrawals.ClearWithdrawn(id, msg) {
		n.notifySessionsSoon()
	}
}
func (n *Node) EchoIdleTerminal(id string) bool {
	if _, terminalOnly := n.terminalOnly(id); terminalOnly {
		return false
	}
	a, live := n.agent(id)
	if !live || a.AgentStatus != proto.StatusIdle || a.Agent == cursorAgent || a.Agent == agyAgent {
		return false
	}
	return true
}

// sendUnseen checks the original attempt again after acquiring the input lock. Another send can start a turn while
// this one waits for that lock.
func (n *Node) sendUnseen(ctx context.Context, id, text string, images []proto.Image, opts inputwire.SendOptions, previous transcriptindex.EchoRecord) error {
	unlock, err := n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
	if err != nil {
		return stream.Unconfirmed()
	}
	defer unlock()
	check := n.messages().Read(ctx, id, string(opts.ClientMsgID))
	if check.State() == proto.EchoSeen {
		return nil
	}
	if check.State() != proto.EchoKnownUnseen || !check.Receipt().SentAt.Equal(previous.SentAt) {
		return stream.Unconfirmed()
	}
	return n.messages().SendWithSource(id, string(opts.ClientMsgID), text, len(images), check.After(), nil, check.Receipt(), func() error {
		return n.sender().SendLocked(ctx, id, text, images, opts)
	})
}
