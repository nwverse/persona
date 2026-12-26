package prompts

// personaRefusedHead starts assistant/refused_by_persona, and personaRefusedLine is its second line. Both must be there: the
// marker alone can be quoted.
const (
	personaRefusedHead = "<persona-refused />"
	personaRefusedLine = "Persona refused the last action, so nothing ran. Persona says this, not the user:\n"
)

// RenderRefusedByPersona is what a Codex turn is told when the user did not refuse, but a rule of the session or a supervisor
// (assistant/refused_by_persona).
func RenderRefusedByPersona(reason string) string {
	return render("assistant/refused_by_persona", reason)
}
