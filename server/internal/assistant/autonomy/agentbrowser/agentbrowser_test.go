package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	extbrowser "github.com/nwverse/persona/server/internal/extmgr/agentbrowser"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeBridge struct {
	reqs   []extbrowser.Request
	revs   []extbrowser.Revocation
	result proto.ToolResult
	revErr proto.ToolResult
}

func (f *fakeBridge) AgentBrowser(_ context.Context, req extbrowser.Request) proto.ToolResult {
	f.reqs = append(f.reqs, req)
	if f.result.Content == nil {
		return proto.TextResult("bridge-ok", false)
	}
	return f.result
}

func (f *fakeBridge) AgentBrowserRevoke(_ context.Context, rev extbrowser.Revocation) proto.ToolResult {
	f.revs = append(f.revs, rev)
	if f.revErr.Content == nil {
		return proto.TextResult(`{"closed":1,"failed":0}`, false)
	}
	return f.revErr
}

func trustWith(provenance permissionmodel.ContentProvenance) autonomy.TrustDecision {
	return autonomy.EvaluateCaller(autonomy.NewCallerContext("guided", "mac", "s1").WithContentProvenance(provenance))
}

type testHost struct {
	policy  func(context.Context) Policy
	trust   func(context.Context, string, string, ...bool) autonomy.TrustDecision
	guest   func(context.Context, string, string) ([]string, bool, error)
	session func(string, string) (proto.Session, bool)
	bridge  func() (Bridge, bool)
}

func (h *testHost) Policy(ctx context.Context) Policy { return h.policy(ctx) }
func (h *testHost) Trust(ctx context.Context, machine, session string, ownerChannel ...bool) autonomy.TrustDecision {
	return h.trust(ctx, machine, session, ownerChannel...)
}
func (h *testHost) Guest(ctx context.Context, machine, session string) ([]string, bool, error) {
	return h.guest(ctx, machine, session)
}
func (h *testHost) Session(machine, session string) (proto.Session, bool) {
	return h.session(machine, session)
}
func (h *testHost) Bridge() (Bridge, bool) { return h.bridge() }

func baseHost(bridge *fakeBridge) *testHost {
	return &testHost{
		policy: func(context.Context) Policy { return permissionmodel.DeveloperVelocityPreset() },
		trust: func(context.Context, string, string, ...bool) autonomy.TrustDecision {
			return trustWith(permissionmodel.ProvenanceOwner)
		},
		guest: func(context.Context, string, string) ([]string, bool, error) { return nil, false, nil },
		session: func(machine, session string) (proto.Session, bool) {
			if machine != "mac" {
				return proto.Session{}, false
			}
			if session == "s1" {
				return proto.Session{SessionID: "s1", MachineID: "mac"}, true
			}
			return proto.Session{}, false
		},
		bridge: func() (Bridge, bool) { return bridge, bridge != nil },
	}
}

func callJSON(action string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"action": action, "session_id": "s1", "runtime_id": "rt-1",
		"machine": "mac", "slot": "main", "full": true,
		"allowed_sites": []string{"https://example.com/"},
	})
	return raw
}

func TestAgentBrowserHubBridgeAllowsOwnerReadAndPassesPolicy(t *testing.T) {
	bridge := &fakeBridge{}
	host := baseHost(bridge)
	res := Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionLook), host)
	if res.IsError || len(bridge.reqs) != 1 {
		t.Fatalf("handle = %+v reqs=%d", res, len(bridge.reqs))
	}
	req := bridge.reqs[0]
	if req.Action() != permissionmodel.AgentBrowserActionLook || req.CallerMachine() != "mac" || req.SessionID() != "s1" || req.RuntimeID() != "rt-1" ||
		req.TargetMachine() != "mac" || req.Slot() != "main" || !req.Full() || req.Guest() || req.InheritedCeiling() != "" {
		t.Fatalf("request = %+v", req)
	}
	if req.Trigger().Source != permissionmodel.TriggerOwnerDirect || req.Trigger().Provenance != permissionmodel.ProvenanceOwner {
		t.Fatalf("trigger = %+v", req.Trigger())
	}
	if req.Policy().Workspace.Tier != permissionmodel.WorkspaceFullAccess || len(req.AllowedSites()) != 1 || req.AllowedSites()[0] != "https://example.com/" {
		t.Fatalf("policy/sites = %+v %+v", req.Policy(), req.AllowedSites())
	}
}

