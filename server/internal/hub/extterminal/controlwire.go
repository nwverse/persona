package extterminal

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ControlMessage reports the state of a browser-controlled terminal.
func ControlMessage(machineID, sessionID, state string, cols, rows int, withSize bool, why string) map[string]any {
	msg := map[string]any{"type": "terminal_control", "machine_id": machineID, "session_id": sessionID, "state": state}
	if withSize {
		msg["cols"], msg["rows"] = cols, rows
	}
	if why != "" {
		msg["error"] = why
	}
	return msg
}

// PlainMessage tells an app that a terminal is read by screen instead of
// streamed while another view drives its size.
func PlainMessage(machineID, sessionID string) proto.TerminalErrorEvent {
	return proto.TerminalErrorEvent{
		Type:        proto.TerminalEventType,
		MachineID:   wireids.MachineID(machineID),
		SessionID:   wireids.SessionID(sessionID),
		Message:     "unsupported: the terminal is read by screen while an app drives it at its size",
		Unsupported: true,
	}
}

// AdmitSubscription downgrades an answer-only viewer before terminal state is touched.
func AdmitSubscription[T any](full, pane bool, machine, session string, control **T, takeover *bool, refuse func(proto.TerminalErrorEvent), watch func()) bool {
	if full {
		return true
	}
	if pane {
		refuse(proto.TerminalErrorEvent{Type: proto.TerminalEventType, MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), Message: "forbidden: a terminal opened by pane needs a full device"})
		return false
	}
	if *control != nil {
		*control = nil
		*takeover = false
		watch()
	}
	return true
}
