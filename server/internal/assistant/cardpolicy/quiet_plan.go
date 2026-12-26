package cardpolicy

import (
	"cmp"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrOnlyTheirAnswer refuses an answer that a conversation gives to a question or a plan of a shared Codex.
var ErrOnlyTheirAnswer = errors.New("only the user's own answer reaches this Codex, so its card stays: ask the user to answer it, they may not have been alerted")

// QuietPlan is ix as the owner is pushed it although its task is quiet, and whether they are: a plan of a shared Codex, which no
// conversation can answer or hand on. The push names the task, says that a plan waits, and leaves out what it says. It has no
// button to approve what has not been read: a tap opens the card (TerminalOnly, on the pushed copy only).
func QuietPlan(ix proto.Interaction) (proto.Interaction, bool) {
	if ix.Kind != proto.IxPlan || !CodexObserverCard(ix) {
		return ix, false
	}
	ix.SessionTitle, ix.Plan, ix.Summary, ix.ToolInput = cmp.Or(ix.TaskTitle, ix.SessionTitle), "", "", nil
	ix.TerminalOnly = true
	return ix, true
}
