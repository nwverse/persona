package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The host's parts and the root's test helpers that the models' launcher health, launcher list cache and candidate
// policy tests use (launcher_health, launcher_list_cache, launcher_health_record_rules, candidate_policy,
// capacity_routing_gaps, launcher_health_runtime, launcher_model_capacity and launcher_model_family, moved from the
// root package for #7891). Names that another move may add too carry the suffix L2. None is a method of serviceHost:
// what the root's host answers and serviceHost does not is rootHostL2's, the nil Host's stand-in.

// rootHostL2 is the nil Host with the root's answers (models_wire.go's modelsHost) to what these tests reach and
// serviceHost leaves to the nil Host: the latest turn's error and usage limit (limitOfTurn, latestTurnError), the
// settle delay, the device layer's cached sessions (nodeSessionsWhere), a launcher's gateway quota pool, the
// logical devices' live target, the placement notes, which start failures are the connection's and how long a start
// waits for a launcher list. serviceHost's own methods come first, so
// these answer only where it has none.
type rootHostL2 struct {
	Host
	h *serviceHost
}

// withRootHostL2 gives f's nil Host the root's answers (rootHostL2), once, before the test runs anything on it.
func withRootHostL2(f *serviceHost) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.serviceHostStub.Host == nil {
		f.serviceHostStub.Host = rootHostL2{h: f}
	}
}

// LatestTurnError is the root's latestTurnError (fleet.go): the error a session's last turn ended on and its kind.
func (r rootHostL2) LatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnErrorL2(sess)
}

// LimitOfTurn is the root's limitOfTurn (limit_fallback.go): what a session's last turn says of a usage limit.
func (r rootHostL2) LimitOfTurn(sess proto.Session) proto.Session {
	out := proto.Session{TurnErrorResetsAt: sess.TurnErrorResetsAt, UpdatedAt: sess.UpdatedAt}
	out.TurnError, out.TurnErrorKind = latestTurnErrorL2(sess)
	decorateLimitL2(&out)
	return out
}

// NodeSessionsWhere is the root's nodeSessionsWhere (fleet_machines.go), which serviceHost leaves to the nil Host
// once there is a device layer: the sessions of machine keep accepts, read from a device layer that keeps the
// machines' session lists, and how many its node listed. Any other device layer is the nil Host's.
func (r rootHostL2) NodeSessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, int) {
	d, ok := r.h.DeviceLayer().(sessionListsL2)
	if !ok {
		return r.Host.NodeSessionsWhere(machine, keep)
	}
	listed := 0
	kept, _ := d.SessionsWhere(machine, func(sess *proto.Session) bool {
		listed++
		return keep(sess)
	})
	return kept, listed
}

// sessionListsL2 is what the root's Devices answers of the machines' session lists (devices.Session and
// devices.SessionsWhere).
type sessionListsL2 interface {
	Session(machine, id string) (proto.Session, bool)
	SessionsWhere(machine string, keep func(*proto.Session) bool) ([]proto.Session, bool)
}

// GatewayPool is the root's gatewayPool (gateway_quota_wait.go): none when the admission setting as saved turns the
// gate off, else an admission group's own valid pool for launcher, else its channel's.
func (r rootHostL2) GatewayPool(ctx context.Context, launcher string) (GatewayQuotaPool, bool) {
	groups, on := r.h.AdmissionLauncherGroups(ctx)
	if !on {
		return GatewayQuotaPool{}, false
	}
	if group, ok := LauncherGroupOf(groups, launcher); ok && group.QuotaPool != nil && group.QuotaPool.Valid() {
		return *group.QuotaPool, true // an admission group's own pool wins over its channel's
	}
	return r.h.c.ChannelQuotaOf(ctx, launcher)
}

// LogicalLiveTarget is the root's logicalLiveTarget (logical_devices.go): these tests' device layer is a fake, never
// the root's logical devices, so no machine is redirected to another.
func (r rootHostL2) LogicalLiveTarget(string) (string, string, bool) { return "", "", false }

// PlacementHit, PlacementCandidate and PlacementReason are the root's placement notes (placement.go): each notes on
// the placement ctx carries, and does nothing on a context that carries none, as every context these tests hand in.

func (r rootHostL2) PlacementHit(context.Context, string, string, i18n.Args) {}

func (r rootHostL2) PlacementCandidate(context.Context, string, *int) {}

func (r rootHostL2) PlacementReason(context.Context, string) {}

