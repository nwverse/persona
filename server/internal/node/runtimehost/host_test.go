package runtimehost

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func testRuntimeHost(t testing.TB, version, path string) *Host {
	t.Helper()
	dir := filepath.Dir(path)
	logger := log.New(io.Discard, "", 0)
	cfg := NewConfig(dir, logger, runtimeowner.New(), nil, nil, func() []int { return []int{os.Getpid()} })
	cfg.companionConfig = companions.NewConfig(dir, "", "", "", nil, logger)
	return New(version, path, cfg)
}

type testServices struct {
	LocalServices
	engine string
}

func (p testServices) EngineHostOff(id string) bool {
	return runtimeowner.IsEngine(id) && p.engine != "" && p.engine != id
}

type testProofs struct{ Proofs }

func (testProofs) GateReleaser() func([]string)                      { return nil }
func (testProofs) ReadonlyOffer(*runtimeowner.Conn) ([]string, bool) { return nil, true }

type testFlights struct{}

func (testFlights) Invalidate(*runtimeowner.Conn)    {}
func (testFlights) Purge(*runtimeowner.Conn, uint64) {}

type testLists struct{ Lists }

func (testLists) NotifySessions()                     {}
func (testLists) PushLive(string, *proto.SessionLive) {}
func testHub(engine string) *Hub {
	return NewHub(new(Link), nil, "", "", nil, testProofs{}, testLists{}, testServices{engine: engine}, testFlights{})
}
func linkRuntime(t testing.TB, dir *runtimeowner.Directory, peer *rpc.Peer, pid int, hello runtimewire.Hello) *runtimeowner.Conn {
	t.Helper()
	h := dir.Open(runtimeowner.NewOpenConn(peer).WithPID(pid))
	if _, _, err := dir.RegisterHello(h, hello, nil, &runtimeowner.HelloClaim{}); err != nil {
		t.Fatal(err)
	}
	return h
}
func TestRuntimeBindingReplacedOnSameEndpoint(t *testing.T) {
	n := testHub("")
	rh := testRuntimeHost(t, "test", "")
	detach := rh.Attach(n, nil)
	first := rh.hub.Snapshot()
	disconnect := rh.Attach(n, nil)
	detach.Detach()
	if first.Current() || rh.current() != n {
		t.Fatal("obsolete detach removed the replacement")
	}
	disconnect.Detach()
	if rh.current() != nil {
		t.Fatal("stale connection after detach")
	}
}

// The stop traversal covers every driver in registration order.
func TestRuntimeHostBridgeRegistryWiring(t *testing.T) {
	rh := testRuntimeHost(t, "test", "runtime.sock")
	want := []string{cursor.ECursorACPRuntimeID, runtimeextras.AgyDesktopRuntimeID, "kiro", "opencode", "agy", proto.EnginePaseo, proto.EngineOrca, proto.EngineCindy, proto.EngineT3Code}
	var got []string
	rh.bridges.Range(func(e *bridgehub.Entry) bool {
		got = append(got, e.Driver())
		if e.State() == nil || !e.HooksBound() || rh.bridges.MustResolve(bridgehub.LocalKey(e.Driver())) != e {
			t.Fatalf("incomplete registration for %s", e.Driver())
		}
		e.Enable(false)
		e.Stop("wiring test")
		return true
	})
	if !slices.Equal(got, want) {
		t.Fatalf("bridge shutdown order = %v, want %v", got, want)
	}
	for id, state := range map[string]any{cursor.ECursorACPRuntimeID: bridgeState[cursorACPBridgeState](rh, cursor.ECursorACPRuntimeID), proto.EnginePaseo: bridgeState[paseoBridge](rh, proto.EnginePaseo), proto.EngineOrca: bridgeState[orcaBridgeState](rh, proto.EngineOrca), proto.EngineCindy: bridgeState[cindyBridgeState](rh, proto.EngineCindy), proto.EngineT3Code: bridgeState[t3codeBridgeState](rh, proto.EngineT3Code)} {
		if rh.bridges.MustResolve(bridgehub.LocalKey(id)).State() != state {
			t.Fatalf("two states for %s", id)
		}
	}
	if _, err := rh.bridges.Resolve(bridgehub.LocalKey("missing")); !errors.Is(err, bridgehub.ErrNotFound) {
		t.Fatalf("missing key error=%v, want bridgehub.ErrNotFound", err)
	}
}

// TestRuntimeHostBridgeShapeIsOneRegistry pins W5-7: one bridgehub.Registry and
// no per-driver bridge fields, so a ninth driver is a table row, not a struct field.
func TestRuntimeHostBridgeShapeIsOneRegistry(t *testing.T) {
	rt := reflect.TypeOf(Host{})
	legacy := map[string]bool{"paseo": true, "orca": true, "cindy": true, "t3code": true, "agy": true, "agyDesktop": true, "opencode": true, "kiro": true, "cursorACP": true}
	registry, old := 0, 0
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Type == reflect.TypeOf(bridgehub.Registry{}) {
			registry++
		}
		if legacy[f.Name] {
			old++
		}
	}
	if registry != 1 || old != 0 {
		t.Fatalf("bridge fields registry=%d legacy=%d, want 1/0", registry, old)
	}
}
