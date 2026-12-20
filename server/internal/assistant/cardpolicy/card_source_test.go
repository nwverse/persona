package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNamesCardSource(t *testing.T) {
	// Two computers, each known by an id, an older alias of that id and a display name.
	machineID := func(m string) string {
		switch m {
		case "mac", "mac-old", "Mac":
			return "mac"
		case "server", "Server":
			return "server"
		}
		return m
	}
	ix := proto.Interaction{ID: "ix_1", MachineID: "mac-old", SessionID: "a1b2c3d4-0000-7000-8000-000000000001", Kind: proto.IxPermission}
	for _, tc := range []struct {
		name, machine, session string
		want                   bool
	}{
		{"machine id and full session", "mac", ix.SessionID, true},
		{"card's own machine id", "mac-old", ix.SessionID, true},
		{"machine name and eight-character prefix", "Mac", "a1b2c3d4", true},
		{"padded arguments", " mac ", " " + ix.SessionID + " ", true},
		{"no machine, full session", "", ix.SessionID, true},
		{"longer prefix", "mac", "a1b2c3d4-0000", true},
		{"prefix shorter than eight characters", "mac", "a1b2c3d", false},
		{"no session", "mac", "", false},
		{"another session", "mac", "a1b2c3d4-0000-7000-8000-000000000002", false},
		{"a prefix that is not the card's", "mac", "a1b2c3d5", false},
		{"the session with a suffix", "mac", ix.SessionID + "0", false},
		{"another computer", "server", ix.SessionID, false},
		{"another computer by name", "Server", "a1b2c3d4", false},
		{"an unknown computer", "laptop", ix.SessionID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NamesCardSource(ix, tc.machine, tc.session, machineID); got != tc.want {
				t.Fatalf("NamesCardSource(%q, %q) = %v, want %v", tc.machine, tc.session, got, tc.want)
			}
		})
	}
	sessionless := ix
	sessionless.SessionID = ""
	if NamesCardSource(sessionless, "mac", "", machineID) || NamesCardSource(sessionless, "", "", machineID) {
		t.Fatal("a sessionless card's source was named")
	}
}
