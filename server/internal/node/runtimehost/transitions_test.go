package runtimehost

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// Observe the wire, including the offline edge between two connected epochs.
// Rebinding the same endpoint is deliberately as common as switching endpoints.
func TestHubEpochTraceRapid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The simulated clock has no testing.T deadline.
		rapid.Check(struct{ testing.TB }{t}, func(rt *rapid.T) {
			trace := rapid.SliceOfN(rapid.IntRange(0, 4), 1, 32).Draw(rt, "operations")
			rh := testRuntimeHost(t, "test", "")
			rec := new(hubEventRecorder)
			peer := rpc.New("r", rec)
			defer peer.Close(nil)
			linkRuntime(t, rh.reg, peer, 0, runtimewire.Hello{Runtime: "trace"})
			hubs := [2]*Hub{testHub(proto.EnginePaseo), testHub(proto.EngineHerdr)}
			var history []*Attachment
			var current *Attachment
			var want []bool
			var seq, epoch uint64
			for i, op := range trace {
				switch op {
				case 0, 1:
					if current != nil {
						want = append(want, false)
					}
					current = rh.Attach(hubs[op], nil)
					history = append(history, current)
					seq++
					epoch++
					want = append(want, true)
				case 2, 3, 4:
					if len(history) == 0 {
						continue
					}
					a := history[0]
					if op == 3 {
						a = history[len(history)-1]
					}
					if op == 4 {
						a = history[i%len(history)]
					}
					a.Detach()
					if a == current {
						current = nil
						seq++
						want = append(want, false)
					}
				}
				synctest.Wait()
				got := rh.notices()
				if got.HubSeq != seq || got.HubEpoch != epoch || got.Connected != (current != nil) || !slices.Equal(rec.snapshot(), want) {
					rt.Fatalf("step %d, notices %+v, wire %v, want seq %d epoch %d wire %v", i, got, rec.snapshot(), seq, epoch, want)
				}
				for _, a := range history {
					if (a.Watches() != nil) != (a == current) {
						rt.Fatalf("step %d, wrong watch owner", i)
					}
				}
			}
		})
	})
}

func TestDelayedKeepFromOldBinding(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	hub := testHub("")
	previous := rh.Attach(hub, nil)
	previous.SetKeep(nil)
	if seq := rh.notices().KeepSeq; seq != 1 {
		t.Fatalf("initial empty keep seq=%d", seq)
	}
	pending := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); <-pending; previous.SetKeep([]string{"stale"}); previous.Detach() }()
	ids := []string{"current"}
	next := rh.Attach(hub, ids)
	ids[0] = "changed by caller"
	close(pending)
	<-done
	next.SetKeep([]string{"current"})
	if got := rh.notices(); got.KeepSeq != 2 || !slices.Equal(got.Keep, []string{"current"}) || !got.Connected {
		t.Fatalf("current keep replaced: %+v", got)
	}
	next.SetKeep(nil)
	next.Detach()
	next.SetKeep([]string{"late"})
	if got := rh.notices(); got.Connected || got.KeepSeq != 3 || len(got.Keep) != 0 {
		t.Fatalf("detached keep accepted: %+v", got)
	}
}

func TestDaemonReservationDuringHello(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	const name = "acme"
	h := rh.reg.Add(nil)
	hello := runtimewire.Hello{Runtime: name}
	entered, granted := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, err := rh.reg.RegisterHello(h, hello, func(id string) bool {
			close(entered)
			<-granted
			return rh.Reserved(id)
		}, nil)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("no reservation check: %v", err)
	}
	// A reload takes only the daemon lock. It need not wait for directory admission.
	rh.dmu.Lock()
	rh.daemons = map[string]*daemonRun{name: {cfg: daemonConfig{ID: name}}}
	rh.dmu.Unlock()
	close(granted)
	if err := <-done; runtimeextras.RPCCode(err) != "runtime_conflict" || h.Facts().Ready() {
		t.Fatalf("reserved local hello: %v ready=%v", err, h.Facts().Ready())
	}
	raw := json.RawMessage(`{"runtime":"acme"}`)
	if _, err := rh.Request(t.Context(), h, runtimeextras.MethodRuntimeHello, raw); runtimeextras.RPCCode(err) != "runtime_conflict" {
		t.Fatalf("host omitted reservation: %v", err)
	}
	daemon := rh.reg.Open(runtimeowner.NewOpenConn(nil).WithDaemon(name))
	if _, err := rh.registerRuntime(t.Context(), daemon, hello); err != nil || rh.reg.Runtime(name) != daemon {
		t.Fatalf("daemon failed to claim reserved name: %v", err)
	}
}

