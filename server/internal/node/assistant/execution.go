package assistant

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// NativeExecution identifies an active native process or a recovery in flight.
// A spare, saved preferences and transcript paths cannot establish execution.
func (o *Owner) NativeExecution(id string) (proto.AssistantExecution, bool) {
	out := proto.AssistantExecution{State: proto.ExecutionUnknown}
	if id == "" {
		return out, true
	}
	status := o.Status(id)
	_, recovering := o.Recoveries().Sending(id)
	if status.Alive {
		out.Source, out.Harness = "native", status.Agent
		out.Mode, out.ModeNote = status.Mode, status.ModeNote
		out.State = proto.ExecutionRunning
		if !status.Ready {
			out.State = proto.ExecutionStarting
		}
		host, _ := os.Hostname()
		out.Location = executionLocation(&proto.ExecutionLocation{
			Host: host, Container: os.Getenv("PERSONA_EXECUTION_CONTAINER"),
		})
		return out, true
	}
	if recovering {
		out.State = proto.ExecutionStarting
		return out, true
	}
	return out, false
}

// RuntimeExecution keeps the runtime's own location, even on local transports.
func RuntimeExecution(ctx context.Context, id string, row proto.Session, capable bool, peer *rpc.Peer) proto.AssistantExecution {
	out := proto.AssistantExecution{
		State: proto.ExecutionStateForSessionStatus(row.Status), Source: "runtime", RuntimeConnected: true,
		Harness: row.Agent, HarnessLabel: row.AgentLabel,
	}
	if row.Starting {
		out.State = proto.ExecutionStarting
	}

	if !capable || peer == nil {
		return out
	}
	// Some runtimes execute elsewhere even when they connect through a local socket.
	// Never attach this node's hostname or container to an external runtime's row.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var report proto.AssistantExecution
	if err := peer.Call(ctx, "session.execution", map[string]string{"session_id": id}, &report); err != nil {
		// The inventory can still tell us which harness owns the conversation.
		out.State = proto.ExecutionUnknown
		return out
	}
	switch report.State {
	case proto.ExecutionStarting, proto.ExecutionRunning, proto.ExecutionStopped, proto.ExecutionOffline:
		out.State = report.State
		out.Location = executionLocation(report.Location)
	default:
		out.State = proto.ExecutionUnknown
	}
	return out
}

func executionLocation(in *proto.ExecutionLocation) *proto.ExecutionLocation {
	if in == nil {
		return nil
	}
	label := func(value string) string {
		r := []rune(strings.Join(strings.Fields(value), " "))
		return string(r[:min(len(r), 160)])
	}
	out := &proto.ExecutionLocation{Host: label(in.Host), Container: label(in.Container)}
	if *out == (proto.ExecutionLocation{}) {
		return nil
	}
	return out
}

// SendReceipt reports queueing only when delivery supplied a receipt.
// Replays retain the original send's result.
func SendReceipt(id string, queued *sessionexec.QueueReceipt, hasTitle bool, mode string, guest bool) map[string]any {
	res := map[string]any{"session_id": id}
	if queued != nil {
		res["queued"] = queued.Queued()
		if queued.Durable() {
			res["queued_durable"] = true
		}
		if queued.Replayed() {
			res["duplicate"] = true
		}
	}
	if id != "" {
		if hasTitle {
			res["codex_title"] = true
		}
		if mode != "" {
			res["permission_mode"] = mode
		}
		if guest {
			res["guest_runtime"] = true
		}
	}
	return res
}
