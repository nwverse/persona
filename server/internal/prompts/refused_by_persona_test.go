package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// What a rule of the session or a supervisor says stands in the conversation as Persona's line. What the owner wrote stays theirs, and so does
// the marker alone, which says nothing.
func TestRefusedByPersonaIsNotTheUsersWords(t *testing.T) {
	said := RenderRefusedByPersona("This Agent may only read.")
	if in := ParseInjected(said); in == nil || in.Kind != proto.InjectedSystem || in.State != "refused" || in.Line == "" || strings.Contains(in.Line, "may only read") {
		t.Fatalf("shown as %+v: %s", in, said)
	}
	if !strings.Contains(said, "This Agent may only read.") || !strings.Contains(said, "not the user") {
		t.Fatalf("the model is not told who refused, and why: %s", said)
	}
	if in := ParseInjected(said); !ContinuesOwnWork(in) || !SaidWithinTurn(in) {
		t.Fatal("it stands in the turn that asked and opens nothing")
	}
	for _, text := range []string{RenderRefused("Use the other folder."), personaRefusedHead, personaRefusedHead + "\nWhat does this mean?", "Please explain " + said} {
		if in := ParseInjected(text); in != nil {
			t.Errorf("%q is shown as %+v", text, in)
		}
	}
}
