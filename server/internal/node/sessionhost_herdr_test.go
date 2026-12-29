//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// Pure SessionHost, cursor/stream and handover-snapshot white-box tests moved to
// server/internal/node/agentexec/termhost/herdr/session_host_test.go. This file
// keeps the Node-side registration/wiring checks (*herdrHost, (*Node).handoverHerdr,
// handoverWriteHosts, PTYHandoverSupported and SetHandoverTargetPTY).

type ptyTestStdioHost struct{ entries []sessionhost.Hosted }

func (h ptyTestStdioHost) Kind() sessionhost.Kind { return sessionhost.KindStdio }
func (h ptyTestStdioHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("not here")
}
func (h ptyTestStdioHost) List(context.Context) ([]sessionhost.Hosted, error) {
	return slices.Clone(h.entries), nil
}
func (h ptyTestStdioHost) Attach(context.Context, sessionhost.Ref, sessionhost.Cursor) (sessionhost.Stream, error) {
	return ptyTestNopStream{}, nil
}
func (h ptyTestStdioHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}
func (h ptyTestStdioHost) Probe(context.Context, sessionhost.Ref) (sessionhost.Health, error) {
	return sessionhost.Health{Alive: true}, nil
}
func (h ptyTestStdioHost) Release(context.Context, sessionhost.Ref, string) error { return nil }

type ptyTestNopStream struct{}

func (ptyTestNopStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	<-ctx.Done()
	return sessionhost.Frame{}, ctx.Err()
}
func (ptyTestNopStream) Write(context.Context, sessionhost.Input) error { return nil }
func (ptyTestNopStream) Close() error                                   { return nil }

type ptyTestSpawner struct{}

func (ptyTestSpawner) Spawn(context.Context, sessionhost.Snapshot) error { return nil }
func (ptyTestSpawner) Rollback(context.Context, sessionhost.Snapshot, sessionhost.Report) error {
	return nil
}

type ptyTestLocker struct{}

func (ptyTestLocker) Freeze(context.Context) error { return nil }
func (ptyTestLocker) Thaw()                        {}

func TestHandoverSessionHostsRegistersHerdrOnlyWhenDriven(t *testing.T) {
	stdio := ptyTestStdioHost{}
	if hosts := termherdr.HandoverHosts(stdio, nil); len(hosts) != 1 || hosts[0].Kind() != sessionhost.KindStdio {
		t.Fatalf("without herdr: %d hosts", len(hosts))
	}
	if ptyHostOver(nil, true) != nil {
		t.Fatal("a pty host without a herdr host")
	}
	pty := ptyHostOver(&herdrHost{}, true)
	if pty == nil || !pty.Optional() {
		t.Fatalf("pty host over herdr = %+v, want an optional one", pty)
	}
	hosts := termherdr.HandoverHosts(stdio, pty)
	if len(hosts) != 2 || hosts[0].Kind() != sessionhost.KindStdio || hosts[1].Kind() != sessionhost.KindPTY {
		t.Fatalf("with herdr: %d hosts", len(hosts))
	}
	if _, err := handover.New(handover.NewStore(t.TempDir()), hosts, ptyTestSpawner{}, ptyTestLocker{}); err != nil {
		t.Fatalf("a coordinator over the registered hosts: %v", err)
	}
	var n *Node
	if hosts := handoverWriteHosts(stdio, n.handoverHerdr()); len(hosts) != 1 {
		t.Fatalf("a node without herdr writes with %d hosts", len(hosts))
	}
}

func TestNodeUpdateCheckSaysPTYHandover(t *testing.T) {
	b, err := json.Marshal(nodeupdate.Check{Version: "v2", PTYHandover: PTYHandoverSupported})
	if err != nil || !strings.Contains(string(b), `"pty_handover":true`) {
		t.Fatalf("check = %s, %v", b, err)
	}
	if b, _ := json.Marshal(nodeupdate.Check{Version: "v1"}); strings.Contains(string(b), "pty_handover") {
		t.Fatalf("an image without it says %s", b)
	}
	var old nodeupdate.Check
	if err := json.Unmarshal([]byte(`{"version":"v1","os":"linux","arch":"amd64"}`), &old); err != nil || old.PTYHandover {
		t.Fatalf("an older image's check = %+v, %v; want pty_handover false", old, err)
	}
	SetHandoverTargetPTY(false)
	t.Cleanup(func() { SetHandoverTargetPTY(false) })
	SetHandoverTargetPTY(true)
	if !termherdr.HandoverTargetPTY() {
		t.Fatal("the target's pty_handover was not recorded")
	}
}
