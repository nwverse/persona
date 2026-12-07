package assistantwire

const NodeTerminalReclaim = "agent.terminal_reclaim"

type TerminalReclaimQuery struct {
	SessionID    string `json:"session_id"`
	GraceSeconds int64  `json:"grace_seconds"`
}

type TerminalReclaimReply struct {
	Allowed bool `json:"allowed"`
}
