package models

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type syntheticNetErr struct {
	msg     string
	timeout bool
}

func (e syntheticNetErr) Error() string   { return e.msg }
func (e syntheticNetErr) Timeout() bool   { return e.timeout }
func (e syntheticNetErr) Temporary() bool { return true }

func TestIsLauncherQueryReconnecting(t *testing.T) {
	reconnectCases := []struct {
		name string
		err  error
	}{
		{"ErrReconnecting", apierr.ErrReconnecting},
		{"ErrSuspended", rpc.ErrSuspended},
		{"ErrOffline", apierr.ErrOffline},
		{"ErrClosed", rpc.ErrClosed},
		{"io.EOF", io.EOF},
		{"io.ErrUnexpectedEOF", io.ErrUnexpectedEOF},
		{"net.ErrClosed", net.ErrClosed},
		{"DeadlineExceeded", context.DeadlineExceeded},
		{"net timeout", syntheticNetErr{msg: "i/o timeout", timeout: true}},
		{"net reset", syntheticNetErr{msg: "connection reset by peer", timeout: false}},
		{"rpc node_reconnecting", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"}},
		{"rpc node_closed", &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "closed"}},
		{"rpc machine_offline", &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}},
		{"rpc no_device", &rpc.Error{Code: devicewire.CodeNoDevice, Message: "no device"}},
		{"rpc deadline", &rpc.Error{Code: devicewire.CodeDeadline, Message: "timed out"}},
		{"rpc timeout", &rpc.Error{Code: "timeout", Message: "timed out"}},
		{"rpc node_unreachable", &rpc.Error{Code: "node_unreachable", Message: "unreachable"}},
		{"rpc bad_gateway", &rpc.Error{Code: "bad_gateway", Message: "502"}},
		{"bare 502", errors.New("502")},
		{"502 colon", errors.New("502: connection closed")},
		{"http 502 bad gateway", errors.New("HTTP 502 Bad Gateway")},
		{"http/1.1 502", errors.New("HTTP/1.1 502")},
		{"status=502", errors.New("proxy status=502")},
		{"gateway 502", errors.New("gateway 502")},
		{"upstream 502 connection closed", errors.New("upstream 502: connection closed")},
		{"internal connection closed", &rpc.Error{Code: "internal", Message: "connection closed"}},
		{"internal node offline", &rpc.Error{Code: "internal", Message: "node offline"}},
		{"untyped i/o timeout", errors.New("dial tcp: i/o timeout")},
	}
	for _, tc := range reconnectCases {
		if !IsLauncherQueryReconnecting(tc.err) {
			t.Errorf("%s (%v): got false, want true", tc.name, tc.err)
		}
	}

	nonReconnectCases := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"context.Canceled", context.Canceled},
		{"launcher_missing", &rpc.Error{Code: proto.CodeLauncherMissing, Message: "entry not found"}},
		{"claude_missing", &rpc.Error{Code: proto.CodeClaudeMissing, Message: "claude missing"}},
		{"not_found", &rpc.Error{Code: proto.CodeNotFound, Message: "not found"}},
		{"provider 404", &rpc.Error{Code: "internal", Message: "Gemini provider model list answered HTTP 404"}},
		{"provider 401", &rpc.Error{Code: "internal", Message: "Gemini provider model list answered HTTP 401"}},
		{"missing key", &rpc.Error{Code: "internal", Message: "GEMINI_API_KEY is not set. Set it on the managed agy launcher or companion."}},
		{"db restarting", errors.New("database is restarting")},
		{"unsupported listing", errors.New("no launcher list here")},
		{"false positive exit code 1502", errors.New("exit code 1502 failed")},
		{"false positive 502 items", errors.New("502 items rejected")},
		{"false positive port 8502", errors.New("port 8502 in use")},
	}
	for _, tc := range nonReconnectCases {
		if IsLauncherQueryReconnecting(tc.err) {
			t.Errorf("%s (%v): got true, want false", tc.name, tc.err)
		}
	}
}

