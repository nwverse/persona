package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeOwners is a settled idle node with one terminal host; a test changes what one owner answers.
type fakeOwners struct {
	machine              string
	epoch                uint64
	incomplete, unloaded bool
	states               map[string]json.RawMessage
	loading              bool
	assistants           []InventoryAssistant
	structure            string
	starting             bool
	runtimes             [][3]bool // ready, updateOnly, hostRead
	daemons              int
	noRuntimes           bool
	config               proto.CodexConfig
	servers              map[string]InventoryCodexServer
	noCodex              bool
	hosts                []host.Host
	unsettled, noHosts   bool
}

func (o *fakeOwners) Identity() (string, string, string, uint64) {
	return o.machine, "fixture-uid", "v1", o.epoch
}
func (o *fakeOwners) State() (RetainedRecords, bool, bool) { return o, !o.incomplete, !o.unloaded }
func (o *fakeOwners) Retained() (map[string]json.RawMessage, bool, error) {
	return o.states, o.loading, nil
}
func (o *fakeOwners) SubagentDir(string, string) (string, bool) { return "", false }
func (o *fakeOwners) Assistants() ([]InventoryAssistant, string) {
	return o.assistants, o.structure
}
func (o *fakeOwners) Starting() bool { return o.starting }
func (o *fakeOwners) Runtimes(add func(ready, updateOnly, hostRead bool)) (int, bool) {
	for _, r := range o.runtimes {
		add(r[0], r[1], r[2])
	}
	return o.daemons, !o.noRuntimes
}
func (o *fakeOwners) CodexServers() (proto.CodexConfig, map[string]InventoryCodexServer, bool) {
	return o.config, o.servers, !o.noCodex
}
func (o *fakeOwners) Hosts() ([]host.Host, bool, bool) { return o.hosts, !o.unsettled, !o.noHosts }

type fakeAssistant struct {
	pid          int
	alive, known bool
	owned        bool
	rows         []nodeclient.UpdateActivity
	err          error
}

func (a *fakeAssistant) Identity() (int, bool, bool) { return a.pid, a.alive, a.known }
func (a *fakeAssistant) Owned() bool                 { return a.owned }
func (a *fakeAssistant) Observe(context.Context) ([]nodeclient.UpdateActivity, string, error) {
	return a.rows, UpdateDigest(a.rows), a.err
}

// fakeTerminals is a terminal host with a fresh snapshot.
type fakeTerminals struct {
	host.Host
	agents      []host.Agent
	pids        []int
	snapshotErr error
	processErr  error
	read        func()
}

func (h *fakeTerminals) Kind() string { return host.Herdr }
func (h *fakeTerminals) SnapshotForUpdate(context.Context) (*host.Layout, error) {
	if h.read != nil {
		h.read()
	}
	return &host.Layout{Agents: h.agents}, h.snapshotErr
}
func (h *fakeTerminals) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return h.pids, h.processErr
}

func newFakeOwners() (*fakeOwners, nodeclient.UpdateInventoryTarget) {
	return &fakeOwners{machine: "fixture-machine", structure: strings.Repeat("c", 64), servers: map[string]InventoryCodexServer{},
			states: map[string]json.RawMessage{}, hosts: []host.Host{&fakeTerminals{}}},
		nodeclient.UpdateInventoryTarget{Manager: "m-fixture", Main: updateThreadMain, Machine: "fixture-machine", MachineUID: "fixture-uid", AuthorityRevision: strings.Repeat("a", 64)}
}

func censusOf(ps ...UpdateProcess) func(context.Context) ([]UpdateProcess, error) {
	return func(context.Context) ([]UpdateProcess, error) { return append([]UpdateProcess{}, ps...), nil }
}

