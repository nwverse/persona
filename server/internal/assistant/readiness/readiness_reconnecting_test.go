package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReadinessReconnectingCopyInAllLocales(t *testing.T) {
	if Blocks(ReadinessStep{State: StepChecking, Code: CodeNodeReconnecting}) {
		t.Fatal("checking node_reconnecting step must not block readiness")
	}
	if Blocks(ReadinessStep{State: StepProblem, Code: CodeNodeReconnecting}) {
		t.Fatal("problem node_reconnecting step must not hold readiness in setup mode")
	}
	s := New(nil)
	titles := map[string]bool{}
	details := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := s.readinessStep(lang, StepClaude, StepChecking, CodeNodeReconnecting, "node-alpha", "entry-alpha", "")
		if st.Title == "" || strings.Contains(st.Title, CodeNodeReconnecting) || !strings.Contains(st.Title, "node-alpha") {
			t.Errorf("%s: bad title %q", lang, st.Title)
		}
		if st.Detail == "" || strings.Contains(st.Detail, CodeNodeReconnecting) || !strings.Contains(st.Detail, "node-alpha") {
			t.Errorf("%s: bad detail %q", lang, st.Detail)
		}
		if st.Action != nil {
			t.Errorf("%s: reconnecting step must not attach an action, got %+v", lang, st.Action)
		}
		titles[st.Title] = true
		details[st.Detail] = true
	}
	if len(titles) != 3 || len(details) != 3 {
		t.Fatalf("expected distinct localized strings in en/zh-Hans/ja: titles=%v details=%v", titles, details)
	}
}