func TestIsLauncherQueryTimeout(t *testing.T) {
	for _, err := range []error{
		context.DeadlineExceeded,
		syntheticNetErr{msg: "i/o timeout", timeout: true},
		&rpc.Error{Code: "timeout", Message: "shell timed out"},
		&rpc.Error{Code: devicewire.CodeDeadline, Message: "deadline exceeded"},
	} {
		if !IsLauncherQueryTimeout(err) {
			t.Errorf("IsLauncherQueryTimeout(%v) = false, want true", err)
		}
	}
	for _, err := range []error{
		nil,
		&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"},
		&rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"},
		errors.New("HTTP 502 Bad Gateway"),
	} {
		if IsLauncherQueryTimeout(err) {
			t.Errorf("IsLauncherQueryTimeout(%v) = true, want false", err)
		}
	}
}

func TestReconnectingLauncherErrorOnPreservesMachineNameInAllLocales(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		w := modelErrorWriter{httptest.NewRecorder(), lang}
		apierr.Call(w, ReconnectingLauncherErrorOn("node-alpha", apierr.ErrReconnecting))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503 (body: %s)", lang, w.Code, w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: unmarshal: %v", lang, err)
		}
		wantErr := i18n.T(lang, "rpc-errors.reconnecting")
		wantUserMsg := i18n.T(lang, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "node-alpha"})
		if body["code"] != devicewire.CodeNodeReconnecting || body["delivered"] != "none" || body["retryable"] != true {
			t.Fatalf("%s: bad metadata: %v", lang, body)
		}
		if body["machine_name"] != "node-alpha" {
			t.Fatalf("%s: machine_name = %v, want node-alpha (body: %v)", lang, body["machine_name"], body)
		}
		if body["error"] != wantErr {
			t.Fatalf("%s: error = %q, want %q", lang, body["error"], wantErr)
		}
		if body["user_message"] != wantUserMsg {
			t.Fatalf("%s: user_message = %q, want %q", lang, body["user_message"], wantUserMsg)
		}
		if body["action"] == "connect_model" {
			t.Fatalf("%s: unexpected connect_model action: %v", lang, body)
		}
	}
}

func TestHandleCarriedPickRefusalAndPassThroughPickError(t *testing.T) {
	reconn := ReconnectingLauncherErrorOn("node-alpha", apierr.ErrReconnecting)
	if !IsReconnectingRPCError(reconn) || !PassThroughPickError(reconn) {
		t.Fatalf("node_reconnecting must be recognized as pass-through pick error")
	}
	dropped := false
	got := HandleCarriedPickRefusal(reconn, func() { dropped = true })
	if dropped {
		t.Fatal("node_reconnecting must not drop the carried pick")
	}
	if !IsReconnectingRPCError(got) {
		t.Fatalf("node_reconnecting must pass through unchanged, got %v", got)
	}
	var pe *PickError
	if errors.As(got, &pe) {
		t.Fatalf("node_reconnecting must not be wrapped as PickError: %v", pe)
	}

	// Permanent coded refusal drops the carried pick and preserves its rpc.Error.
	missing := &rpc.Error{Code: proto.CodeLauncherMissing, Message: "missing"}
	dropped = false
	got = HandleCarriedPickRefusal(missing, func() { dropped = true })
	if !dropped {
		t.Fatal("launcher_missing must drop the carried pick")
	}
	var re *rpc.Error
	if !errors.As(got, &re) || re.Code != proto.CodeLauncherMissing {
		t.Fatalf("launcher_missing refusal = %v, want *rpc.Error{Code: launcher_missing}", got)
	}

	// Uncoded refusal drops the carried pick and wraps as 400 PickError.
	dropped = false
	got = HandleCarriedPickRefusal(errors.New("cannot run assistant"), func() { dropped = true })
	if !dropped {
		t.Fatal("uncoded refusal must drop the carried pick")
	}
	if !errors.As(got, &pe) || pe.Status != http.StatusBadRequest {
		t.Fatalf("uncoded refusal = %v, want 400 *PickError", got)
	}
}

