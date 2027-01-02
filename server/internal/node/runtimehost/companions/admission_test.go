package companions

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func servingPair(t *testing.T, release <-chan struct{}) *rpc.Peer {
	left, right := net.Pipe()
	p, server := rpc.New("client", left), rpc.New("server", right)
	server.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	go p.Serve(t.Context(), left)
	go server.Serve(t.Context(), right)
	t.Cleanup(func() { left.Close(); right.Close() })
	return p
}

func registerPeer(t *testing.T, dir *runtimeowner.Directory, p *rpc.Peer, h runtimewire.Hello) *runtimeowner.Conn {
	t.Helper()
	c := dir.Add(p)
	if _, err := dir.Hello(c, h, nil, nil); err != nil {
		t.Fatal(err)
	}
	return c
}

// A reconnect arrives while the old peer drains an actual RPC. The new peer
// has its own suspension, which the failed attempt must leave untouched.
func TestTakeoverWhileReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "runtime.sock")
		dir, k := f.reg, f.kiro
		k.begin("child")
		hold := make(chan struct{})
		old := servingPair(t, hold)
		hello := runtimewire.Hello{Runtime: "kiro", Instance: "child"}
		registerPeer(t, dir, old, hello)
		call := make(chan error, 1)
		go func() { call <- old.Call(t.Context(), "work", nil, nil) }()
		synctest.Wait()
		if old.Pending() != 1 {
			t.Fatal("call did not reach the peer")
		}
		ext := dir.Add(nil)
		incoming := runtimewire.Hello{Runtime: "kiro", Instance: "external"}
		result := make(chan error, 1)
		go func() {
			a, err := f.Prepare(t.Context(), runtimeowner.Incoming(ext, incoming))
			defer a.Release()
			if err == nil {
				stale, e := dir.Hello(ext, incoming, nil, &a.claim)
				err = e
				for _, o := range stale {
					o.End(errors.New("replaced"))
				}
			}
			result <- err
		}()
		synctest.Wait()
		if err := old.Call(t.Context(), "next", nil, nil); !errors.Is(err, rpc.ErrSuspended) {
			t.Fatalf("admission while draining: %v", err)
		}
		next := servingPair(t, hold)
		replacement := registerPeer(t, dir, next, hello)
		next.SuspendCalls()
		close(hold)
		if err := <-call; err != nil {
			t.Fatal(err)
		}
		if err := <-result; err == nil {
			t.Fatal("the reconnect inherited an earlier yield")
		}
		synctest.Wait()
		if dir.Runtime("kiro") != replacement || replacement.Ended() || next.Quiescent() {
			t.Fatal("new peer was evicted, closed or resumed")
		}
		if !old.Quiescent() {
			t.Fatal("original peer stayed suspended")
		}
	})
}

func TestAdmissionFailureResumesExactPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "runtime.sock")
		dir, k := f.reg, f.kiro
		k.begin("child")
		hold := make(chan struct{})
		close(hold)
		old, other := servingPair(t, hold), servingPair(t, hold)
		registerPeer(t, dir, old, runtimewire.Hello{Runtime: "kiro", Instance: "child"})
		registerPeer(t, dir, other, runtimewire.Hello{Runtime: "other"})
		other.SuspendCalls()
		ext := dir.Add(nil)
		h := runtimewire.Hello{Runtime: "kiro", Instance: "external"}
		attempt := func() {
			a, err := f.Prepare(t.Context(), runtimeowner.Incoming(ext, h))
			defer a.Release()
			if err != nil {
				t.Fatal(err)
			}
			if old.Quiescent() {
				t.Fatal("old peer not suspended")
			}
			if _, err := dir.Hello(ext, h, func(string) bool { return true }, &a.claim); err == nil {
				t.Fatal("reserved id accepted")
			}
		}
		attempt()
		if err := old.Call(t.Context(), "again", nil, nil); err != nil || other.Quiescent() {
			t.Fatalf("wrong peer resumed: %v", err)
		}
		attempt()
	})
}

