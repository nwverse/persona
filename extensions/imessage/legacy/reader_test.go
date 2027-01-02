package legacy

import (
	"testing"
)

func TestReaderForPrivacyPreservesNodeAttribution(t *testing.T) {
	t.Setenv("PERSONA_NODE_VIA", "ssh")
	t.Setenv("PERSONA_NODE_PRIVACY_PROGRAM", "/env/should-not-win")

	terminal, err := readerForPrivacy("", "/Applications/Terminal.app")
	if err != nil {
		t.Fatal(err)
	}
	if terminal.Via != "" || terminal.Executable != "/Applications/Terminal.app" {
		t.Fatalf("terminal reader = {Via:%q Executable:%q}, want empty via and Terminal.app", terminal.Via, terminal.Executable)
	}

	same, err := readerForPrivacy("", "/Applications/Terminal.app")
	if err != nil {
		t.Fatal(err)
	}
	if same != terminal {
		t.Fatal("expected cached reader for identical privacy attribution")
	}

	launchd, err := readerForPrivacy("launchd", "/Applications/Persona.app")
	if err != nil {
		t.Fatal(err)
	}
	if launchd == terminal || launchd.Via != "launchd" || launchd.Executable != "/Applications/Persona.app" {
		t.Fatalf("launchd reader = {Via:%q Executable:%q}, want launchd and Persona.app", launchd.Via, launchd.Executable)
	}
}