// TransientStartErr is the root's transientStartErr (tasks_start.go): a start that failed on the connection, not on
// the launcher (the node's link closed, the machine offline, its terminal not ready yet).
func (r rootHostL2) TransientStartErr(err error) bool {
	var re *rpc.Error
	return errors.Is(err, rpc.ErrClosed) || errors.Is(err, apierr.ErrOffline) ||
		errors.As(err, &re) && (re.Message == rpc.ErrClosed.Error() || re.Code == proto.CodeTerminalNotReady)
}

// AgentStartListTimeout is the root's agentStartListTimeout (tools.go): how long a start waits for its machine's
// launcher list.
func (r rootHostL2) AgentStartListTimeout() time.Duration { return 15 * time.Second }

// SettleDelay is the root's settleDelay (tasks.go): how long a finished turn stays still before it counts as the end.
func (r rootHostL2) SettleDelay(ctx context.Context) time.Duration {
	return time.Duration(r.h.Hello(ctx).DoneDelayMS) * time.Millisecond
}

func latestTurnErrorL2(sess proto.Session) (text, kind string) {
	kind = strings.TrimSpace(sess.TurnErrorKind)
	if text := strings.TrimSpace(sess.TurnError); text != "" {
		return text, kind
	}
	if text := strings.TrimSpace(sess.LastText); assistantwire.CutOff(text) {
		return text, kind
	}
	if kind != "" {
		return "", kind
	}
	return "", ""
}

// decorateLimitL2 is the root's decorateLimit (usage_limit.go), with its usageLimitTurnText.
func decorateLimitL2(sess *proto.Session) {
	if sess.TurnErrorKind == "" {
		if kind, _ := transcript.GatewayErrorKind(sess.TurnError, sess.UpdatedAt); kind != "" {
			sess.TurnErrorKind = kind
		} else if usageLimitTurnTextL2(sess.TurnError) {
			sess.TurnErrorKind = proto.TurnErrorUsageLimit
		}
	}
	if sess.TurnError == "" || sess.TurnErrorKind != proto.TurnErrorUsageLimit {
		sess.TurnErrorResetsAt, sess.TurnErrorResumes, sess.TurnErrorAfterWork = nil, false, false
		return
	}
	if sess.TurnErrorResetsAt == nil {
		if t, ok := UsageLimitResetText(sess.TurnError, sess.UpdatedAt); ok {
			sess.TurnErrorResetsAt = &t
		}
	}
}

func usageLimitTurnTextL2(text string) bool {
	if transcript.UsageLimitText(text) {
		return true
	}
	if kind, _ := proto.CLIErrorKind(text); kind != "" {
		return kind == proto.CLIErrorQuota
	}
	return ClassifyLauncherError(text) == ErrKindUsageLimit
}

// setDevsL2 is the root's s.devs = d: the device layer the host answers from now on, with the root's answers
// (withRootHostL2).
func setDevsL2(f *serviceHost, d DeviceLayer) {
	withRootHostL2(f)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devs = d
}

// launcherHealthHubL2 is the root's launcherHealthHub (testkit_launcher): launcherHealthHub with the root's answers
// (withRootHostL2).
func launcherHealthHubL2(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	s, f := launcherHealthHub(t)
	withRootHostL2(f)
	return s, f
}

// launcherHealthHubOnL2 is the root's launcherHealthHubOn (testkit_launcher): launcherHealthHub with the component made
// by mk (newStorelessService keeps plans in memory; with no database the model settings stay as they are, so tasks
// name the launcher), with the root's answers (withRootHostL2).
func launcherHealthHubOnL2(t *testing.T, mk func(*testing.T, *serviceHost) *Component) (*Component, *serviceHost) {
	t.Helper()
	wasStagger := HealthStagger
	HealthStagger = 40 * time.Millisecond // the real one would add half a minute to every round here
	t.Cleanup(func() { HealthStagger = wasStagger })
	f := newFakeHub().withMachine()
	f.sessions["l4"], f.sessions["box"] = nil, nil
	f.devices = []assistantwire.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "l4", Name: "l4", Home: "/home/me", SSHHost: "l4-ssh", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true},
	}
	f.launcherList = []proto.Launcher{{Name: "work"}}
	f.checks = map[string]proto.LauncherCheck{
		"l4/work": {Agent: "claude", Error: `API Error: 400 Bare Claude model name cannot be routed`},
	}
	f.hello.Agents.LauncherHealth.Enabled = new(true) // off unless hub.json says so
	withRootHostL2(f)
	s := mk(t, f)
	if s.host.Store() != nil {
		setModel(t, s, "agent.new", assistantwire.ModelBinding{Provider: "launcher.work"})
	}
	return s, f
}