// Desktop and OpenCode can both recognize an alias. If the second takeover
// loses TryLock, the first drain still belongs to this attempt.
func TestAdmissionFailureAfterEarlierDrain(t *testing.T) {
	f := newFixture(t, "runtime.sock")
	f.desktop.begin("desk")
	f.opencode.begin("cli")
	reply := make(chan struct{})
	close(reply)
	d, o := servingPair(t, reply), servingPair(t, reply)
	registerPeer(t, f.reg, d, runtimewire.Hello{Runtime: desktopID, Instance: "desk"})
	registerPeer(t, f.reg, o, runtimewire.Hello{Runtime: "opencode", Instance: "cli"})
	first, err := f.Prepare(t.Context(), runtimeowner.Incoming(f.reg.Add(nil), runtimewire.Hello{Runtime: "opencode", Instance: "other"}))
	defer first.Release()
	if err != nil {
		t.Fatal(err)
	}
	func() {
		a, err := f.Prepare(t.Context(), runtimeowner.Incoming(f.reg.Add(nil), runtimewire.Hello{Runtime: "opencode-42", Agent: desktopID, Instance: "other"}))
		defer a.Release()
		if err == nil || d.Quiescent() || o.Quiescent() {
			t.Fatalf("expected two different suspended peers and a conflict, got %v", err)
		}
	}()
	if !d.Quiescent() || o.Quiescent() {
		t.Fatal("release touched another admission's suspension")
	}
}

func TestDesktopAliasRemovesOnlyYieldedHistory(t *testing.T) {
	f := newFixture(t, "runtime.sock")
	f.desktop.begin("builtin")
	reply := make(chan struct{})
	close(reply)
	old := registerPeer(t, f.reg, servingPair(t, reply), runtimewire.Hello{Runtime: desktopID, Instance: "builtin"})
	other := registerPeer(t, f.reg, servingPair(t, reply), runtimewire.Hello{Runtime: "other"})
	f.reg.Claim(old, "old-history")
	f.reg.Claim(other, "unrelated")
	if _, _, ok := f.reg.Belongs("old-history"); !ok {
		t.Fatal("missing initial ownership")
	}
	h := f.reg.Add(nil)
	hello := runtimewire.Hello{Runtime: "custom-desktop", Agent: desktopID, Instance: "external"}
	a, err := f.Prepare(t.Context(), runtimeowner.Incoming(h, hello))
	defer a.Release()
	if err != nil {
		t.Fatal(err)
	}
	claim, _ := a.Registration()
	stale, leases, err := f.reg.RegisterHello(h, hello, nil, claim)
	if err != nil || len(stale) != 1 || stale[0] != old || !slices.Contains(leases, "old-history") {
		t.Fatalf("replaced %v, released %v, error %v", stale, leases, err)
	}
	if _, _, ok := f.reg.Belongs("old-history"); ok {
		t.Fatal("retained old Desktop history")
	}
	if _, _, ok := f.reg.Belongs("unrelated"); !ok {
		t.Fatal("discarded unrelated history")
	}
}

func TestDesktopAliasCannotInheritDrain(t *testing.T) {
	f := newFixture(t, "runtime.sock")
	f.desktop.begin("child")
	reply := make(chan struct{})
	close(reply)
	h := runtimewire.Hello{Runtime: desktopID, Instance: "child"}
	old := registerPeer(t, f.reg, servingPair(t, reply), h)
	ext := f.reg.Add(nil)
	hello := runtimewire.Hello{Runtime: "alt", Agent: desktopID}
	a, err := f.Prepare(t.Context(), runtimeowner.Incoming(ext, hello))
	defer a.Release()
	if err != nil {
		t.Fatal(err)
	}
	if old.Peer().Quiescent() {
		t.Fatal("old child was not suspended")
	}
	next := registerPeer(t, f.reg, servingPair(t, reply), h)
	f.reg.Claim(next, "current")
	claim, _ := a.Registration()
	stale, leases, err := f.reg.RegisterHello(ext, hello, nil, claim)
	if err == nil || len(stale) != 0 || len(leases) != 0 || f.reg.Runtime(desktopID) != next || next.Ended() {
		t.Fatal("reconnected child inherited a drain")
	}
	if _, _, ok := f.reg.Belongs("current"); !ok {
		t.Fatal("successor lost its history")
	}
}

