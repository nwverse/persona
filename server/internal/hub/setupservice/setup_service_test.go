package setupservice

import (
	"strings"
	"testing"
)

// The socket unit is hub-systemd.sh's (keep the two in step); FreeBind only with an address-bound listener.
func TestHubUnitsMatchHubSystemd(t *testing.T) {
	want := "[Unit]\nDescription=Persona hub's listening sockets (docs/operations/hub-restart.md)\n\n[Socket]\nListenStream=18660\nListenStream=18662\n" +
		"Backlog=4096\nNoDelay=true\nService=personad.service\n\n[Install]\nWantedBy=sockets.target\n"
	if got := HubSocketUnit([]string{":18660", ":18662"}); got != want {
		t.Fatalf("socket:\n%s", got)
	}
	svc := HubServiceUnit("/home/someone/.persona", false, true, false)
	for _, line := range []string{"Description=Persona hub (personad)", `ExecStart="/home/someone/.persona/bin/personad" hub`, "Wants=personad.socket", `Environment="PERSONA_HOME=/home/someone/.persona"`, "Restart=always"} {
		if !strings.Contains(svc, line+"\n") {
			t.Fatalf("no %q in:\n%s", line, svc)
		}
	}
	// hub-systemd.sh's for a unit that runs persona-hub.
	svc = HubServiceUnit("/home/someone/.persona", true, true, false)
	for _, line := range []string{"Description=Persona hub (persona-hub)", `ExecStart="/home/someone/.persona/bin/persona-hub" run`, "Wants=personad.socket"} {
		if !strings.Contains(svc, line+"\n") {
			t.Fatalf("no %q in:\n%s", line, svc)
		}
	}
}