func TestUpdateInventoryCoversUnloadedMainWithoutDisplayHistory(t *testing.T) {
	o, target := newFakeOwners()
	out, err := CollectUpdateInventory(t.Context(), o, target, censusOf())
	if err != nil || !out.Complete || len(out.Revision) != 64 || len(out.Rows) != 1 || out.Rows[0].Session != target.Main || out.Rows[0].Live || out.Rows[0].Source != "not-loaded" {
		t.Fatalf("unloaded main coverage: %+v %v", out, err)
	}
	if out.Version != "v1" || out.Instance != UpdateInventoryInstance() || out.Target != target {
		t.Fatalf("identity: %+v", out)
	}
	again, err := CollectUpdateInventory(t.Context(), o, target, censusOf())
	if err != nil || again.Revision != out.Revision {
		t.Fatalf("observation clock changed activity revision: %v", err)
	}
}

func TestUpdateInventoryRejectsIdentityUnknownAndPartialSources(t *testing.T) {
	live := func() *fakeAssistant { return &fakeAssistant{pid: 123, alive: true, known: true, owned: true} }
	for name, tc := range map[string]struct {
		change func(o *fakeOwners, target *nodeclient.UpdateInventoryTarget)
		want   string
	}{
		"machine":          {func(_ *fakeOwners, g *nodeclient.UpdateInventoryTarget) { g.Machine = "foreign" }, "identity conflicts"},
		"uid":              {func(_ *fakeOwners, g *nodeclient.UpdateInventoryTarget) { g.MachineUID = "foreign" }, "identity conflicts"},
		"authority":        {func(_ *fakeOwners, g *nodeclient.UpdateInventoryTarget) { g.AuthorityRevision = "" }, "identity conflicts"},
		"manager":          {func(_ *fakeOwners, g *nodeclient.UpdateInventoryTarget) { g.Manager = "assistant" }, "identity conflicts"},
		"scope":            {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.incomplete = true }, "scope/state authority"},
		"loading":          {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.unloaded = true }, "has not finished loading"},
		"retained loading": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.loading = true }, "retained session state is loading"},
		"retained task": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.states["s"] = json.RawMessage(`{"tasks":[{}]}`)
		}, "completion is unresolved"},
		"assistant unknown": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			a := live()
			a.known = false
			o.assistants = []InventoryAssistant{a}
		}, "process identity is incomplete"},
		"assistant without a pid": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			a := live()
			a.pid = 0
			o.assistants = []InventoryAssistant{a}
		}, "process identity is incomplete"},
		"assistant ended": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			a := live()
			a.alive = false
			o.assistants = []InventoryAssistant{a}
		}, "process identity is incomplete"},
		"assistant handed on": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			a := live()
			a.owned = false
			o.assistants = []InventoryAssistant{a}
		}, "owner is changing"},
		"assistant unobservable": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			a := live()
			a.err = errors.New("no inventory authority")
			o.assistants = []InventoryAssistant{a}
		}, "no inventory authority"},
		"starting":        {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.starting = true }, "launch is pending"},
		"no runtimes":     {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.noRuntimes = true }, "runtime registry unavailable"},
		"runtime":         {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.runtimes = [][3]bool{{true, false, false}} }, "connected runtime lacks"},
		"runtime pending": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.runtimes = [][3]bool{{false, false, true}} }, "connected runtime lacks"},
		"runtime ready though update-only": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.runtimes = [][3]bool{{true, true, false}}
		}, "connected runtime lacks"},
		"daemon":        {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.daemons = 1 }, "runtime daemon lacks"},
		"hosts pending": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.unsettled = true }, "has not settled"},
		"no hosts":      {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.noHosts = true }, "host configuration unavailable"},
		"no codex":      {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) { o.noCodex = true }, "source registry unavailable"},
		"server not connected": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.config.Servers = []proto.CodexServer{{ID: "s", Endpoint: "ws://fixture"}}
		}, "configured app-server inventory is unavailable"},
		"server of another configuration": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.config.Servers = []proto.CodexServer{{ID: "s", Endpoint: "ws://fixture"}}
			o.servers["s"] = &fakeAppServer{spec: proto.CodexServer{ID: "s", Endpoint: "ws://other"}}
		}, "configured app-server inventory is unavailable"},
		"server not configured": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.servers["s"] = &fakeAppServer{}
		}, "source set changed or is incomplete"},
		"host": {func(o *fakeOwners, _ *nodeclient.UpdateInventoryTarget) {
			o.hosts = []host.Host{&fakeTerminals{snapshotErr: errors.New("unavailable")}}
		}, "complete host snapshot unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			o, target := newFakeOwners()
			tc.change(o, &target)
			out, err := CollectUpdateInventory(t.Context(), o, target, censusOf())
			if err == nil || out.Complete || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unknown/partial source: %+v %v, want %q", out, err, tc.want)
			}
		})
	}
	o, target := newFakeOwners()
	if out, err := CollectUpdateInventory(t.Context(), o, target, censusOf(UpdateProcess{PID: 123, Signature: "foreign"})); err == nil || out.Complete {
		t.Fatalf("a foreign agent process became complete: %+v", out)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := CollectUpdateInventory(ctx, o, target, censusOf()); err == nil || out.Complete {
		t.Fatalf("a canceled read became complete: %+v", out)
	}
}