// The cancelled attempt cannot strand the child. A later successful handoff
// must disconnect it once, reject late lists and accept the successor's list.
func TestTakeoverCancellationAndFirstList(t *testing.T) {
	for _, tc := range []struct{ child, external, agent string }{
		{"kiro", "kiro", "kiro"}, {"opencode", "opencode-99", "opencode"}, {desktopID, "alternate", desktopID},
	} {
		t.Run(tc.child, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "runtime.sock")
				switch tc.child {
				case "kiro":
					f.kiro.begin("child")
				case "opencode":
					f.opencode.begin("child")
				case desktopID:
					f.desktop.begin("child")
				}
				hold := make(chan struct{})
				var drops atomic.Int32
				peer := servingPair(t, hold)
				old := f.reg.Open(runtimeowner.NewOpenConn(peer).WithDrop(func() { drops.Add(1) }))
				if _, err := f.reg.Hello(old, runtimewire.Hello{Runtime: tc.child, Instance: "child"}, nil, nil); err != nil {
					t.Fatal(err)
				}
				call := make(chan error, 1)
				go func() { call <- peer.Call(t.Context(), "work", nil, nil) }()
				synctest.Wait()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				incoming := runtimewire.Hello{Runtime: tc.external, Agent: tc.agent, Instance: "external"}
				accept := func(ctx context.Context, h *runtimeowner.Conn) error {
					a, err := f.Prepare(ctx, runtimeowner.Incoming(h, incoming))
					defer a.Release()
					if err != nil {
						return err
					}
					claim, _ := a.Registration()
					stale, err := f.reg.Hello(h, incoming, nil, claim)
					if err != nil {
						return err
					}
					a.Registered()
					for _, c := range stale {
						c.End(errors.New("handover"))
					}
					a.Joined()
					return nil
				}
				aborted := make(chan error, 1)
				go func() { aborted <- accept(ctx, f.reg.Add(nil)) }()
				synctest.Wait()
				if peer.Pending() != 1 || !errors.Is(peer.Call(ctx, "blocked", nil, nil), rpc.ErrSuspended) {
					t.Fatal("old peer kept accepting calls during handoff")
				}
				cancel()
				if err := <-aborted; !errors.Is(err, context.Canceled) {
					t.Fatalf("unexpected admission: %v", err)
				}
				close(hold)
				if err := <-call; err != nil {
					t.Fatal(err)
				}
				if err := peer.Call(t.Context(), "again", nil, nil); err != nil || drops.Load() != 0 {
					t.Fatalf("original peer was not resumed: %v", err)
				}
				next := f.reg.Add(servingPair(t, hold))
				if err := accept(t.Context(), next); err != nil {
					t.Fatal(err)
				}
				if drops.Load() != 1 || !old.Ended() {
					t.Fatalf("old connection stopped %d times", drops.Load())
				}
				push := func(h *runtimeowner.Conn) bool {
					_, ok := f.reg.TakeSessionList(h, runtimeowner.NewListPush([]proto.Session{{SessionID: "owned"}}), nil)
					return ok
				}
				if !push(next) || push(old) {
					t.Fatal("wrong generation can publish a first list")
				}
				f.reg.Remove(old)
				if f.reg.OwnerOf("owned") != next {
					t.Fatal("late disconnect took the new session")
				}
			})
		})
	}
}
