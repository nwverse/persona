package assistant

import "time"

// RoundMinClaude is the first Claude Code version supporting
// --resume-session-at.
var RoundMinClaude = [3]int{2, 1, 322}

// RoundToolSet is the PERSONA_TOOL_SET a supervision round asks for.
const RoundToolSet = "supervise"

// RoundBuiltinTools are the built-in tools a supervision round gets.
const RoundBuiltinTools = "Bash,Read,Write,Skill,ToolSearch"

// Round decision outcomes, matching the root answer context/why values.
const (
	RoundFresh          = "fresh"
	RoundKept           = "kept"
	RoundWhyBusy        = "busy"
	RoundWhyUnsupported = "unsupported"
	RoundWhyNoAnchor    = "no_anchor"
	RoundWhyStartFailed = "start_failed"
)

// RoundPoll is how often the all-tools wait looks again.
const RoundPoll = 50 * time.Millisecond

// RoundStopExitWait bounds how long a Stop-ended round process may take
// to exit after the wait began.
const RoundStopExitWait = 10 * time.Second
