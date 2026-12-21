//go:build !windows || !focuslab

package node

import "testing"

func TestPrivateOutboxDisabled(t *testing.T) {
	n := &Node{}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", "")
	if _, handled, err := n.focusHold("session.send", "s", "x", sendOpts{}, false, nil); handled || err != nil {
		t.Fatal("ordinary send intercepted without a binding")
	}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", t.TempDir())
	if _, handled, err := n.focusHold("session.send", "s", "x", sendOpts{}, false, nil); !handled || err == nil {
		t.Fatal("configured privacy fell through to ordinary send")
	}
	if _, err := n.focusControl("s", nil); err == nil {
		t.Fatal("unsupported control reported success")
	}
}
