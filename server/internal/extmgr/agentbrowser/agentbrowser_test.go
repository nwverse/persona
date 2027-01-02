package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

type runRecord struct {
	extID, machineID, slot, script string
	timeoutMS                      int
	policy                         extwire.BrowserSitePolicy
}

type fakeBackend struct {
	name     string
	guarded  bool
	machines []wire.BrowserMachine
	runs     []runRecord
	out      wire.BrowserRunResult
	err      error
}

func (f *fakeBackend) Name() string  { return f.name }
func (f *fakeBackend) Guarded() bool { return f.guarded }
func (f *fakeBackend) Machines(context.Context) ([]wire.BrowserMachine, error) {
	return append([]wire.BrowserMachine(nil), f.machines...), f.err
}
func (f *fakeBackend) Run(_ context.Context, extID, machineID, slot, script string, timeoutMS int, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error) {
	f.runs = append(f.runs, runRecord{extID: extID, machineID: machineID, slot: slot, script: script, timeoutMS: timeoutMS, policy: policy})
	return f.out, f.err
}

func testBridge(backends ...Backend) (Bridge, *[]string) {
	var logs []string
	return NewBridge(
		func() []Backend { return backends },
		func(id string) bool { return id == "mac" || id == "linux-cdp" },
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	), &logs
}

func allowRequest(action string) Request {
	return NewRequest(action, "caller-mac", "agent-session-1", "runtime-1",
		permissionmodel.DeveloperVelocityPreset(),
		permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceOwner}).
		WithTargetMachine("mac").WithSlot("main").WithAllowedSites([]string{"https://example.com/"})
}

func TestAgentBrowserRegistryAndSessionNamespace(t *testing.T) {
	t.Parallel()
	var reg Registry[Named]
	a := &namedBackend{name: "One"}
	b := &namedBackend{name: "two"}
	c := &namedBackend{name: "TWO"}
	reg.Register(a)
	reg.RegisterIfAbsent(b)
	reg.RegisterIfAbsent(c)
	if got := reg.Get("ONE"); got == nil || got.Name() != "One" {
		t.Fatalf("Get(ONE) = %v", got)
	}
	if got := reg.Get("two"); got == nil || got.Name() != "two" {
		t.Fatalf("RegisterIfAbsent replaced existing backend: %v", got)
	}
	if names := reg.Names(); len(names) != 2 || names[0] != "one" || names[1] != "two" {
		t.Fatalf("Names() = %q", names)
	}
	ext := SessionName("club-ext", "pac-muse")
	if !strings.HasPrefix(ext, "ext-") || !strings.HasSuffix(ext, "-pac-muse") {
		t.Fatalf("extension session = %q", ext)
	}
	agent := SessionName(AgentRunPrefix+"agent-session-1", "main")
	if agent != AgentSessionName("agent-session-1", "main") || !strings.HasPrefix(agent, "agent-") || !strings.HasSuffix(agent, "-main") {
		t.Fatalf("agent session = %q", agent)
	}
	if agent == SessionName(AgentRunPrefix+"agent-session-2", "main") || agent == SessionName(AgentRunPrefix+"agent-session-1", "other") {
		t.Fatal("agent session namespace collides across session or slot")
	}
	for _, forbidden := range []string{"persona-", "ext-"} {
		if strings.HasPrefix(agent, forbidden) {
			t.Fatalf("agent namespace must not use %q: %q", forbidden, agent)
		}
	}
}

type namedBackend struct{ name string }

func (n *namedBackend) Name() string { return n.name }

func TestAgentBrowserSitePolicyRejectsLegacyAndInvalidOrigins(t *testing.T) {
	t.Parallel()
	if err := ValidateSitePolicy(extwire.BrowserSitePolicy{Legacy: true}); err == nil || !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("legacy policy accepted: %v", err)
	}
	if err := ValidateSitePolicy(extwire.BrowserSitePolicy{}); err == nil {
		t.Fatal("empty policy accepted")
	}
	if err := ValidateSitePolicy(extwire.BrowserSitePolicy{Sites: []string{"http://example.com"}}); err == nil {
		t.Fatal("non-canonical http origin accepted")
	}
	if err := ValidateSitePolicy(extwire.BrowserSitePolicy{Sites: []string{"https://example.com/"}}); err == nil {
		t.Fatal("non-canonical origin with slash accepted")
	}
	policy, err := SitePolicy([]string{"https://Example.com/", "https://example.com", "https://b.example.com:8443"})
	if err != nil {
		t.Fatalf("SitePolicy: %v", err)
	}
	if policy.Legacy || len(policy.Sites) != 2 || policy.Sites[0] != "https://b.example.com:8443" || policy.Sites[1] != "https://example.com" {
		t.Fatalf("SitePolicy = %+v", policy)
	}
	if err := ValidateSitePolicy(policy); err != nil {
		t.Fatalf("canonical policy rejected: %v", err)
	}
	for _, bad := range [][]string{{}, {"http://example.com"}, {"https://*.example.com"}, {"https://user@example.com"}, {"https://example.com\\@evil.test"}} {
		if _, err := SitePolicy(bad); err == nil {
			t.Fatalf("SitePolicy(%q) accepted", bad)
		}
	}
}