func TestReadinessLauncherLookupSeparatesReconnectingFromMissing(t *testing.T) {
	t.Run("reachable but not online computer reports reconnecting without launcher_missing", func(t *testing.T) {
		f, s, _ := readyMachineRD1(t)
		f.hello.Assistant.Launcher = "entry-alpha"
		f.devices = []assistantwire.Device{{
			ID: "server", Name: "node-alpha", Online: false, Reachable: true, ClaudeVersion: "2.1.308",
		}}
		r := getReadinessRD1(t, s, "", "")
		comp := readinessStepRD1(t, r, StepComputer)
		if comp.State != StepChecking || comp.Code != CodeNodeReconnecting || comp.Action != nil {
			t.Fatalf("computer step = %+v, want checking/%s with nil action", comp, CodeNodeReconnecting)
		}
		cl := readinessStepRD1(t, r, StepClaude)
		if cl.Code == proto.CodeLauncherMissing || (cl.Action != nil && cl.Action.ID == "connect_model") {
			t.Fatalf("claude step must never report launcher_missing/connect_model while reconnecting: %+v", cl)
		}
		if r.Mode != ReadinessFull {
			t.Fatalf("mode = %q, want %q", r.Mode, ReadinessFull)
		}
	})

	disconnectCases := []struct {
		name string
		err  error
		raw  json.RawMessage
	}{
		{name: "rpc node_reconnecting", err: &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"}},
		{name: "rpc node_closed", err: &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"}},
		{name: "rpc machine_offline", err: &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}},
		{name: "apierr ErrReconnecting", err: apierr.ErrReconnecting},
		{name: "rpc ErrSuspended", err: rpc.ErrSuspended},
		{name: "rpc ErrClosed", err: rpc.ErrClosed},
		{name: "io EOF", err: io.EOF},
		{name: "net ErrClosed", err: net.ErrClosed},
		{name: "upstream 502 bad gateway", err: errors.New("HTTP 502 Bad Gateway")},
		{name: "upstream 502 connection closed", err: errors.New("upstream 502: connection closed")},
		{name: "timeout deadline exceeded", err: context.DeadlineExceeded},
		{name: "empty catalog missing launchers field", raw: json.RawMessage(`{}`)},
	}

	for _, tc := range disconnectCases {
		t.Run("disconnect/"+tc.name, func(t *testing.T) {
			f, s, _ := readyMachineRD1(t)
			f.devices = []assistantwire.Device{{
				ID: "server", Name: "node-alpha", Online: true, Reachable: true, ClaudeVersion: "2.1.308",
			}}
			f.hello.Assistant.Launcher = "entry-alpha"
			f.launcherErr = tc.err
			f.launcherRaw = tc.raw

			r := getReadinessRD1(t, s, "", "")
			cl := readinessStepRD1(t, r, StepClaude)
			if cl.State != StepChecking || cl.Code != CodeNodeReconnecting {
				t.Fatalf("claude step = %+v, want state=%q code=%q", cl, StepChecking, CodeNodeReconnecting)
			}
			if cl.Action != nil {
				t.Fatalf("reconnecting claude step must not offer connect_model or any action: %+v", cl.Action)
			}
			if r.Mode != ReadinessFull {
				t.Fatalf("mode = %q, want %q", r.Mode, ReadinessFull)
			}
			wantTitle := i18n.T(i18n.Default, "assistant-readiness.node_reconnecting_title", i18n.Args{"machine": "node-alpha"})
			wantDetail := i18n.T(i18n.Default, "assistant-readiness.node_reconnecting_detail", i18n.Args{"machine": "node-alpha"})
			if cl.Title != wantTitle || cl.Detail != wantDetail {
				t.Fatalf("copy = (%q, %q), want (%q, %q)", cl.Title, cl.Detail, wantTitle, wantDetail)
			}
		})
	}

	t.Run("stale launcher_missing start refusal yields to reconnecting during disconnect", func(t *testing.T) {
		f, s, _ := readyMachineRD1(t)
		f.devices = []assistantwire.Device{{
			ID: "server", Name: "node-alpha", Online: true, Reachable: true, ClaudeVersion: "2.1.308",
		}}
		f.hello.Assistant.Launcher = "entry-alpha"
		s.StartRefused(context.Background(), "server", "entry-alpha", &rpc.Error{
			Code:    proto.CodeLauncherMissing,
			Message: "entry-alpha not found",
		})
		f.launcherErr = errors.New("upstream 502: connection closed")

		r := getReadinessRD1(t, s, "", "")
		cl := readinessStepRD1(t, r, StepClaude)
		if cl.State != StepChecking || cl.Code != CodeNodeReconnecting || cl.Action != nil {
			t.Fatalf("stale launcher_missing must not mask active reconnect: %+v", cl)
		}
		if r.Mode != ReadinessFull {
			t.Fatalf("mode = %q, want %q", r.Mode, ReadinessFull)
		}
	})

	t.Run("online node with authoritative catalog missing entry reports launcher_missing", func(t *testing.T) {
		f, s, _ := readyMachineRD1(t)
		f.devices = []assistantwire.Device{{
			ID: "server", Name: "node-alpha", Online: true, Reachable: true, ClaudeVersion: "2.1.308",
		}}
		f.hello.Assistant.Launcher = "entry-missing"
		f.zshrc = map[string][]proto.Launcher{"server": {{Name: "entry-other", Agent: "claude"}}}

		r := getReadinessRD1(t, s, "", "")
		cl := readinessStepRD1(t, r, StepClaude)
		if cl.State != StepProblem || cl.Code != proto.CodeLauncherMissing {
			t.Fatalf("claude step = %+v, want problem/%s", cl, proto.CodeLauncherMissing)
		}
		if cl.Action == nil || cl.Action.ID != "connect_model" {
			t.Fatalf("action = %+v, want connect_model", cl.Action)
		}
		if r.Mode != ReadinessSetup {
			t.Fatalf("mode = %q, want %q", r.Mode, ReadinessSetup)
		}
	})

	t.Run("expired short parent wait budget keeps healthy slow node unknown instead of reconnecting", func(t *testing.T) {
		f, s, _ := readyMachineRD1(t)
		f.devices = []assistantwire.Device{{
			ID: "server", Name: "node-alpha", Online: true, Reachable: true, ClaudeVersion: "2.1.308",
		}}
		f.hello.Assistant.Launcher = "entry-alpha"
		gate := make(chan struct{})
		t.Cleanup(func() { close(gate) })
		f.launcherGate = gate

		shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if _, found := s.readinessLauncher(shortCtx, "server", "entry-alpha"); found != launcherUnknownHere {
			t.Fatalf("readinessLauncher with expired parent budget = %d, want launcherUnknownHere (%d)", found, launcherUnknownHere)
		}

		r := s.Assess(context.Background(), false, 20*time.Millisecond)
		cl := readinessStepRD1(t, r, StepClaude)
		if cl.Code == CodeNodeReconnecting || cl.Code == proto.CodeLauncherMissing {
			t.Fatalf("short wait budget expiry must not report reconnecting or launcher_missing: %+v", cl)
		}
		if cl.Action != nil {
			t.Fatalf("short wait budget expiry must not emit action: %+v", cl.Action)
		}
	})

	t.Run("online node with authoritative catalog containing entry succeeds normally", func(t *testing.T) {
		f, s, _ := readyMachineRD1(t)
		f.devices = []assistantwire.Device{{
			ID: "server", Name: "node-alpha", Online: true, Reachable: true, ClaudeVersion: "2.1.308",
		}}
		f.hello.Assistant.Launcher = "entry-alpha"
		f.zshrc = map[string][]proto.Launcher{"server": {{Name: "entry-alpha", Agent: "claude"}}}

		r := getReadinessRD1(t, s, "", "")
		cl := readinessStepRD1(t, r, StepClaude)
		if cl.State != StepOK || cl.Code != "" || cl.Action != nil {
			t.Fatalf("claude step = %+v, want ok with no code/action", cl)
		}
		if r.Mode != ReadinessFull {
			t.Fatalf("mode = %q, want %q", r.Mode, ReadinessFull)
		}
	})
}
