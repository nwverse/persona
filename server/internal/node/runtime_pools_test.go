//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"io"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime's runtime.pools push is kept per connection and reported with its launchers; a malformed pool, an
// update-only connection, one that has not said hello and a superseded one report nothing.
func TestRuntimePoolsReportedWithLaunchers(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	rh.Logger().SetOutput(io.Discard)
	h := linkRuntime(t, rh.Directory(), nil, 0, runtimewire.Hello{
		Runtime:   "agy",
		Name:      "Antigravity",
		Launcher:  "agy",
		Launchers: []runtimewire.Launcher{{Name: "agy"}, {Name: "agy-pro"}},
	})

	if got := rh.Directory().RuntimePools(); got != nil {
		t.Fatalf("before any push = %+v, want none", got)
	}
	rh.Event(h, "runtime.pools", json.RawMessage(`{"pools":[
		{"name":"shared","limit":4,"busy":4,"waiting":1},
		{"name":"","limit":2,"busy":0},
		{"name":"bad-limit","limit":0,"busy":0},
		{"name":"bad-count","limit":2,"busy":-1}]}`))
	want := []proto.RuntimePool{{Runtime: "agy", Name: "shared", Launchers: []string{"agy", "agy-pro"}, Limit: 4, Busy: 4, Waiting: 1}}
	got := rh.Directory().RuntimePools()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pools = %+v, want %+v", got, want)
	}
	if !got[0].Full() {
		t.Fatal("a pool with busy+waiting at its limit is full")
	}

	rh.Event(h, "runtime.pools", json.RawMessage(`{"pools":[{"name":"shared","limit":4,"busy":1}]}`))
	if got := rh.Directory().RuntimePools(); len(got) != 1 || got[0].Busy != 1 || got[0].Full() {
		t.Fatalf("after a freed slot = %+v", got)
	}

	upd := rh.Directory().Add(nil)
	if !rh.Directory().GrantUpdateOnly(upd, runtimewire.Hello{Runtime: "upd", Package: &runtimewire.HelloPackage{Name: "pkg"}}) {
		t.Fatal("grantUpdateOnly failed on fresh connection")
	}
	rh.Event(upd, "runtime.pools", json.RawMessage(`{"pools":[{"name":"u","limit":1,"busy":1}]}`))
	rh.Directory().SetPools(upd, []runtimereg.PoolReport{{Name: "u", Limit: 1, Busy: 1}})
	for _, p := range rh.Directory().RuntimePools() {
		if p.Runtime == "upd" {
			t.Fatalf("an update-only connection reported pool %+v", p)
		}
	}

	newer := linkRuntime(t, rh.Directory(), nil, 0, runtimewire.Hello{Runtime: "agy", Name: "Antigravity", Launcher: "agy"})
	rh.Directory().SetPools(newer, []runtimereg.PoolReport{{Name: "shared", Limit: 8, Busy: 2}})
	if got := rh.Directory().RuntimePools(); len(got) != 1 || got[0].Limit != 8 {
		t.Fatalf("the newest connection of a runtime wins: %+v", got)
	}

	daemon := linkDaemon(t, rh.Directory(), nil, "remote", runtimewire.Hello{Runtime: "remote", Launcher: "remote"})
	rh.Event(daemon, "runtime.pools", json.RawMessage(`{"pools":[{"name":"p","limit":1,"busy":1}]}`))
	rh.Directory().SetPools(daemon, []runtimereg.PoolReport{{Name: "p", Limit: 1, Busy: 1}})
	for _, p := range rh.Directory().RuntimePools() {
		if p.Runtime == "remote" {
			t.Fatalf("a daemon's pools are another computer's: %+v", p)
		}
	}

	early := rh.Directory().Add(nil)
	rh.Directory().SetPools(early, []runtimereg.PoolReport{{Name: "p", Limit: 1}})
	rh.Event(early, "runtime.pools", json.RawMessage(`{"pools":[{"name":"p","limit":1,"busy":1}]}`))
	for _, p := range rh.Directory().RuntimePools() {
		if p.Runtime == "other" {
			t.Fatalf("a runtime before hello reports %+v", p)
		}
	}
}

// The validate-and-bound rule moved with cleanRuntimePools to
// node/agentexec/runtimereg (pools_rules_whitebox_test.go). The nil-registry guard
// stays here because it exercises the root registry receiver.
func TestRuntimePoolsNilRegistryReportsNone(t *testing.T) {
	var nilReg *runtimeowner.Directory
	if nilReg.RuntimePools() != nil {
		t.Fatal("a node without a registry reports no pools")
	}
}
