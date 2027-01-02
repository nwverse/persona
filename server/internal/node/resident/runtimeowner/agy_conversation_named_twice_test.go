package runtimeowner

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// c3cLinkRuntimeConn mirrors the node-root linkRuntime fixture at pid 0 with no rpc peer.
func c3cLinkRuntimeConn(t *testing.T, d *Directory, hello runtimewire.Hello) *Conn {
	t.Helper()
	h := d.Open(NewOpenConn(nil))
	var claim HelloClaim
	claim.AgyOrigin(false, false)
	if _, _, err := d.RegisterHello(h, hello, nil, &claim); err != nil {
		t.Fatal(err)
	}
	return h
}

// c3cLinkDaemon mirrors the node-root linkDaemon fixture (a daemon connection dialed by the node).
func c3cLinkDaemon(t *testing.T, d *Directory, daemon string, hello runtimewire.Hello) *Conn {
	t.Helper()
	if hello.Runtime == "" {
		hello.Runtime = daemon
	}
	h := d.Open(NewOpenConn(nil).WithDaemon(daemon))
	var claim HelloClaim
	claim.AgyOrigin(false, false)
	if _, _, err := d.RegisterHello(h, hello, nil, &claim); err != nil {
		t.Fatal(err)
	}
	return h
}

// Two runtime sessions naming one Antigravity conversation pick the live one, then the newest UpdatedAt, then the
// lower session id, deterministically across map iterations. Daemon and agy companion connections are ignored.
func TestAgyConversationNamedTwice(t *testing.T) {
	const conv = "2586fbd7-0a15-45b4-88d9-c9900c30a2f9"
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	reg := New()
	h := c3cLinkRuntimeConn(t, reg, runtimewire.Hello{Runtime: "paseo", Name: "Paseo"})
	list := []proto.Session{
		{SessionID: "paseo-a", Status: proto.StatusOffline, UpdatedAt: at.Add(time.Hour)},
		{SessionID: "paseo-b", Status: proto.StatusIdle, UpdatedAt: at},
		{SessionID: "paseo-c", Status: proto.StatusIdle, UpdatedAt: at},
		{SessionID: "paseo-d", Status: proto.StatusWorking, UpdatedAt: at.Add(time.Minute)},
	}
	reg.SetSessions(h, list)

	// Daemon and agy companion connections naming the same conversation must be ignored.
	daemon := c3cLinkDaemon(t, reg, "remote", runtimewire.Hello{Runtime: "remote", Name: "Remote"})
	reg.TakeSessionList(daemon, NewListPush(
		[]proto.Session{{SessionID: "remote.s1", Status: proto.StatusWorking, UpdatedAt: at.Add(2 * time.Hour)}},
	).WithExtras(&runtimewire.RowExtras{AgyConversations: map[string]string{"remote.s1": conv}}), nil)

	agyConn := c3cLinkRuntimeConn(t, reg, runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent})
	reg.TakeSessionList(agyConn, NewListPush(
		[]proto.Session{{SessionID: "agy-self", Status: proto.StatusWorking, UpdatedAt: at.Add(3 * time.Hour)}},
	).WithExtras(&runtimewire.RowExtras{AgyConversations: map[string]string{"agy-self": conv}}), nil)

	for _, c := range []struct {
		name     string
		named    []string
		want     string
		wantLive bool
	}{
		{"none", nil, "", false},
		{"offline only", []string{"paseo-a"}, "paseo-a", false},
		{"live beats newer offline", []string{"paseo-a", "paseo-b"}, "paseo-b", true},
		{"newer live beats older live", []string{"paseo-b", "paseo-d"}, "paseo-d", true},
		{"lower id breaks ties", []string{"paseo-c", "paseo-b"}, "paseo-b", true},
		{"unlisted session ignored", []string{"paseo-gone", "paseo-a"}, "paseo-a", false},
	} {
		m := map[string]string{}
		for _, id := range c.named {
			m[id] = conv
		}
		reg.TakeSessionList(h, NewListPush(list).WithExtras(&runtimewire.RowExtras{AgyConversations: m}), nil)
		for range 20 {
			got := reg.AgyConversations()[conv]
			if got.Session != c.want || got.Live != c.wantLive {
				t.Fatalf("%s: got %+v, want {session:%q live:%v}", c.name, got, c.want, c.wantLive)
			}
		}
	}
	if (*Directory)(nil).AgyConversations() != nil {
		t.Fatal("nil registry returned claims")
	}
}