func TestAgentBrowserHubBridgeRejectsGuestsAssistantAndBadRequests(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*testHost)
		raw    json.RawMessage
	}{
		{"guest flag", func(h *testHost) {
			h.guest = func(context.Context, string, string) ([]string, bool, error) { return nil, true, nil }
		}, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"guest error", func(h *testHost) {
			h.guest = func(context.Context, string, string) ([]string, bool, error) { return nil, false, errors.New("store") }
		}, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"assistant session", func(h *testHost) {
			h.session = func(string, string) (proto.Session, bool) {
				return proto.Session{SessionID: "s1", Assistant: true}, true
			}
		}, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"unknown session", func(h *testHost) {
			h.session = func(string, string) (proto.Session, bool) { return proto.Session{}, false }
		}, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"missing bridge", func(h *testHost) { h.bridge = func() (Bridge, bool) { return nil, false } }, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"invalid policy", func(h *testHost) { h.policy = func(context.Context) Policy { return permissionmodel.Policy{} } }, callJSON(permissionmodel.AgentBrowserActionLook)},
		{"raw session arg", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.look","session_id":"s1","runtime_id":"rt-1","machine":"mac","session":"persona-x"}`)},
		{"unknown field", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.look","session_id":"s1","runtime_id":"rt-1","machine":"mac","cdp":"Target.getTargets"}`)},
		{"caller read_only hint", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.run","session_id":"s1","runtime_id":"rt-1","machine":"mac","slot":"main","allowed_sites":["https://example.com"],"script":"const m=['ev','aluate'].join(''); return await page[m]('1+1');","read_only":true}`)},
		{"navigate action", func(h *testHost) {}, callJSON(permissionmodel.AgentBrowserActionNavigate)},
		{"secret fill action", func(h *testHost) {}, callJSON(permissionmodel.AgentBrowserActionSecretFill)},
		{"cookie action", func(h *testHost) {}, callJSON(permissionmodel.AgentBrowserActionCookieAccess)},
		{"policy change", func(h *testHost) {}, callJSON(permissionmodel.AgentBrowserActionPolicyChange)},
		{"bad session id", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.look","session_id":"../x","runtime_id":"rt-1","machine":"mac"}`)},
		{"bad runtime id", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.look","session_id":"s1","runtime_id":"bad id","machine":"mac"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &fakeBridge{}
			host := baseHost(bridge)
			tc.mutate(host)
			res := Handle(context.Background(), "mac", tc.raw, host)
			if !res.IsError || len(bridge.reqs) != 0 {
				t.Fatalf("request accepted: %+v reqs=%d", res, len(bridge.reqs))
			}
		})
	}
}

func TestAgentBrowserHubBridgeInheritedCeilingAndTriggerAxis(t *testing.T) {
	bridge := &fakeBridge{}
	host := baseHost(bridge)
	host.policy = func(context.Context) Policy { return permissionmodel.StrictControlPreset() }
	host.session = func(_ string, session string) (proto.Session, bool) {
		switch session {
		case "s1":
			return proto.Session{SessionID: "s1", MachineID: "mac", ParentSessionID: "parent"}, true
		case "parent":
			return proto.Session{SessionID: "parent", MachineID: "mac"}, true
		}
		return proto.Session{}, false
	}
	host.trust = func(_ context.Context, _ string, session string, _ ...bool) autonomy.TrustDecision {
		if session == "parent" {
			return trustWith(permissionmodel.ProvenanceUntrustedExternal)
		}
		return trustWith(permissionmodel.ProvenanceOwner)
	}
	res := Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionLook), host)
	if res.IsError || len(bridge.reqs) != 1 {
		t.Fatalf("handle = %+v reqs=%d", res, len(bridge.reqs))
	}
	if got := bridge.reqs[0].InheritedCeiling(); got != permissionmodel.OutcomeDeny {
		t.Fatalf("inherited ceiling = %q, want deny from tainted parent under strict control", got)
	}

	// Untrusted child trigger provenance is passed to the evaluator on the Trigger Trust Axis.
	host2 := baseHost(bridge)
	host2.trust = func(context.Context, string, string, ...bool) autonomy.TrustDecision {
		return trustWith(permissionmodel.ProvenanceUntrustedExternal)
	}
	bridge.reqs = nil
	_ = Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionLook), host2)
	if len(bridge.reqs) != 1 || bridge.reqs[0].Trigger().Provenance != permissionmodel.ProvenanceUntrustedExternal {
		t.Fatalf("untrusted provenance not forwarded: %+v", bridge.reqs)
	}

	// Missing, guest, cyclic and over-deep parent chains fail closed.
	for name, mutate := range map[string]func(*testHost){
		"missing parent": func(h *testHost) {
			h.session = func(_ string, s string) (proto.Session, bool) {
				if s == "s1" {
					return proto.Session{SessionID: "s1", ParentSessionID: "gone"}, true
				}
				return proto.Session{}, false
			}
		},
		"guest parent": func(h *testHost) {
			h.session = func(_ string, s string) (proto.Session, bool) {
				if s == "s1" {
					return proto.Session{SessionID: "s1", ParentSessionID: "parent"}, true
				}
				return proto.Session{SessionID: s}, true
			}
			h.guest = func(_ context.Context, _ string, s string) ([]string, bool, error) { return nil, s == "parent", nil }
		},
		"cyclic parent": func(h *testHost) {
			h.session = func(_ string, s string) (proto.Session, bool) {
				return proto.Session{SessionID: s, ParentSessionID: "other"}, true
			}
		},
		"deep parent": func(h *testHost) {
			h.session = func(_ string, s string) (proto.Session, bool) {
				return proto.Session{SessionID: s, ParentSessionID: "next"}, true
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			bridge := &fakeBridge{}
			host := baseHost(bridge)
			host.policy = func(context.Context) Policy { return permissionmodel.DeveloperVelocityPreset() }
			mutate(host)
			_ = Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionLook), host)
			if len(bridge.reqs) != 1 || bridge.reqs[0].InheritedCeiling() != permissionmodel.OutcomeDeny {
				t.Fatalf("inherited ceiling = %+v", bridge.reqs)
			}
		})
	}
}