func TestMainChatFitAndRefusalSeparateReconnectingFromMissing(t *testing.T) {
	ctx := context.Background()

	t.Run("offline node never reports launcher_missing", func(t *testing.T) {
		for _, reachable := range []bool{true, false} {
			s, f := kindFixtureM7(t)
			f.devices[0].Name = "node-alpha"
			f.devices[0].Online = false
			f.devices[0].Reachable = reachable
			f.launcherList = []proto.Launcher{{Name: "entry-other", Source: "zshrc"}}

			fit := s.MainChatFitState(ctx, "server", "entry-alpha", false)
			if fit.Fit != MainChatFits {
				t.Fatalf("reachable=%v: offline node must return MainChatFits (non-refusing), got %+v", reachable, fit)
			}
			if fit.DiscoveryErr == nil || !IsLauncherQueryReconnecting(fit.DiscoveryErr) {
				t.Fatalf("reachable=%v: expected reconnecting discovery err, got %+v", reachable, fit)
			}
			if err := s.ModelPickRefusal(ctx, "server", "entry-alpha", i18n.En, true); err != nil {
				t.Fatalf("reachable=%v: ModelPickRefusal = %v, want nil while offline", reachable, err)
			}
			if err := s.ExplicitLauncherRefusal(ctx, "server", "entry-alpha"); err != nil {
				t.Fatalf("reachable=%v: ExplicitLauncherRefusal = %v, want nil while offline", reachable, err)
			}
		}
	})

	t.Run("disconnect or 502 or timeout never reports launcher_missing", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"node_reconnecting", &rpc.Error{Code: devicewire.CodeNodeReconnecting, Message: "reconnecting"}},
			{"node_closed", &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"}},
			{"machine_offline", &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}},
			{"no_device", &rpc.Error{Code: devicewire.CodeNoDevice, Message: "no device"}},
			{"upstream_502", errors.New("HTTP 502 Bad Gateway")},
			{"connection_closed", errors.New("upstream 502: connection closed")},
			{"timeout", context.DeadlineExceeded},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f := kindFixtureM7(t)
				f.devices[0].Name = "node-alpha"
				f.nodes = map[string]nodeAnswer{
					assistantwire.DeviceLaunchersList: func(string, json.RawMessage) (any, error) {
						return nil, tc.err
					},
				}

				fit := s.MainChatFitState(ctx, "server", "entry-alpha", false)
				if fit.Fit != MainChatFits {
					t.Fatalf("disconnect must return MainChatFits (non-refusing), got %+v", fit)
				}
				if err := s.ModelPickRefusal(ctx, "server", "entry-alpha", i18n.En, true); err != nil {
					t.Fatalf("ModelPickRefusal on %s = %v, want nil", tc.name, err)
				}
				if err := s.ExplicitLauncherRefusal(ctx, "server", "entry-alpha"); err != nil {
					t.Fatalf("ExplicitLauncherRefusal on %s = %v, want nil", tc.name, err)
				}
			})
		}
	})

	t.Run("null catalog response never reports launcher_missing", func(t *testing.T) {
		s, f := kindFixtureM7(t)
		f.devices[0].Name = "node-alpha"
		f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
			"server": {{Launcher: proto.Launcher{Name: "entry-other", Source: "zshrc"}}},
		}
		f.nodes = map[string]nodeAnswer{
			assistantwire.DeviceLaunchersList: func(string, json.RawMessage) (any, error) {
				return map[string]any{}, nil
			},
		}
		fit := s.MainChatFitState(ctx, "server", "entry-alpha", false)
		if fit.Fit != MainChatFits {
			t.Fatalf("null catalog must return MainChatFits (non-refusing), got %+v", fit)
		}
		if err := s.ModelPickRefusal(ctx, "server", "entry-alpha", i18n.En, true); err != nil {
			t.Fatalf("null catalog ModelPickRefusal = %v, want nil", err)
		}
		if err := s.ExplicitLauncherRefusal(ctx, "server", "entry-alpha"); err != nil {
			t.Fatalf("null catalog ExplicitLauncherRefusal = %v, want nil", err)
		}
	})

	t.Run("online node with authoritative catalog missing entry reports launcher_missing", func(t *testing.T) {
		s, f := kindFixtureM7(t)
		f.devices[0].Name = "node-alpha"
		f.launcherList = []proto.Launcher{{Name: "entry-other", Source: "zshrc"}}

		fit := s.MainChatFitState(ctx, "server", "entry-missing", false)
		if fit.Fit != MainChatGone {
			t.Fatalf("fit = %+v, want MainChatGone", fit)
		}
		err := s.ModelPickRefusal(ctx, "server", "entry-missing", i18n.En, true)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherMissing {
			t.Fatalf("ModelPickRefusal = %v, want %s", err, proto.CodeLauncherMissing)
		}
		err = s.ExplicitLauncherRefusal(ctx, "server", "entry-missing")
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherMissing {
			t.Fatalf("ExplicitLauncherRefusal = %v, want %s", err, proto.CodeLauncherMissing)
		}
	})

	t.Run("online node with authoritative catalog containing entry succeeds", func(t *testing.T) {
		s, f := kindFixtureM7(t)
		f.devices[0].Name = "node-alpha"
		f.launcherList = []proto.Launcher{{Name: "entry-alpha", Source: "zshrc"}}

		fit := s.MainChatFitState(ctx, "server", "entry-alpha", false)
		if fit.Fit != MainChatFits || !fit.Verified {
			t.Fatalf("fit = %+v, want MainChatFits verified", fit)
		}
		if err := s.ModelPickRefusal(ctx, "server", "entry-alpha", i18n.En, true); err != nil {
			t.Fatalf("ModelPickRefusal = %v, want nil", err)
		}
		if err := s.ExplicitLauncherRefusal(ctx, "server", "entry-alpha"); err != nil {
			t.Fatalf("ExplicitLauncherRefusal = %v, want nil", err)
		}
	})
}

