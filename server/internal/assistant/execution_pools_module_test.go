package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// needsPoolsModule skips a test of the pools themselves in a build without the execution-pools module
// (persona_without_execution_pools, persona_core_only), where every pool surface is off.
func needsPoolsModule(t testing.TB) {
	t.Helper()
	for _, m := range kernel.Builtin() {
		if m.Info().ID == executionPoolsModule {
			return
		}
	}
	t.Skip("the execution-pools module is not in this build")
}

// withOptIn is the switched-off list ReadModuleSwitch returns for disabled on a switch that enables nothing.
func withOptIn(disabled ...string) []string {
	return append(slices.Clone(disabled), modapi.OptInModules()...)
}

// The execution pools module is opt-in: a new hub runs without it, the enabled list turns it on, and a disabled
// list never turns an opt-in module on (#18707).
func TestExecutionPoolsModuleIsOptIn(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, []string{executionPoolsModule}) {
		t.Fatalf("new hub switched off %v, want [%s]", got, executionPoolsModule)
	}
	if got := ReadModuleSwitch(ctx, nil, t.Logf); !slices.Equal(got, []string{executionPoolsModule}) {
		t.Fatalf("no store switched off %v, want [%s]", got, executionPoolsModule)
	}
	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{"briefing"}, Enabled: []string{executionPoolsModule}}); err != nil {
		t.Fatal(err)
	}
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, []string{"briefing"}) {
		t.Fatalf("enabled pools switched off %v, want [briefing]", got)
	}

	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{}})
	for raw, want := range map[string]string{
		`{"disabled":[],"enabled":["briefing"]}`:                                   "is not opt-in",
		`{"disabled":["execution-pools"],"enabled":["execution-pools"]}`:           "both disabled and enabled",
		`{"disabled":[],"enabled":["execution-pools","execution-pools"]}`:          "enabled twice",
		`{"disabled":[],"enabled":["execution-pools"]}`:                            "",
		`{"disabled":["glasses"],"enabled":["execution-pools"],"other":"ignored"}`: "",
	} {
		_, err := s.setModuleSwitch(ctx, json.RawMessage(raw))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", raw, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
	}
}

// A hub that saved pools before the module became opt-in keeps it on, and writes that down once, so deleting its last
// pool later does not turn the module off; the owner's disabled list still wins.
func TestSavedPoolsKeepExecutionPoolsOn(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{"briefing"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, execPoolsKey, []map[string]any{{"id": "dev"}}); err != nil {
		t.Fatal(err)
	}
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, []string{"briefing"}) {
		t.Fatalf("hub with saved pools switched off %v, want [briefing]", got)
	}
	var sw ModuleSwitch
	if _, err := st.Setting(ctx, modulesKey, &sw); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sw.Enabled, []string{executionPoolsModule}) || !slices.Equal(sw.Disabled, []string{"briefing"}) {
		t.Fatalf("stored switch = %+v", sw)
	}
	if err := st.PutSetting(ctx, execPoolsKey, []map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if got := ReadModuleSwitch(ctx, st, t.Logf); !slices.Equal(got, []string{"briefing"}) {
		t.Fatalf("after deleting every pool switched off %v, want [briefing]", got)
	}

	// A pools row that cannot be read may hold pools: the module stays on for this start, and nothing is written.
	unread := &memStore{}
	unread.failKey(execPoolsKey, errors.New("database hiccup"))
	if got := ReadModuleSwitch(ctx, unread, t.Logf); len(got) != 0 {
		t.Fatalf("unreadable pools row switched off %v, want nothing", got)
	}
	if found, err := unread.Setting(ctx, modulesKey, &ModuleSwitch{}); err != nil || found {
		t.Fatalf("unreadable pools row wrote the switch (found %v, %v)", found, err)
	}

	off := &memStore{}
	if err := off.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: []string{executionPoolsModule}}); err != nil {
		t.Fatal(err)
	}
	if err := off.PutSetting(ctx, execPoolsKey, []map[string]any{{"id": "dev"}}); err != nil {
		t.Fatal(err)
	}
	if got := ReadModuleSwitch(ctx, off, t.Logf); !slices.Equal(got, []string{executionPoolsModule}) {
		t.Fatalf("owner-disabled pools switched off %v, want [%s]", got, executionPoolsModule)
	}
}

// Without the module the pools are gone from every surface, and the saved ones stay stored.
func TestExecutionPoolsOffWithoutTheModule(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	saved := []map[string]any{{"id": "dev"}}
	if err := st.PutSetting(ctx, execPoolsKey, saved); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub().withMachine(), Store: func() Store { return st }, Logf: testLogf(t), Modules: []modapi.Module{}})
	if s.poolsOn() {
		t.Fatal("pools on without the module")
	}
	for _, path := range []string{"/api/v1/execution/pools", "/api/v1/execution/pools/dev", "/api/v1/execution/topology"} {
		if code, raw := launcherCall(t, s, "GET", path, ""); code != 404 || !strings.Contains(raw, "execution-pools module") {
			t.Errorf("GET %s = %d %s, want 404 saying the module is off", path, code, raw)
		}
	}
	if err := s.applyTaskPool(ctx, &PlanTask{Pool: "dev"}); err != errPoolsOff {
		t.Errorf("task pool = %v, want errPoolsOff", err)
	}
	if err := s.applyTaskPool(ctx, &PlanTask{}); err != nil {
		t.Errorf("task without a pool = %v", err)
	}
	caps := []string{assistantwire.CapabilityExecutionPools, assistantwire.CapabilityEntityLinks, assistantwire.CapabilityExecutionPoolReserve}
	if got := withPools(slices.Clone(caps), s); !slices.Equal(got, []string{assistantwire.CapabilityEntityLinks}) {
		t.Errorf("hello capabilities without pools = %v", got)
	}
	if got := withPools(slices.Clone(caps), nil); !slices.Equal(got, []string{assistantwire.CapabilityEntityLinks}) {
		t.Errorf("hello capabilities before the service = %v", got)
	}
	var kept []map[string]any
	if _, err := st.Setting(ctx, execPoolsKey, &kept); err != nil || len(kept) != 1 {
		t.Errorf("saved pools = %v (%v), want kept", kept, err)
	}

	needsPoolsModule(t)
	on, _ := launcherTestService(t)
	if !on.poolsOn() {
		t.Fatal("pools off with every module loaded")
	}
	if got := withPools(slices.Clone(caps), on); !slices.Equal(got, caps) {
		t.Errorf("hello capabilities with pools = %v", got)
	}
}
