package agy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlanEnsure(t *testing.T) {
	const off = "agy-hooks.off"
	t.Setenv("PATH", t.TempDir()) // no agy on it
	here, optedOut := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(optedOut, off), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(t.TempDir(), "antigravity-cli")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	usual := EnsureFacts{Dir: here, Bin: "/opt/personad", Home: "/home/example", OffFile: off, DataRoot: data}
	for name, tc := range map[string]struct {
		change           func(*EnsureFacts)
		reconcile, sweep bool
	}{
		"at start":              {func(*EnsureFacts) {}, true, true},
		"before a launch":       {func(f *EnsureFacts) { f.Launch = true }, true, false},
		"the entries taken out": {func(f *EnsureFacts) { f.Dir = optedOut }, false, true},
		"no program of its own": {func(f *EnsureFacts) { f.Bin = "" }, false, true},
		"a scoped node":         {func(f *EnsureFacts) { f.SessionScope = true }, false, false},
		"no home directory":     {func(f *EnsureFacts) { f.Home = "" }, true, false},
		"agy is not here":       {func(f *EnsureFacts) { f.DataRoot = filepath.Join(here, "none", "data") }, false, false},
		"launched all the same": {func(f *EnsureFacts) { f.DataRoot, f.Launch = filepath.Join(here, "none", "data"), true }, true, false},
	} {
		f := usual
		tc.change(&f)
		if got := PlanEnsure(f); got.Reconcile != tc.reconcile || got.Sweep != tc.sweep {
			t.Errorf("%s: reconcile %v, sweep %v; want %v, %v", name, got.Reconcile, got.Sweep, tc.reconcile, tc.sweep)
		}
	}
}

func TestDecidePane(t *testing.T) {
	owned, foreign := PaneRow{Agent: AgentName, Owned: true}, PaneRow{Agent: "claude", Owned: true}
	for name, tc := range map[string]struct {
		f    PaneFacts
		want PaneVerdict
	}{
		"nothing known":                          {PaneFacts{}, PaneProbe},
		"a launch whose row is not there yet":    {PaneFacts{CallerID: "s", CallerOwnsLaunch: true}, PaneAllow},
		"a launch of agy":                        {PaneFacts{CallerID: "s", CallerOwnsLaunch: true, CallerFound: true, CallerAgent: AgentName}, PaneAllow},
		"a launch whose agent is not known":      {PaneFacts{CallerID: "s", CallerOwnsLaunch: true, CallerFound: true}, PaneProbe},
		"a launch that runs another CLI now":     {PaneFacts{CallerID: "s", CallerOwnsLaunch: true, CallerFound: true, CallerAgent: "claude", HostRows: []PaneRow{foreign}}, PaneDeny},
		"a session the person started":           {PaneFacts{CallerID: "s", CallerFound: true, CallerAgent: AgentName}, PaneProbe},
		"a terminal opened for an agent":         {PaneFacts{AgentTerms: "s"}, PaneAllow},
		"a terminal being opened":                {PaneFacts{PendingID: "s"}, PaneAllow},
		"an owned row":                           {PaneFacts{HostRows: []PaneRow{owned}}, PaneAllow},
		"an owned tab without an agent":          {PaneFacts{LayoutRows: []PaneRow{{Owned: true}}}, PaneAllow},
		"a row that could not be restored":       {PaneFacts{HostRows: []PaneRow{{Agent: AgentName, Owned: true, RestoreFailed: true}}}, PaneProbe},
		"another CLI's row before an owned tab":  {PaneFacts{HostRows: []PaneRow{foreign}, LayoutRows: []PaneRow{owned}}, PaneDeny},
		"an owned row before another CLI's page": {PaneFacts{HostRows: []PaneRow{owned}, LayoutRows: []PaneRow{foreign}}, PaneAllow},
	} {
		if got := DecidePane(tc.f); got != tc.want {
			t.Errorf("%s: verdict %d, want %d", name, got, tc.want)
		}
	}
}

func TestLiveOwned(t *testing.T) {
	owned := LiveFacts{Found: true, TabToken: "agent", Agent: AgentName}
	for name, tc := range map[string]struct {
		change func(*LiveFacts)
		want   bool
	}{
		"Persona's tab":             {func(*LiveFacts) {}, true},
		"its agent not yet known":   {func(f *LiveFacts) { f.Agent = "" }, true},
		"another CLI in it":         {func(f *LiveFacts) { f.Agent = "claude" }, false},
		"a tab the person opened":   {func(f *LiveFacts) { f.TabToken = "" }, false},
		"a pane not brought back":   {func(f *LiveFacts) { f.RestoreFailed = true }, false},
		"no answer from a terminal": {func(f *LiveFacts) { f.Found = false }, false},
	} {
		f := owned
		tc.change(&f)
		if got := LiveOwned(f); got != tc.want {
			t.Errorf("%s: owned %v, want %v", name, got, tc.want)
		}
	}
}
