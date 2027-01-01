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
	result proto.ToolResult
}

func (f *fakeBridge) AgentBrowserReadOnly(_ context.Context, req extbrowser.Request) proto.ToolResult {
	f.reqs = append(f.reqs, req)
	if f.result.Content == nil {
		return proto.TextResult("bridge-ok", false)
	}
	return f.result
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
		{"run action", func(h *testHost) {}, callJSON(permissionmodel.AgentBrowserActionRun)},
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
