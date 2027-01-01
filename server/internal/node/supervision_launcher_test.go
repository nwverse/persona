package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeLauncherReportsVerifiedSupervisionChannel(t *testing.T) {
	b := newRuntimeDir()
	hello := runtimewire.Hello{Runtime: "opencode", Launcher: "oc"}
	hello.Caps.Assistant = true
	hello.Caps.SupervisionPolicy = false
	h := linkRuntime(t, b, nil, 0, hello)
	l := runtimewire.Launcher{Name: "oc"}
	if got := h.FormLauncher(l); !got.Assistant || got.SupervisionPolicy {
		t.Fatalf("failed probe: %+v", got)
	}
	hello.Caps.SupervisionPolicy = true
	h = linkRuntime(t, b, nil, 0, hello)
	if got := h.FormLauncher(l); !got.SupervisionPolicy {
		t.Fatalf("verified channel absent: %+v", got)
	}
	if got := h.FormLauncher(runtimewire.Launcher{Name: "ordinary"}); got.Assistant || got.SupervisionPolicy {
		t.Fatalf("secondary launcher inherited role: %+v", got)
	}
	hello.Caps.Assistant = false
	h = linkRuntime(t, b, nil, 0, hello)
	if got := h.FormLauncher(l); got.SupervisionPolicy {
		t.Fatalf("non-assistant inherited channel: %+v", got)
	}
}

func TestSupervisionRefusalListsSnapshotWithoutStartingDiscovery(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	tkSetDiscoveryLoaded(false)
	tkSetDiscoveryList([]proto.Launcher{{Name: "local-cc", Source: "zshrc"}, {Name: "grok", Source: "grok", Assistant: true}})
	n := &Node{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		err := n.supervisionRuntimeRefusal(i18n.With(context.Background(), lang)).(*rpc.Error)
		var data struct {
			Launchers []string `json:"launchers"`
			Delivered string   `json:"delivered"`
		}
		if json.Unmarshal(err.Data, &data) != nil || data.Delivered != "none" || len(data.Launchers) != 1 || data.Launchers[0] != "local-cc" || !strings.Contains(err.Message, "local-cc") || strings.Contains(err.Message, "{") {
			t.Fatalf("%s: %v %s", lang, err, err.Data)
		}
	}
}

func TestRuntimeSupervisionRefusalPreservesDeliveryEvidence(t *testing.T) {
	n := &Node{}
	for _, code := range []string{"assistant_supervision_runtime", "assistant_supervision_account"} {
		for _, evidence := range []string{`{}`, `{"delivered":"unknown","retryable":false}`, `{"delivered":"none"}`} {
			original := &rpc.Error{Code: code, Message: "runtime diagnostic", Data: json.RawMessage(evidence)}
			got := n.localizeSupervisionRefusal(i18n.With(context.Background(), i18n.Ja), original).(*rpc.Error)
			var before, after map[string]any
			_ = json.Unmarshal(original.Data, &before)
			_ = json.Unmarshal(got.Data, &after)
			if got.Code != code || after["delivered"] != before["delivered"] || after["retryable"] != before["retryable"] {
				t.Fatalf("changed delivery evidence: %s -> %s", original.Data, got.Data)
			}
			if got.Message == original.Message || strings.Contains(got.Message, "{") {
				t.Fatalf("not localized: %v", got)
			}
		}
	}
}

func TestRuntimeLauncherInboxPolicyGating(t *testing.T) {
	makeConn := func(builtin bool, daemon string, edit func(*runtimewire.Hello)) *runtimeowner.Conn {
		b := newRuntimeDir()
		hello := runtimewire.Hello{Runtime: agyRuntimeID, Agent: agyAgent, Launcher: agyAgent}
		hello.Caps.Assistant = true
		hello.Caps.InboxPolicy = true
		hello.Caps.AssistantEnvironment = true
		hello.Caps.RemoteAgent = false
		if edit != nil {
			edit(&hello)
		}
		var h *runtimeowner.Conn
		if daemon != "" {
			hello.Runtime = daemon
			h = linkDaemon(t, b, nil, daemon, hello)
		} else {
			h = linkRuntime(t, b, nil, 0, hello)
		}
		h.MarkAgy(builtin, false)
		return h
	}
	l := runtimewire.Launcher{Name: agyAgent, Agent: agyAgent}
	if h := makeConn(true, "", nil); !h.InboxPolicy() {
		t.Fatal("verified built-in agy with full caps failed inboxPolicy()")
	}
	if (*runtimeowner.Conn)(nil).InboxPolicy() {
		t.Fatal("nil runtimeConn unexpectedly satisfied inboxPolicy()")
	}
	if got := makeConn(true, "", nil).FormLauncher(l); !got.BuiltinCompanion || !got.Assistant || !got.InboxPolicy {
		t.Fatalf("verified built-in agy with full caps did not advertise InboxPolicy: %+v", got)
	}
	for _, tc := range []struct {
		name             string
		builtin          bool
		daemon           string
		edit             func(*runtimewire.Hello)
		target           runtimewire.Launcher
		wantConnInboxCap bool
	}{
		{"not builtin companion", false, "", nil, l, false},
		{"daemon connection", true, "remote-daemon", nil, l, false},
		{"non-agy runtime", true, "", func(h *runtimewire.Hello) { h.Runtime = "opencode" }, l, false},
		{"non-assistant cap", true, "", func(h *runtimewire.Hello) { h.Caps.Assistant = false }, l, false},
		{"secondary launcher", true, "", nil, runtimewire.Launcher{Name: "other", Agent: agyAgent}, true},
		{"missing inbox_policy cap", true, "", func(h *runtimewire.Hello) { h.Caps.InboxPolicy = false }, l, false},
		{"missing assistant_environment cap", true, "", func(h *runtimewire.Hello) { h.Caps.AssistantEnvironment = false }, l, false},
		{"remote_agent cap", true, "", func(h *runtimewire.Hello) { h.Caps.RemoteAgent = true }, l, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := makeConn(tc.builtin, tc.daemon, tc.edit)
			if got := h.InboxPolicy(); got != tc.wantConnInboxCap {
				t.Fatalf("%s: inboxPolicy() = %v, want %v", tc.name, got, tc.wantConnInboxCap)
			}
			if got := h.FormLauncher(tc.target); got.InboxPolicy {
				t.Fatalf("%s unexpectedly advertised InboxPolicy: %+v", tc.name, got)
			}
		})
	}
}

func TestNodeAssistantInboxRuntimeReturnsLauncherIncompatible(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	called := false
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		called = true
		return map[string]any{"ok": true}, nil
	}
	_, err := n.admitAssistant(context.Background(), assistantMessage{cwd: filepath.Join(n.home, ".persona", "assistant"), launcher: "dsh", text: "Inbox fixture", mode: proto.ModeDefault}, modelExecution{Origin: originInbox, OriginKnown: true})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeLauncherIncompatible {
		t.Fatalf("runtime inbox refusal = %v, want CodeLauncherIncompatible", err)
	}
	var data map[string]any
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("refusal data %s: %v", re.Data, err)
	}
	if data["delivered"] != sessionexec.DeliveredNone || data["retryable"] != false || data["reason"] != "inbox_launcher_unsupported" {
		t.Fatalf("unexpected runtime inbox refusal data: %+v", data)
	}
	if called {
		t.Fatal("refused runtime inbox start unexpectedly invoked runtime")
	}
}
