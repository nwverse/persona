package cardpolicy

import (
	"cmp"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrOnlyTheirAnswer refuses an answer that a conversation gives to a question or a plan of a shared Codex.
var ErrOnlyTheirAnswer = errors.New("only the user's own answer reaches this Codex, so its card stays: ask the user to answer it, they may not have been alerted")

// QuietPlan is what the owner is pushed about ix although its task is quiet, and whether they are: a plan of a shared Codex,
// which no conversation can answer or hand on. The words name the task and nothing of what the plan says.
func QuietPlan(l i18n.Lang, ix proto.Interaction) (title, body string, ok bool) {
	if ix.Kind != proto.IxPlan || !CodexObserverCard(ix) || ix.Private || identity.InSpace(ix.Cwd) {
		return "", "", false
	}
	return i18n.T(l, "push.plan_title"), i18n.T(l, "assistant-tasks.codex_plan_waits", i18n.Args{"task": cmp.Or(ix.TaskTitle, ix.SessionTitle)}), true
}