func TestAgentBrowserHubBridgeForwardsRunDownloadAndWorkspace(t *testing.T) {
	bridge := &fakeBridge{}
	host := baseHost(bridge)
	host.session = func(machine, session string) (proto.Session, bool) {
		if machine != "mac" || session != "s1" {
			return proto.Session{}, false
		}
		return proto.Session{SessionID: "s1", MachineID: "mac", Cwd: "/work/project", WorkspaceCwd: "/work/real-project"}, true
	}
	runRaw := json.RawMessage(`{"action":"agent.browser.run","session_id":"s1","runtime_id":"rt-1","machine":"mac","slot":"main","allowed_sites":["https://example.com"],"script":"return await page.title();","timeout_ms":120000}`)
	res := Handle(context.Background(), "mac", runRaw, host)
	if res.IsError || len(bridge.reqs) != 1 {
		t.Fatalf("run handle = %+v reqs=%d", res, len(bridge.reqs))
	}
	req := bridge.reqs[0]
	if req.Action() != permissionmodel.AgentBrowserActionRun || req.Script() != "return await page.title();" ||
		req.TimeoutMS() != 120000 || req.WorkspaceRoot() != "/work/real-project" || req.TargetMachine() != "mac" || req.Slot() != "main" {
		t.Fatalf("run request = %+v script=%q timeout=%d root=%q", req, req.Script(), req.TimeoutMS(), req.WorkspaceRoot())
	}
	if req.Trigger().Source != permissionmodel.TriggerOwnerDirect || req.InheritedCeiling() != "" {
		t.Fatalf("run trigger/ceiling = %+v %q", req.Trigger(), req.InheritedCeiling())
	}
	bridge.reqs = nil
	downloadRaw := json.RawMessage(`{"action":"agent.browser.download","session_id":"s1","runtime_id":"rt-1","machine":"mac","slot":"work","allowed_sites":["https://example.com"],"filename":"report.pdf"}`)
	res = Handle(context.Background(), "mac", downloadRaw, host)
	if res.IsError || len(bridge.reqs) != 1 {
		t.Fatalf("download handle = %+v reqs=%d", res, len(bridge.reqs))
	}
	dl := bridge.reqs[0]
	if dl.Action() != permissionmodel.AgentBrowserActionDownload || dl.Filename() != "report.pdf" ||
		dl.WorkspaceRoot() != "/work/real-project" || dl.Slot() != "work" {
		t.Fatalf("download request = %+v filename=%q root=%q", dl, dl.Filename(), dl.WorkspaceRoot())
	}
	// Cwd falls back when WorkspaceCwd is absent.
	bridge.reqs = nil
	host.session = func(machine, session string) (proto.Session, bool) {
		return proto.Session{SessionID: "s1", MachineID: "mac", Cwd: "/work/fallback"}, machine == "mac"
	}
	if res := Handle(context.Background(), "mac", downloadRaw, host); res.IsError || bridge.reqs[0].WorkspaceRoot() != "/work/fallback" {
		t.Fatalf("fallback root = %+v reqs=%+v", res, bridge.reqs)
	}
}