func TestAgentBrowserLookScriptIsFixedAndReadOnly(t *testing.T) {
	t.Parallel()
	if got := ReadOnlyLookScript(false); strings.Contains(got, "goto") || strings.Contains(got, "click") || strings.Contains(got, "fill") || strings.Contains(got, "cdp") {
		t.Fatalf("look script is not read-only: %q", got)
	}
	if !strings.Contains(ReadOnlyLookScript(true), `scope: "full_page"`) || !strings.Contains(ReadOnlyLookScript(false), `scope: "only_within_viewport"`) {
		t.Fatal("look script scopes mismatch")
	}
}

func TestAgentBrowserMachinesAndLookThroughGuardedBackend(t *testing.T) {
	t.Parallel()
	guarded := &fakeBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{
		{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true},
		{MachineID: "old-node", Name: "Old", Backend: "ego", Online: true, Ready: true},
	}}
	unguarded := &fakeBackend{name: "custom", guarded: false, machines: []wire.BrowserMachine{{MachineID: "linux-cdp", Name: "Linux", Backend: "custom", Online: true, Ready: true}}}
	bridge, logs := testBridge(guarded, unguarded)

	res := Serve(context.Background(), allowRequest(permissionmodel.AgentBrowserActionMachines), bridge)
	if res.IsError {
		t.Fatalf("machines failed: %+v", res)
	}
	var payload struct {
		Machines []struct {
			MachineID string `json:"machine_id"`
			Backend   string `json:"backend"`
		} `json:"machines"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Machines) != 1 || payload.Machines[0].MachineID != "mac" || payload.Machines[0].Backend != "ego" {
		t.Fatalf("machines payload = %+v", payload)
	}
	if strings.Contains(res.Content[0].Text, "http") || strings.Contains(res.Content[0].Text, "/Users") {
		t.Fatalf("machines leaked internal detail: %s", res.Content[0].Text)
	}
	if len(unguarded.runs) != 0 {
		t.Fatal("unguarded backend was called")
	}

	req := allowRequest(permissionmodel.AgentBrowserActionLook)
	req.full = true
	guarded.out = wire.BrowserRunResult{Backend: "ego", Output: `{"snapshot":"[ref=1] link","value":"PAGE-SECRET-abcdef"}`}
	res = Serve(context.Background(), req, bridge)
	if res.IsError {
		t.Fatalf("look failed: %+v", res)
	}
	if len(guarded.runs) != 1 {
		t.Fatalf("look runs = %d", len(guarded.runs))
	}
	run := guarded.runs[0]
	if run.extID != AgentRunPrefix+"agent-session-1" || run.machineID != "mac" || run.slot != "main" || run.script != ReadOnlyLookScript(true) {
		t.Fatalf("look run params = %+v", run)
	}
	if run.policy.Legacy || len(run.policy.Sites) != 1 || run.policy.Sites[0] != "https://example.com" || !run.policy.ReadOnly {
		t.Fatalf("look site policy = %+v", run.policy)
	}
	if len(*logs) == 0 {
		t.Fatal("no audit log emitted")
	}
	audit := (*logs)[len(*logs)-1]
	if !strings.Contains(audit, `"action":"agent.browser.look"`) || !strings.Contains(audit, `"backend":"ego"`) ||
		!strings.Contains(audit, `"outcome":"allow"`) || !strings.Contains(audit, `"effective_ceiling":"allow"`) {
		t.Fatalf("audit record = %s", audit)
	}
	if strings.Contains(audit, "PAGE-SECRET") || strings.Contains(audit, "snapshot") || strings.Contains(audit, "ReadOnlyLookScript") {
		t.Fatalf("audit leaked page content or script: %s", audit)
	}
}

func TestAgentBrowserPolicyGateDeniesGuestAndInheritedCeiling(t *testing.T) {
	t.Parallel()
	guarded := &fakeBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	guarded.out = wire.BrowserRunResult{Backend: "ego", Output: `{"snapshot":"ok"}`}
	bridge, _ := testBridge(guarded)

	guest := allowRequest(permissionmodel.AgentBrowserActionLook)
	guest.guest = true
	if res := Serve(context.Background(), guest, bridge); !res.IsError || len(guarded.runs) != 0 {
		t.Fatalf("guest request = %+v runs=%d", res, len(guarded.runs))
	}

	clamped := allowRequest(permissionmodel.AgentBrowserActionLook)
	clamped.policy = permissionmodel.FullCustodyPreset()
	clamped.inherited = permissionmodel.OutcomeConfirm
	if res := Serve(context.Background(), clamped, bridge); !res.IsError || !strings.Contains(res.Content[0].Text, string(permissionmodel.ReasonDenyInheritedCeiling)) || len(guarded.runs) != 0 {
		t.Fatalf("inherited ceiling clamp = %+v runs=%d", res, len(guarded.runs))
	}
}

func TestAgentBrowserTriggerTrustAxisAndUnavailableNode(t *testing.T) {
	t.Parallel()
	guarded := &fakeBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	guarded.out = wire.BrowserRunResult{Backend: "ego", Output: `{"snapshot":"ok"}`}
	bridge, _ := testBridge(guarded)

	req := allowRequest(permissionmodel.AgentBrowserActionLook)
	req.policy = permissionmodel.StrictControlPreset()
	req.trigger = permissionmodel.TriggerContext{Source: permissionmodel.TriggerOwnerDirect, Provenance: permissionmodel.ProvenanceUntrustedExternal}
	if res := Serve(context.Background(), req, bridge); !res.IsError || !strings.Contains(res.Content[0].Text, string(permissionmodel.ReasonDenyExternalIgnored)) || len(guarded.runs) != 0 {
		t.Fatalf("untrusted external under strict control = %+v runs=%d", res, len(guarded.runs))
	}
	req.policy = permissionmodel.DeveloperVelocityPreset()
	if res := Serve(context.Background(), req, bridge); res.IsError || len(guarded.runs) != 1 {
		t.Fatalf("untrusted external read-only draft = %+v runs=%d", res, len(guarded.runs))
	}
	guarded.runs = nil

	oldNode := allowRequest(permissionmodel.AgentBrowserActionLook)
	oldNode.targetMachine = "old-node"
	guarded.machines = append(guarded.machines, wire.BrowserMachine{MachineID: "old-node", Name: "Old", Backend: "ego"})
	bridge.capable = func(id string) bool { return false }
	if res := Serve(context.Background(), oldNode, bridge); !res.IsError || !strings.Contains(res.Content[0].Text, "browser_site_guard_unavailable") || !strings.Contains(res.Content[0].Text, "update Persona Link") || len(guarded.runs) != 0 {
		t.Fatalf("N-1 node = %+v runs=%d", res, len(guarded.runs))
	}
}

func TestAgentBrowserRejectsUnavailableActionsAndBadInputs(t *testing.T) {
	t.Parallel()
	guarded := &fakeBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	bridge, _ := testBridge(guarded)
	for _, action := range []string{
		permissionmodel.AgentBrowserActionNavigate,
		permissionmodel.AgentBrowserActionSecretFill,
		permissionmodel.AgentBrowserActionCookieAccess,
		permissionmodel.AgentBrowserActionPolicyChange,
		"browser.cookies.export",
		"cdp.send",
	} {
		req := allowRequest(action)
		if res := Serve(context.Background(), req, bridge); !res.IsError {
			t.Fatalf("action %q accepted: %+v", action, res)
		}
	}
	noSites := allowRequest(permissionmodel.AgentBrowserActionLook)
	noSites.allowedSites = nil
	if res := Serve(context.Background(), noSites, bridge); !res.IsError || len(guarded.runs) != 0 {
		t.Fatalf("look without sites = %+v", res)
	}
	badSlot := allowRequest(permissionmodel.AgentBrowserActionLook)
	badSlot.slot = "Bad/Slot"
	if res := Serve(context.Background(), badSlot, bridge); !res.IsError || len(guarded.runs) != 0 {
		t.Fatalf("invalid slot = %+v", res)
	}
	badPolicy := allowRequest(permissionmodel.AgentBrowserActionMachines)
	badPolicy.policy = permissionmodel.Policy{}
	if res := Serve(context.Background(), badPolicy, bridge); !res.IsError {
		t.Fatalf("invalid policy accepted: %+v", res)
	}
	unguarded := &fakeBackend{name: "raw", guarded: false, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "raw"}}}
	bridge2, _ := testBridge(unguarded)
	if res := Serve(context.Background(), allowRequest(permissionmodel.AgentBrowserActionLook), bridge2); !res.IsError || len(unguarded.runs) != 0 {
		t.Fatalf("unguarded look = %+v", res)
	}
	pageErr := allowRequest(permissionmodel.AgentBrowserActionLook)
	guarded.out = wire.BrowserRunResult{Output: `{"error":"stale ref"}`, Error: ""}
	if res := Serve(context.Background(), pageErr, bridge); !res.IsError {
		t.Fatalf("page error result = %+v", res)
	}
	guarded.out = wire.BrowserRunResult{}
	guarded.err = errors.New("node failed")
	if res := Serve(context.Background(), pageErr, bridge); !res.IsError {
		t.Fatalf("backend error result = %+v", res)
	}
	if got := proto.TextResult("x", true); !got.IsError {
		t.Fatal("sanity")
	}
}
