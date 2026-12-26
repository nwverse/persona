package prompts

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// RefusalID starts the client id that assistant/refused_by_persona goes to Codex with. Codex keeps the id of a message in its
// record, and gives one to each message typed in its own terminal. So the id says whose a line is; its words can be anybody's.
const RefusalID = "persona-refused:"

const (
	personaRefusedHead = "<persona-refused />\nPersona refused the last action, so nothing ran. Persona says this, not the user:\n"
	refusedHead        = "（没有执行）"                                 // i18n-ignore: assistant/refused, in the conversations of older versions
	boundaryHead       = "Blocked by task boundary_constraints (" // taskboundary's own words
)

// ruleWords are the sentences with which a read-only session refuses.
var ruleWords = i18n.NewCatalogMatcher(func(key string) bool { return strings.HasPrefix(key, "node-dispatch-readonly.deny_") })

// RenderRefusedByPersona is what a Codex turn is told when the user did not refuse, but a rule of the session or a supervisor
// (assistant/refused_by_persona).
func RenderRefusedByPersona(reason string) string {
	return render("assistant/refused_by_persona", reason)
}

// SaidByPersona says whether a user message in a Codex conversation is Persona's word on a refused action. clientID is the id that
// Codex kept with it. A message without one is Persona's only when it is, whole, what Persona writes, and does not open its turn:
// versions before the id sent a rule's words like that, and in the form of the owner's (assistant/refused).
func SaidByPersona(text, clientID string, opensTurn bool) bool {
	if clientID != "" || opensTurn {
		return strings.HasPrefix(clientID, RefusalID)
	}
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, personaRefusedHead) {
		return true
	}
	reason, old := strings.CutPrefix(text, refusedHead)
	return old && (strings.HasPrefix(reason, boundaryHead) || ruleWords.Key(reason) != "")
}