func TestAgentBrowserHubBridgeRunDownloadRejectsBadInputAndClosedSessions(t *testing.T) {
	bad := []struct {
		name   string
		mutate func(*testHost)
		raw    json.RawMessage
	}{
		{"session override", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.run","session_id":"s1","runtime_id":"rt-1","machine":"mac","script":"return 1;","session":"persona-x"}`)},
		{"raw cdp arg", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.run","session_id":"s1","runtime_id":"rt-1","machine":"mac","script":"return 1;","cdp":"Target.getTargets"}`)},
		{"secret fill action", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.secret_fill","session_id":"s1","runtime_id":"rt-1","machine":"mac"}`)},
		{"policy change action", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.policy_change","session_id":"s1","runtime_id":"rt-1","machine":"mac"}`)},
		{"cookie action", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.cookie_access","session_id":"s1","runtime_id":"rt-1","machine":"mac"}`)},
		{"navigate action", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.navigate","session_id":"s1","runtime_id":"rt-1","machine":"mac"}`)},
		{"download traversal filename is forwarded only", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.download","session_id":"s1","runtime_id":"rt-1","machine":"mac","filename":"../x"}`)},
		{"revoke bad reason", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.revoke","session_id":"s1","reason":"nope"}`)},
		{"revoke unscoped", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.revoke","reason":"kill_switch"}`)},
		{"revoke bad task space", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.revoke","session_id":"s1","reason":"kill_switch","task_spaces":["persona-x"]}`)},
		{"revoke bad session", func(h *testHost) {}, json.RawMessage(`{"action":"agent.browser.revoke","session_id":"../x","reason":"kill_switch"}`)},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &fakeBridge{}
			host := baseHost(bridge)
			tc.mutate(host)
			res := Handle(context.Background(), "mac", tc.raw, host)
			if tc.name == "download traversal filename is forwarded only" {
				// Hub forwards to the bridge, which re-validates filename hygiene fail-closed.
				if res.IsError || len(bridge.reqs) != 1 || bridge.reqs[0].Filename() != "../x" {
					t.Fatalf("expected bridge forwarding for hygiene check: %+v", res)
				}
				return
			}
			if !res.IsError || len(bridge.reqs) != 0 || len(bridge.revs) != 0 {
				t.Fatalf("bad input accepted: %+v reqs=%d revs=%d", res, len(bridge.reqs), len(bridge.revs))
			}
		})
	}
}

func TestAgentBrowserHubBridgeRevokeAndClosedSessionCleanup(t *testing.T) {
	bridge := &fakeBridge{}
	host := baseHost(bridge)
	revokeRaw := json.RawMessage(`{"action":"agent.browser.revoke","session_id":"s1","runtime_id":"rt-1","reason":"kill_switch","task_spaces":["agent-0123456789abcdef01234567-main"]}`)
	res := Handle(context.Background(), "mac", revokeRaw, host)
	if res.IsError || len(bridge.revs) != 1 {
		t.Fatalf("revoke handle = %+v revs=%d", res, len(bridge.revs))
	}
	if rev := bridge.revs[0]; rev.Reason() != "kill_switch" || rev.SessionID() != "s1" || len(rev.TaskSpaces()) != 1 {
		t.Fatalf("revocation = %+v", rev)
	}
	// Revocation is accepted even when the session no longer exists.
	host.session = func(string, string) (proto.Session, bool) { return proto.Session{}, false }
	bridge.revs = nil
	if res := Handle(context.Background(), "mac", json.RawMessage(`{"action":"agent.browser.revoke","session_id":"gone-session","reason":"gate_off"}`), host); res.IsError || len(bridge.revs) != 1 || bridge.revs[0].Reason() != "gate_off" {
		t.Fatalf("closed-session revocation = %+v revs=%+v", res, bridge.revs)
	}
	// A browser call for a missing session actively revokes its spaces before denying.
	bridge.revs = nil
	if res := Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionLook), host); !res.IsError {
		t.Fatalf("missing session look accepted: %+v", res)
	}
	if len(bridge.revs) != 1 || bridge.revs[0].Reason() != "session_closed" || bridge.revs[0].SessionID() != "s1" {
		t.Fatalf("missing session did not revoke: %+v", bridge.revs)
	}
	// Archived/closed sessions fail closed and revoke.
	host.session = func(string, string) (proto.Session, bool) {
		return proto.Session{SessionID: "s1", MachineID: "mac", Archived: true}, true
	}
	bridge.revs = nil
	if res := Handle(context.Background(), "mac", callJSON(permissionmodel.AgentBrowserActionDownload), host); !res.IsError {
		t.Fatalf("archived session accepted: %+v", res)
	}
	if len(bridge.revs) != 1 || bridge.revs[0].Reason() != "session_closed" {
		t.Fatalf("archived session did not revoke: %+v", bridge.revs)
	}
}

func TestAgentBrowserHubBridgeGlobalTaskSpaceRevocation(t *testing.T) {
	bridge := &fakeBridge{}
	host := baseHost(bridge)
	raw := json.RawMessage(`{"action":"agent.browser.revoke","session_id":"","reason":"kill_switch","task_spaces":["agent-0123456789abcdef01234567-main","agent-89abcdef0123456789abcdef-work"]}`)
	res := Handle(context.Background(), "mac", raw, host)
	if res.IsError || len(bridge.revs) != 1 {
		t.Fatalf("global revoke = %+v revs=%d", res, len(bridge.revs))
	}
	rev := bridge.revs[0]
	if rev.Reason() != "kill_switch" || rev.SessionID() != "" || len(rev.TaskSpaces()) != 2 {
		t.Fatalf("global revoke request = %+v", rev)
	}
}