// An update-only companion and a bridge a host's own read covers are no source of their own; an owned assistant is.
func TestUpdateInventoryCountsEachSourceOnce(t *testing.T) {
	o, target := newFakeOwners()
	o.runtimes = [][3]bool{{false, true, false}, {true, false, true}}
	row := nodeclient.UpdateActivity{Source: "owned:123", Session: target.Main, Live: true, Status: proto.StatusWorking}
	o.assistants = []InventoryAssistant{&fakeAssistant{pid: 123, alive: true, known: true, owned: true, rows: []nodeclient.UpdateActivity{row}}}
	out, err := CollectUpdateInventory(t.Context(), o, target, censusOf(UpdateProcess{PID: 123, Signature: "owned"}))
	if err != nil || !out.Complete || len(out.Rows) != 1 || out.Rows[0] != row || out.Sources["assistant:123"] == "" {
		t.Fatalf("owned assistant: %+v %v", out, err)
	}
}

// What changes while the sources answer refuses the read, whichever owner it belongs to.
func TestUpdateInventoryRechecksOwnersAfterTheRead(t *testing.T) {
	for name, change := range map[string]func(o *fakeOwners){
		"machine":   func(o *fakeOwners) { o.machine = "changed" },
		"panes":     func(o *fakeOwners) { o.epoch++ },
		"structure": func(o *fakeOwners) { o.structure = strings.Repeat("d", 64) },
		"config":    func(o *fakeOwners) { o.config.LegacyHome = "/changed" },
		"servers":   func(o *fakeOwners) { o.servers = map[string]InventoryCodexServer{"new": &fakeAppServer{}} },
	} {
		o, target := newFakeOwners()
		reads := 0
		out, err := CollectUpdateInventory(t.Context(), o, target, func(context.Context) ([]UpdateProcess, error) {
			if reads++; reads == 2 {
				change(o)
			}
			return []UpdateProcess{}, nil
		})
		if err == nil || out.Complete {
			t.Errorf("%s change was accepted", name)
		}
	}
}

// terminalOwners is a Codex in a terminal that explicitly resumes a thread on a configured app-server.
func terminalOwners() (*fakeOwners, nodeclient.UpdateInventoryTarget, *fakeTerminals, *fakeAppServer, UpdateProcess) {
	o, target := newFakeOwners()
	spec := proto.CodexServer{ID: "terminal-source", Endpoint: "ws://127.0.0.1:4321"}
	f := &fakeAppServer{spec: spec, threads: []string{updateThreadMain}}
	o.config.Servers = []proto.CodexServer{spec}
	o.servers[spec.ID] = f
	h := &fakeTerminals{pids: []int{123}, agents: []host.Agent{{Agent: "codex", PaneID: "w1:p1", AgentStatus: "idle",
		AgentSession: &host.AgentSession{Kind: "id", Value: updateThreadMain}}}}
	o.hosts = []host.Host{h}
	return o, target, h, f, UpdateProcess{PID: 123, Signature: strings.Repeat("b", 64), RemoteEndpoint: spec.Endpoint, RemoteThread: updateThreadMain}
}

