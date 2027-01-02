package runtimeowner

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
)

// c3cLinkRuntime mirrors the node-root linkRuntime fixture at pid 0 without an rpc peer: the prefix and
// listing registry logic under test never sends on the peer.
func c3cLinkRuntime(t *testing.T, d *Directory, hello runtimewire.Hello) *Conn {
	t.Helper()
	h := d.Open(NewOpenConn(nil))
	var claim HelloClaim
	claim.AgyOrigin(false, false)
	if _, _, err := d.RegisterHello(h, hello, nil, &claim); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestAgyDesktopAndRemoteListedAndAssistantPrefixLookup(t *testing.T) {
	reg := New()
	addConn := func(hello runtimewire.Hello, listed bool) *Conn {
		c := c3cLinkRuntime(t, reg, hello)
		if listed {
			reg.SetSessions(c, nil)
		}
		return c
	}

	desktop := addConn(runtimewire.Hello{Runtime: agyDesktopRuntimeID, Agent: agyDesktopRuntimeID, Name: "Antigravity Desktop"}, true)
	remoteHello := runtimewire.Hello{Runtime: "agy-remote", Agent: agyAgent, Name: "Antigravity Remote"}
	remoteHello.Caps.Assistant = true
	remoteHello.Caps.RemoteAgent = true
	remote := addConn(remoteHello, true)

	desktopSID := "desktop-agy-11111111-2222-4333-8444-555555555555"
	remoteSID := "agyr-11111111-2222-4333-8444-555555555555"
	cliSID := "agy-11111111-2222-4333-8444-555555555555"

	if got := reg.ListedByPrefix(desktopSID); len(got) != 1 || got[0] != desktop {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", desktopSID, got, desktop)
	}
	if got := reg.ListedByPrefix(remoteSID); len(got) != 1 || got[0] != remote {
		t.Fatalf("listedByPrefix(%s) = %v, want [%v]", remoteSID, got, remote)
	}
	if got := reg.ListedByPrefix(cliSID); len(got) != 0 {
		t.Fatalf("listedByPrefix(%s) unexpectedly matched %v", cliSID, got)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(remoteSID); !ok || got != remote {
		t.Fatalf("assistantRuntimeByPrefix(%s) = (%v, %v), want (%v, true)", remoteSID, got, ok, remote)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(cliSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", cliSID, got, ok)
	}
	if got, ok := reg.AssistantRuntimeByPrefix(desktopSID); ok || got != nil {
		t.Fatalf("assistantRuntimeByPrefix(%s) unexpectedly matched (%v, %v)", desktopSID, got, ok)
	}
}
