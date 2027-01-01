package scan

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
)

// Only a workspace of the own classic herdr server labelled exactly "Persona ~/" is the home space, the lowest id of
// several; herdr's own "~" (a workspace it opened in the home folder), a named session's (its id qualified) and
// herdr-core's never are.
func TestHomeSpaceIsTheOwnServersPersonaWorkspace(t *testing.T) {
	spaces := []host.Space{{ID: "@work:w1", Label: HomeSpaceLabel}, {ID: "w7", Label: HomeSpaceLabel},
		{ID: "w4", Label: HomeSpaceLabel}, {ID: "w1", Label: "~"}, {ID: "w2", Label: "Persona ~"}, {ID: "w3", Label: "~/"}}
	if got := homeSpaceAmong(&classic.Host{}, spaces); got != "w4" {
		t.Errorf("home space = %q, want w4", got)
	}
	for _, s := range []host.Space{{ID: "@work:w1", Label: HomeSpaceLabel}, {ID: "w1", Label: "~"}} {
		if HomeSpaceCandidate(&classic.Host{}, s) {
			t.Errorf("%+v was taken for the home space", s)
		}
	}
	if got := homeSpaceAmong(&termherdr.CoreHost{}, spaces); got != "" {
		t.Errorf("herdr-core home space = %q", got)
	}
}

// A label the node is given for a workspace is never the home space's: exactly "Persona ~/" loses its last "/"; every
// other label is kept as it is.
func TestOrdinarySpaceLabelIsNeverTheHomeSpaces(t *testing.T) {
	for _, c := range [][2]string{{HomeSpaceLabel, "Persona ~"}, {"~", "~"}, {"Persona ~", "Persona ~"}, {"proj", "proj"},
		{" Persona ~/", " Persona ~/"}, {"", ""}} {
		if got := OrdinarySpaceLabel(c[0]); got != c[1] || HomeSpaceCandidate(&classic.Host{}, host.Space{ID: "w1", Label: got}) {
			t.Errorf("OrdinarySpaceLabel(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}