// checkHooksL2 are the root fake hub's launchers.check and launchers.repair parts that serviceHost has no field for:
// onCheck runs inside each launchers.check, under the hub's lock, after the check is noted; checkedAt is when each
// check was answered; repairs are the launchers.repair calls' params, repairRes their answer (nil: the node has no
// such method) and onRepair runs, under the hub's lock, before a repair answers.
type checkHooksL2 struct {
	onCheck   func(f *serviceHost)
	checkedAt []time.Time
	repairs   []map[string]any
	repairRes *proto.LauncherRepair
	onRepair  func(f *serviceHost)
}

// checkHooksOnL2 has f's nodes answer launchers.check and launchers.repair as the root's fake hub does (fake_test.go),
// with the hooks it returns: serviceHost's own answer to a check (f.checks, else it works) after the hooks', and an
// unknown launchers.repair unless the test sets repairRes. The answers run under f.mu, as the root's do.
func checkHooksOnL2(f *serviceHost) *checkHooksL2 {
	k := &checkHooksL2{}
	f.answerNode(assistantwire.DeviceLaunchersCheck, func(device string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		name, _ := a["name"].(string)
		f.checked = append(f.checked, device+"/"+name)
		if k.onCheck != nil {
			k.onCheck(f)
		}
		k.checkedAt = append(k.checkedAt, time.Now())
		turn := a["assistant_turn"] == true && launcherAgent(name) == "claude"
		if c, ok := f.checks[device+"/"+name]; ok {
			c.AssistantTurn = c.AssistantTurn || turn
			return c, nil
		}
		return proto.LauncherCheck{OK: true, Agent: launcherAgent(name), Model: "m", Answer: "ok", AssistantTurn: turn}, nil
	})
	f.answerNode(assistantwire.DeviceLaunchersRepair, func(_ string, params json.RawMessage) (any, error) {
		var a map[string]any
		_ = json.Unmarshal(params, &a)
		k.repairs = append(k.repairs, a)
		if k.repairRes == nil {
			return nil, errors.New("unknown method launchers.repair")
		}
		if k.onRepair != nil {
			k.onRepair(f)
		}
		return k.repairRes, nil
	})
	return k
}

// hostL2 is the host with the root's answers that serviceHost's own or its FakeBase's would shadow in rootHostL2:
// launchers.list with the root fake hub's gate (fakeHub.launcherGate: when set, each answer waits until it closes or
// the call gives up), a machine's list for a start in its engine host when the call names one
// (fakeHub.hostLaunchers), and a test's own answer to every launchers.list in the hub's place (onLaunchersList, the
// root's concurrentLauncherHub); and the root's nodeSession (fleet_machines.go), the device layer's session row. A
// test makes it the component's host (useHostL2) before it runs anything on the component.
type hostL2 struct {
	*serviceHost
	gate            chan struct{}
	hostLaunchers   map[string][]proto.Launcher
	onLaunchersList func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)
}

// useHostL2 is the root's s.hub = h: s's host from now on is a hostL2 on f.
func useHostL2(s *Component, f *serviceHost) *hostL2 {
	h := &hostL2{serviceHost: f}
	s.host = h
	return h
}

// NodeSession is the root's nodeSession: the device layer's row when the layer keeps the machines' session lists, as
// the root's fleetDevs does. Otherwise it is serviceHost's.
func (h *hostL2) NodeSession(machine, id string) (proto.Session, bool) {
	if d, ok := h.DeviceLayer().(sessionListsL2); ok {
		return d.Session(machine, id)
	}
	return h.serviceHost.NodeSession(machine, id)
}

