package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

const NodeTerminalReclaim = "agent.terminal_reclaim"

type TerminalReclaimQuery struct {
	SessionID    wireids.SessionID `json:"session_id"`
	GraceSeconds int64             `json:"grace_seconds"`
}

type TerminalReclaimReply struct {
	Allowed bool `json:"allowed"`
}