func TestDaemonCannotClaimCodex(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	h := rh.reg.Open(runtimeowner.NewOpenConn(nil).WithDaemon("acme"))
	if _, err := rh.registerRuntime(t.Context(), h, runtimewire.Hello{Runtime: "acme"}); err != nil {
		t.Fatal(err)
	}
	rh.claimCodex(h, []codexclaims.Claim{{Home: "/"}})
	if held := rh.reg.HeldCodexClaims(); len(held) != 0 {
		t.Fatalf("a daemon claimed %v", held)
	}
}

func TestLeaseReleaseCancelledBySameInstance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rh := testRuntimeHost(t, "test", "")
		defer rh.Stop()
		var released []string
		rh.releaseGates = func(ids []string) { released = append(released, ids...) }
		hello := runtimewire.Hello{Runtime: "example", Instance: "one"}
		old := linkRuntime(t, rh.reg, nil, 0, hello)
		rh.reg.SetSessions(old, []proto.Session{{SessionID: "owned"}})
		rh.scheduleSessionGateRelease(old, osproc.ProcIdentity{}, rh.reg.Remove(old))
		if rh.pendingReleases[hello.Runtime] == nil {
			t.Fatal("disconnect did not arm release")
		}
		next := rh.reg.Add(nil)
		if _, err := rh.registerRuntime(t.Context(), next, hello); err != nil {
			t.Fatal(err)
		}
		if rh.pendingReleases[hello.Runtime] != nil {
			t.Fatal("reconnect left release pending")
		}
		<-time.After(2 * runtimeLeaseDisconnectGrace)
		synctest.Wait()
		if !next.Facts().Ready() || len(released) != 0 {
			t.Fatalf("successor lost registration or leases: %v", released)
		}
	})
}

// A reply and a session list already in flight at replacement must not
// reintroduce a transcript grant or change the new owner's history.
func TestReplacementRejectsLateReportAndClaim(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	hello := runtimewire.Hello{Runtime: "local", Instance: "same-process"}
	old := linkRuntime(t, rh.reg, nil, 0, hello)
	gen := old.CurrentProfileGen()
	rows := []proto.Session{{SessionID: "current"}}
	if _, ok := rh.reg.TakeSessionList(old, runtimeowner.NewListPush(rows), nil); !ok {
		t.Fatal("active list refused")
	}
	next := linkRuntime(t, rh.reg, nil, 0, hello)
	if _, ok := rh.reg.TakeSessionList(next, runtimeowner.NewListPush(slices.Clone(rows)), nil); !ok {
		t.Fatal("successor list refused")
	}
	if _, err := rh.reg.ClaimAtGen(old, "late", false, gen); err == nil {
		t.Fatal("a late claim from a replaced connection succeeded")
	}
	if _, _, known := rh.reg.Belongs("late"); known {
		t.Fatal("stale reply created history")
	}
	grant := runtimewire.RowExtras{UnlistedSaid: true, Unlisted: map[string]bool{"revoked": true}}
	if _, ok := rh.reg.TakeSessionList(old, runtimeowner.NewListPush(rows).WithExtras(&grant), nil); ok || rh.reg.UnlistedTranscripts()["revoked"] {
		t.Fatal("old list restored a revoked transcript grant")
	}
	if released := rh.reg.Remove(old); len(released) != 0 || rh.reg.OwnerOf("current") != next {
		t.Fatalf("old disconnect released a successor's sessions: %v", released)
	}
	if _, err := rh.reg.ClaimAtGen(next, "late", false, next.CurrentProfileGen()); err != nil {
		t.Fatalf("successor claim rejected: %v", err)
	}
}

type disconnectLists struct {
	testLists
	started, finish chan struct{}
}

func (l disconnectLists) NotifySessions() {
	close(l.started)
	<-l.finish
}

func TestBridgeShutdownWaitsForDisconnectNotification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rh := testRuntimeHost(t, "test", "")
		manager := testHub("")
		lists := disconnectLists{started: make(chan struct{}), finish: make(chan struct{})}
		manager.lists = lists
		rh.Attach(manager, nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		child := rh.bridgePipe(ctx, cancel)
		_ = child.Close()
		<-lists.started
		done := make(chan struct{})
		go func() {
			rh.WaitDone()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Error("host returned while the manager was still receiving a disconnect")
		default:
		}
		close(lists.finish)
		<-done
	})
}
