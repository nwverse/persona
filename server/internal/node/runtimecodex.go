package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that runs Codex itself (Paseo, docs/integrations/paseo.md) has sessions whose conversation is a Codex thread
// with a rollout on this machine. The node finds that rollout on its own too and listed it a second time, as Codex
// history: the same conversation under another id, read-only, with the thread's own subagents under it (#4495). The
// runtime's row names the thread (runtime.sessions' codex_thread: the thread id) and the node lists the conversation
// once, as the runtime's session: the thread's history row is not listed, and its subagents hang off that session
// (CodexSessionsIn). A thread another program has taken up since (a shared app-server has it loaded, the Codex App
// runs it) while the runtime's session is not running is that program's too: its own row is listed beside the
// session's, and a message from the phone goes where the thread is open. A thread is matched by its id, in whichever
// Codex home its rollout is. Not for a daemon's sessions: their threads are not on this machine.

// namesCodexThread: a row of session id names Codex thread t as its conversation.
func namesCodexThread(id, t string) bool {
	return codexrewrite.IsUUID(t) && runtimeowner.ValidID(id)
}

// codexClaim is the runtime session a Codex thread is listed as, and whether that session runs (is not offline).

func (n *Node) runtimeCodexChecklist(row *proto.Session, sourceID string, src codexdaemon.Source, pass *rolloutRound) {
	path := src.Path()
	if history := n.codexAppHistoryPath(src, pass); history != "" {
		path = history
	}
	var rolloutAt time.Time
	if path != "" {
		if stat, err := pass.files().Stat(path); err == nil {
			meta := n.metadata().ForRow(path, stat, row)
			meta.PutQuietEnd(row)
			rolloutAt = meta.CodexPlanAt()
			if !rolloutAt.IsZero() && (row.Plan == nil || !row.Plan.At.After(rolloutAt)) {
				row.Plan = meta.Plan()
			}
		}
	}
	if _, thread, err := n.codexPool.Owner(sourceID); err == nil {
		thread.Checklist().Apply(row, rolloutAt)
	}
}

// codexThreads is the session each named Codex thread is, as the runtime answering for the session lists it:
// thread → session; nil when no session names one. Two sessions naming one thread (an agent closed and another that
// took its conversation over): the one that is not offline, then the one used last, then the lower id, so the answer
// does not change from list to list. It runs for every list: what it compares is kept by value, not as a copy of
// each row.

// thread → when the session picked for it was last used

// t3codeCodexThreadOf resolves raw Codex thread to its unique non-assistant T3 Code bridge session when line descends
// from the running T3 server's Codex app-server (directly or through t3 __process-launcher). inT3 is true whenever
// line belongs to T3 Code's Codex app-server, so callers never fall back to a raw Codex session id on ambiguity or mismatch.
func (n *Node) t3codeCodexThreadOf(thread string, line []int, parent func(int) (int, error)) (session string, inT3 bool) {
	st, ok := t3code.ServerOf(t3code.Home())
	if !ok || !st.LaunchedCodex(line, parent, processArgv, processExecutable, codexdiscovery.IsAppServerProcess) {
		return "", false
	}
	row, _ := n.t3codeCodexRowOf(thread)
	return row, true
}

// t3codeCodexRowOf returns the unique non-assistant local T3 Code bridge row claiming raw Codex thread ("" when none or ambiguous).
func (n *Node) t3codeCodexRowOf(thread string) (row string, claimed bool) {
	if !validID(thread) {
		return "", false
	}
	row, claimed = n.runtimes.T3CodeRowOf("", thread)
	if row != "" && (n.isAssistantSession(row) || n.runtimeAssistant(row)) {
		return "", true
	}
	return row, claimed
}