func TestLauncherRoutesReturnReconnectingOnConnectivityFailure(t *testing.T) {
	t.Run("GET /api/v1/machines/{mid}/launchers returns 503 node_reconnecting with machine_name on disconnect", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			online bool
			err    error
		}{
			{"node_closed", true, &rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"}},
			{"upstream_502", true, errors.New("HTTP 502 Bad Gateway")},
			{"machine_offline", true, &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"}},
			{"no_device", true, &rpc.Error{Code: devicewire.CodeNoDevice, Message: "no device"}},
			{"timeout_while_offline", false, context.DeadlineExceeded},
			{"coded_deadline_while_offline", false, &rpc.Error{Code: devicewire.CodeDeadline, Message: "deadline exceeded"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.devices = []assistantwire.Device{{ID: "server", Name: "node-alpha", Online: tc.online, Reachable: true}}
				f.nodes = map[string]nodeAnswer{
					assistantwire.DeviceLaunchersList: func(string, json.RawMessage) (any, error) {
						return nil, tc.err
					},
				}
				s := newTestService(t, f)
				rec := request(s, http.MethodGet, "/api/v1/machines/server/launchers?purpose=assistant", "")
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("status = %d, want 503 (body: %s)", rec.Code, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if body["code"] != devicewire.CodeNodeReconnecting || body["retryable"] != true || body["delivered"] != "none" {
					t.Fatalf("body = %v, want code=node_reconnecting retryable=true delivered=none", body)
				}
				if body["machine_name"] != "node-alpha" {
					t.Fatalf("machine_name = %v, want node-alpha (body: %v)", body["machine_name"], body)
				}
				wantUserMsg := i18n.T(i18n.Default, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "node-alpha"})
				if body["user_message"] != wantUserMsg {
					t.Fatalf("user_message = %q, want %q (body: %v)", body["user_message"], wantUserMsg, body)
				}
				if body["action"] == "connect_model" {
					t.Fatalf("must not emit connect_model action: %v", body)
				}
			})
		}
	})

	t.Run("GET /api/v1/machines/{mid}/launchers keeps 502/504 for online coded timeout and deadline", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			err        error
			wantStatus int
			wantCode   string
		}{
			{"coded_timeout", &rpc.Error{Code: "timeout", Message: "shell timed out"}, http.StatusBadGateway, "timeout"},
			{"coded_deadline", &rpc.Error{Code: devicewire.CodeDeadline, Message: "deadline exceeded"}, http.StatusGatewayTimeout, devicewire.CodeDeadline},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.devices = []assistantwire.Device{{ID: "server", Name: "node-alpha", Online: true, Reachable: true}}
				f.nodes = map[string]nodeAnswer{
					assistantwire.DeviceLaunchersList: func(string, json.RawMessage) (any, error) {
						return nil, tc.err
					},
				}
				s := newTestService(t, f)
				rec := request(s, http.MethodGet, "/api/v1/machines/server/launchers?purpose=assistant", "")
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if body["code"] != tc.wantCode {
					t.Fatalf("code = %v, want %q (body: %v)", body["code"], tc.wantCode, body)
				}
				if body["code"] == proto.CodeLauncherMissing || body["action"] == "connect_model" {
					t.Fatalf("online timeout must not emit launcher_missing/connect_model: %v", body)
				}
			})
		}
	})

	t.Run("GET /api/v1/launchers/{name} returns 503 node_reconnecting with and without machine query when offline", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/launchers/entry-alpha?machine=server",
			"/api/v1/launchers/entry-alpha",
		} {
			t.Run(path, func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.devices = []assistantwire.Device{{ID: "server", Name: "node-alpha", Online: false, Reachable: true}}
				s := newTestService(t, f)

				rec := request(s, http.MethodGet, path, "")
				if rec.Code != http.StatusServiceUnavailable {
					t.Fatalf("status = %d, want 503 (body: %s)", rec.Code, rec.Body.String())
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if body["code"] != devicewire.CodeNodeReconnecting || body["retryable"] != true || body["machine_name"] != "node-alpha" {
					t.Fatalf("body = %v, want code=node_reconnecting retryable=true machine_name=node-alpha", body)
				}
				wantUserMsg := i18n.T(i18n.Default, "apierr-apierr.computer_reconnecting", i18n.Args{"machine": "node-alpha"})
				if body["user_message"] != wantUserMsg {
					t.Fatalf("user_message = %q, want %q", body["user_message"], wantUserMsg)
				}
			})
		}
	})

	t.Run("GET /api/v1/launchers/{name} without machine returns 503 on reconnecting sync error", func(t *testing.T) {
		f := newFakeHub().withMachine()
		f.devices = []assistantwire.Device{{ID: "server", Name: "node-alpha", Online: true, Reachable: true}}
		f.nodes = map[string]nodeAnswer{
			assistantwire.DeviceLaunchersList: func(string, json.RawMessage) (any, error) {
				return nil, errors.New("upstream 502: connection closed")
			},
		}
		s := newTestService(t, f)

		rec := request(s, http.MethodGet, "/api/v1/launchers/entry-alpha", "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body: %s)", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if body["code"] != devicewire.CodeNodeReconnecting || body["machine_name"] != "node-alpha" {
			t.Fatalf("body = %v, want code=node_reconnecting machine_name=node-alpha", body)
		}
	})

	t.Run("GET /api/v1/launchers/{name} returns 404 when online node confirms absence", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/launchers/entry-missing?machine=server",
			"/api/v1/launchers/entry-missing",
		} {
			f := newFakeHub().withMachine()
			f.devices = []assistantwire.Device{{ID: "server", Name: "node-alpha", Online: true, Reachable: true}}
			f.launcherList = []proto.Launcher{{Name: "entry-other", Source: "zshrc"}}
			s := newTestService(t, f)

			rec := request(s, http.MethodGet, path, "")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: status = %d, want 404 (body: %s)", path, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("writeLauncherModelsErr maps disconnect and 502 and timeout to 503 node_reconnecting in all locales", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			for _, err := range []error{
				&rpc.Error{Code: devicewire.CodeNodeClosed, Message: "connection closed"},
				&rpc.Error{Code: devicewire.CodeMachineOffline, Message: "offline"},
				&rpc.Error{Code: devicewire.CodeNoDevice, Message: "no device"},
				errors.New("HTTP 502 Bad Gateway"),
				errors.New("upstream 502: connection closed"),
				context.DeadlineExceeded,
			} {
				w := modelErrorWriter{httptest.NewRecorder(), lang}
				writeLauncherModelsErr(w, err)
				if w.Code != http.StatusServiceUnavailable {
					t.Fatalf("%s/%v: status = %d, want 503 (body: %s)", lang, err, w.Code, w.Body.String())
				}
				var body map[string]any
				if uerr := json.Unmarshal(w.Body.Bytes(), &body); uerr != nil {
					t.Fatalf("unmarshal: %v", uerr)
				}
				wantErr := i18n.T(lang, "rpc-errors.reconnecting")
				if body["code"] != devicewire.CodeNodeReconnecting || body["retryable"] != true ||
					body["delivered"] != "none" || body["error"] != wantErr {
					t.Fatalf("%s/%v: body = %v, want code=node_reconnecting error=%q", lang, err, body, wantErr)
				}
				if body["action"] == "connect_model" || strings.Contains(body["error"].(string), "removed") {
					t.Fatalf("%s/%v: unexpected misleading hint in body: %v", lang, err, body)
				}
			}
		}
	})
}