func TestUpdateTerminalAuthorityUsesRuntimeNotDisplay(t *testing.T) {
	o, target, _, f, p := terminalOwners()
	f.threads, f.ephemeral, f.background = []string{updateThreadMain, updateThreadOther}, updateThreadOther, oneTerminal("fixture-process")
	out, err := CollectUpdateInventory(t.Context(), o, target, censusOf(p))
	if err != nil || !out.Complete {
		t.Fatalf("bound terminal: %+v %v", out, err)
	}
	if !slices.ContainsFunc(out.Rows, func(r nodeclient.UpdateActivity) bool { return r.Background > 0 }) ||
		!slices.ContainsFunc(out.Rows, func(r nodeclient.UpdateActivity) bool { return r.Status == proto.StatusWorking }) {
		t.Fatal("display idle hid runtime background or ephemeral child activity")
	}
}

func TestUpdateTerminalAuthorityRejectsIncompleteBinding(t *testing.T) {
	for _, name := range []string{"claude", "unknown-session", "path-session", "thread", "endpoint", "embedded-client", "pid", "signature", "process-error", "duplicate-pane", "extra-agent-process", "old-api", "disconnected", "duplicate-endpoint"} {
		t.Run(name, func(t *testing.T) {
			o, target, h, f, p := terminalOwners()
			census := []UpdateProcess{}
			switch name {
			case "claude":
				h.agents[0].Agent = "claude"
			case "unknown-session":
				h.agents[0].AgentSession = nil
			case "path-session":
				h.agents[0].AgentSession.Kind = "path"
			case "thread":
				p.RemoteThread = updateThreadOther
			case "endpoint":
				p.RemoteEndpoint = "ws://127.0.0.1:1"
			case "embedded-client":
				p.RemoteEndpoint = ""
			case "pid":
				h.pids = []int{456}
			case "signature":
				p.Signature = ""
			case "process-error":
				h.processErr = errors.New("unavailable")
			case "duplicate-pane":
				h.agents = append(h.agents, h.agents[0])
			case "extra-agent-process":
				census = append(census, UpdateProcess{PID: 456, Signature: "unknown"})
			case "old-api":
				f.reject = "thread/backgroundTerminals/list"
			case "disconnected":
				f.closed = true
			case "duplicate-endpoint":
				second := proto.CodexServer{ID: "second", Endpoint: f.spec.Endpoint}
				o.config.Servers = append(o.config.Servers, second)
				o.servers["second"] = &fakeAppServer{spec: second, threads: []string{updateThreadOther}}
			}
			out, err := CollectUpdateInventory(t.Context(), o, target, censusOf(append(census, p)...))
			if err == nil || out.Complete {
				t.Fatalf("incomplete terminal became complete: %+v %v", out, err)
			}
		})
	}
}

func TestUpdateTerminalAuthorityRechecksActivityAndBinding(t *testing.T) {
	for _, name := range []string{"activity", "foreground", "session", "census", "host-membership", "retained"} {
		t.Run(name, func(t *testing.T) {
			o, target, h, f, p := terminalOwners()
			calls := 0
			h.read = func() {
				calls++
				switch {
				case calls == 1 && name == "host-membership":
					o.hosts = nil
				case calls == 1 && name == "activity":
					f.background = oneTerminal("fixture-process")
				case calls == 1 && name == "retained":
					o.states = map[string]json.RawMessage{"new": json.RawMessage(`{}`)}
				case calls == 2 && name == "foreground":
					h.pids = []int{456}
				case calls == 2 && name == "session":
					h.agents[0].AgentSession.Value = updateThreadOther
				}
			}
			reads := 0
			out, err := CollectUpdateInventory(t.Context(), o, target, func(context.Context) ([]UpdateProcess, error) {
				if reads++; name == "census" && reads == 2 {
					p.Signature = "changed"
				}
				return []UpdateProcess{p}, nil
			})
			if err == nil || out.Complete {
				t.Fatalf("changing terminal authority became complete: %+v %v", out, err)
			}
		})
	}
}
