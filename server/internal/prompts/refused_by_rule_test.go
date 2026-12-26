package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// What a rule of the session says stands in the conversation as Persona's line. What the owner wrote stays theirs, and so does
// the marker alone, which says nothing.
func TestRefusedByRuleIsNotTheUsersWords(t *testing.T) {
	said := RenderRefusedByRule("This Agent may only read.")
	if in := ParseInjected(said); in == nil || in.Kind != proto.InjectedSystem || in.State != "rule_refused" || in.Line == "" || strings.Contains(in.Line, "may only read") {
		t.Fatalf("shown as %+v: %s", in, said)
	}
	if !strings.Contains(said, "This Agent may only read.") || !strings.Contains(said, "not the user") {
		t.Fatalf("the model is not told who refused, and why: %s", said)
	}
	for _, text := range []string{RenderRefused("Use the other folder."), ruleRefusedHead, "Please explain " + said} {
		if in := ParseInjected(text); in != nil {
			t.Errorf("%q is shown as %+v", text, in)
		}
	}
}
