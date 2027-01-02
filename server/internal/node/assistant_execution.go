package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantExecution reads only registered assistant processes or their owning runtime.
// Launcher preferences, a warm spare, and transcripts do not prove execution.
func (n *Node) assistantExecution(ctx context.Context, id string) proto.AssistantExecution {
	out, done := n.processes.NativeExecution(id)
	if done {
		return out
	}
	if row, h, ok := n.runtimes.RowOf(id); ok && n.isAssistantSession(id) {
		return nodeassistant.RuntimeExecution(ctx, id, row, h.Facts().Hello().Caps.Execution, h.Peer())
	}
	if n.isAssistantSession(id) {
		if h, _, known := n.runtimes.Belongs(id); known || runtimeowner.SessionID(id) {
			out.Source = "runtime"
			if h == nil {
				out.State = proto.ExecutionOffline
			}
		} else {
			if n.state.IsLoading() {
				return out
			}
			out.State, out.Source, out.StopCause = proto.ExecutionStopped, "native", n.stopCause(id)
		}
	}
	return out
}

// Assistants answers what n's assistant processes are.
func (n *Node) Assistants() *nodeassistant.Owner { return &n.processes }

// assistantInput builds the request input with the root-owned services the owner calls back into.
func (n *Node) assistantInput(hubAt time.Time) nodeassistant.Input {
	return nodeassistant.NewInput(hubAt, assistantRuntimeDriver{n}, assistantStopEffects{n}, n.assistantExec().Execution())
}

// assistantRuntimeDriver reaches the runtime that has a conversation at the moment it is asked.
type assistantRuntimeDriver struct{ n *Node }

func (d assistantRuntimeDriver) Carries(id string) bool { return d.n.runtimeAssistant(id) }

func (d assistantRuntimeDriver) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	if err := d.n.assistantInterruptRuntime(ctx, string(b.SessionID), req.Source, req.Reason); err != nil {
		return 0, err
	}
	return agentexec.InterruptRequested, nil
}

// Close stops a runtime-carried conversation: startup authorizations go, a Cursor ACP connection gets its empty close
// request, and the other runtimes only have a Working turn interrupted. An idle or missing row is success.
func (d assistantRuntimeDriver) Close(ctx context.Context, b agentexec.Binding, _ agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	id := string(b.SessionID)
	n := d.n
	n.runtimes.RevokeOriginStartsForSession(nil, id)
	n.runtimes.RevokeGuestStartsForSession(nil, id)
	if h, _, _ := n.runtimes.Belongs(id); h != nil && h.ID() == cursor.ECursorACPRuntimeID {
		return agentexec.CloseAnswer{}, n.closeCursorACPAssistantSession(ctx, h, id)
	}
	if n.isCursorACPSession(id) {
		if ch := n.cursorACPRuntime(); ch != nil {
			return agentexec.CloseAnswer{}, n.closeCursorACPAssistantSession(ctx, ch, id)
		}
	}
	if s, _, listed := n.runtimes.RowOf(id); listed && s.Status == proto.StatusWorking {
		if err := n.assistantInterruptRuntime(ctx, id, "session_close", "assistant_session_close"); err != nil && runtimeextras.RPCCode(err) != proto.CodeTurnOverBackground {
			return agentexec.CloseAnswer{}, err
		}
	}
	return agentexec.CloseAnswer{}, nil
}

// ObserveUpdate runs the full assistant activity read for one referenced
// process; the root assembles the inventory rows as before.
func (n *Node) ObserveUpdate(ctx context.Context, ref nodeassistant.Ref) ([]nodeclient.UpdateActivity, string, error) {
	if ref.Process() == nil {
		return nil, "", errors.New("assistant process reference is unknown")
	}
	return n.observeUpdateAssistant(ctx, ref.Process())
}