func (h *hostL2) Call(ctx context.Context, device, method string, params, out any) error {
	if method != assistantwire.DeviceLaunchersList {
		return h.serviceHost.Call(ctx, device, method, params, out)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	p := assistantwire.DeviceCall{Device: device, Method: method, Params: raw}
	var res json.RawMessage
	if h.onLaunchersList != nil {
		res, err = h.onLaunchersList(ctx, p)
	} else {
		res, err = h.launchersList(ctx, p)
	}
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// launchersList is the root fake hub's launchers.list (fake_test.go) where the gate or a host's list is set: the call
// is noted and its machine looked up as every node call is (serviceHost.deviceCall), it waits for the gate with the
// hub unlocked, and then answers from the hub's lists as they are then. Without either, it is serviceHost's.
func (h *hostL2) launchersList(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
	f := h.serviceHost
	f.mu.Lock()
	gate, hosts := h.gate, h.hostLaunchers
	f.mu.Unlock()
	if gate == nil && hosts == nil {
		return f.deviceCall(ctx, p)
	}
	var a map[string]any
	_ = json.Unmarshal(p.Params, &a)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p)
	if _, ok := f.sessions[p.Device]; !ok {
		return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, p.Device)
	}
	if gate != nil {
		f.mu.Unlock()
		select {
		case <-gate:
		case <-ctx.Done():
			f.mu.Lock()
			return nil, ctx.Err()
		}
		f.mu.Lock()
	}
	if host, _ := a["host"].(string); host != "" {
		if l, ok := h.hostLaunchers[p.Device]; ok {
			return json.Marshal(map[string]any{"launchers": l, "host": host, "host_runtime": true})
		}
	}
	if l, ok := f.zshrc[p.Device]; ok {
		return json.Marshal(map[string]any{"launchers": l})
	}
	if f.launcherList == nil {
		return nil, errors.New("no launcher list here")
	}
	return json.Marshal(map[string]any{"launchers": f.launcherList})
}

// countLauncherListRPCsL2 is the root's countLauncherListRPCs (testkit_launcher): the launchers.list calls to machine
// ("": to any).
func countLauncherListRPCsL2(f *serviceHost, machine string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call.Method == assistantwire.DeviceLaunchersList && (machine == "" || call.Device == machine) {
			n++
		}
	}
	return n
}

// launcherListTestClockL2 is the root's launcherListTestClock (testkit_launcher): s's launcher list cache on a clock
// the test moves forward with the function it returns.
func launcherListTestClockL2(s *Component) func(time.Duration) {
	var mu sync.Mutex
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	s.ModelsConfigState().LauncherLists.UseClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

// waitForL2 is the root's waitFor (testkit_task): poll ok until it holds, failing the test after 30 seconds.
func waitForL2(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 30*time.Second; time.Sleep(min(time.Since(start)+time.Millisecond, 10*time.Millisecond)) { // sleep-ok: poll interval of a deadline loop, doubling from 1 ms to 10 ms: most conditions hold within a few ms (#26136)
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// fleetDevsL2 is the root's fleetDevs (testkit_fleet), the part of it the models read (DeviceLayer and the session
// lists): machines with the sessions their nodes list, and the usage accounts, gateway inventory, gateway URLs and
// capacity snapshot a test sets.
type fleetDevsL2 struct {
	mu          sync.Mutex
	machines    map[string]*fleetNodeL2
	order       []string
	capacity    proto.CapacitySnapshot
	accounts    []proto.UsageAccount
	gateways    proto.GatewayAccounts
	gatewayURLs map[string]string // source id → gateway base URL (UsageGatewaySourceForURL)
}

type fleetNodeL2 struct {
	name, home string
	sessions   []proto.Session
	connected  time.Time
}

func newFleetDevsL2() *fleetDevsL2 { return &fleetDevsL2{machines: map[string]*fleetNodeL2{}} }

// add puts a machine on the devices.
func (d *fleetDevsL2) add(id, name string) *fleetNodeL2 {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := &fleetNodeL2{name: name, home: "/home/u"}
	d.machines[id] = n
	d.order = append(d.order, id)
	return n
}

// setSessions is the node's list now (as devices keeps it before the manager is told).
func (d *fleetDevsL2) setSessions(id string, list []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range list {
		list[i].MachineID = id
	}
	d.machines[id].sessions = list
}

func (d *fleetDevsL2) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[id] != nil
}

// CallNode answers as the root's nodes do when no test answers for them: the session list and whether a session
// exists from the node's list, {} to anything else.
func (d *fleetDevsL2) CallNode(_ context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return nil, devices.ErrNoMachine
	}
	switch method {
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": append([]proto.Session(nil), n.sessions...)})
	case devicewire.MethodSessionsExists:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(params, &p)
		return json.Marshal(map[string]any{"exists": slices.ContainsFunc(n.sessions, func(s proto.Session) bool { return proto.SessionNamesID(s, p.SessionID) })})
	}
	return json.RawMessage(`{}`), nil
}

func (d *fleetDevsL2) Canonical(id string) string { return id }

// Summary is the machine's entry in the devices' list, found without the others as the devices do.
func (d *fleetDevsL2) Summary(id string) (devices.Summary, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil || !slices.Contains(d.order, id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: n.name, Home: n.home, Online: true, Reachable: true}, true
}

// SessionsWhere copies out only what keep accepts, as the devices do.
func (d *fleetDevsL2) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.machines[id]
	if n == nil {
		return nil, false
	}
	var out []proto.Session
	for i := range n.sessions {
		if keep(&n.sessions[i]) {
			out = append(out, n.sessions[i])
		}
	}
	return out, true
}

// Session finds one session in place, as devices.Session does.
func (d *fleetDevsL2) Session(id, session string) (proto.Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		for i := range n.sessions {
			if n.sessions[i].SessionID == session {
				return n.sessions[i], true
			}
		}
	}
	return proto.Session{}, false
}

func (d *fleetDevsL2) ConnectedAt(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.machines[id]; n != nil {
		return n.connected
	}
	return time.Time{}
}

func (d *fleetDevsL2) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.capacity
}

func (d *fleetDevsL2) UsageAccounts(context.Context) []proto.UsageAccount {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proto.UsageAccount(nil), d.accounts...)
}

func (d *fleetDevsL2) UsageGatewayAccounts() proto.GatewayAccounts {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gateways
}

func (d *fleetDevsL2) UsageGatewaySourceForURL(baseURL string) (string, bool) {
	want := NormalGatewayEndpoint(baseURL)
	if want == "" {
		return "", false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	matched := ""
	for src, raw := range d.gatewayURLs {
		if NormalGatewayEndpoint(raw) != want {
			continue
		}
		if matched != "" && matched != src {
			return "", false
		}
		matched = src
	}
	return matched, matched != ""
}

// routingRigL2 is the root's routingRig (testkit_models): a manager with two machines, a settings store and a fleet
// fake whose usage, capacity and gateway inventory a test controls.
func routingRigL2(t *testing.T) (*Component, *fleetDevsL2) {
	t.Helper()
	f := newFakeHub()
	f.devices = []assistantwire.Device{
		{ID: "m1", Name: "m1", Home: "/home/me", Online: true, Reachable: true},
		{ID: "m2", Name: "m2", Home: "/home/me", Online: true, Reachable: true},
	}
	d := newFleetDevsL2()
	d.add("m1", "m1")
	d.add("m2", "m2")
	setDevsL2(f, d)
	return newComponentOn(t, f, &platformtest.MemStore{}), d
}

// putRcLaunchersL2 is the root's putRcLaunchers (testkit_models): machine → launchers stored as the last-seen rc-file
// list (launchers.zshrc).
func putRcLaunchersL2(t *testing.T, s *Component, seen map[string][]proto.Launcher) {
	t.Helper()
	if err := s.PutSetting(context.Background(), LaunchersZshrcKey, seen); err != nil {
		t.Fatal(err)
	}
}

// pickerServiceL2 is the root's pickerService (testkit_models): an assistant on machine server, which lists claude and
// fast, with one profile in use.
func pickerServiceL2(t *testing.T, tiers map[string]ModelTier) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "fast", Model: "m-fast"}}
	withRootHostL2(f)
	s := newTestService(t, f)
	putTierProfilesL2(t, s, "economy", tiers, nil)
	return s, f
}

// putTierProfilesL2 is the root's putTierProfiles (testkit_models): two profiles (economy in use, unless active says
// otherwise) stored as a hub that has used them has.
func putTierProfilesL2(t *testing.T, s *Component, active string, economy, performance map[string]ModelTier) {
	t.Helper()
	ctx := context.Background()
	ps := ModelProfiles{Revision: 1, Profiles: []ModelProfile{
		{ID: "economy", Name: "Economy", Tiers: economy},
		{ID: "performance", Name: "Performance", Tiers: performance},
	}}
	if err := s.host.Store().PutSetting(ctx, ModelProfilesKey, ps); err != nil {
		t.Fatal(err)
	}
	if err := s.host.Store().PutSetting(ctx, ModelProfileStateKey, ModelProfileState{Active: active}); err != nil {
		t.Fatal(err)
	}
}

// testResolveL2 is the root's Service.testResolve (testkit_models): in resolved as agent_start's draft, on any
// machine, with no presence check, for a caller that may do everything.
func testResolveL2(s *Component, ctx context.Context, in assistantwire.LaunchDraftInput, skipDefaults bool) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	return s.ResolveLaunch(ctx, LaunchResolveReq{
		Draft: in, DraftFn: launchadapt.DraftFromAgentStart, SkipModelDefaults: skipDefaults, AllowUnlistedMachine: true, SkipPresenceCheck: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
}
