package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func callToolchainRoute(h *Hub, role, rawQuery string) *httptest.ResponseRecorder {
	target := "/api/v1/machines/m1/toolchain"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.SetPathValue("mid", "m1")
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	h.machineToolchain(w, r)
	return w
}

func TestMachineToolchainRouteNeedsAFullDevice(t *testing.T) {
	tn := newTermNode(t)
	h := tn.hub
	for _, role := range []string{roleAnswer, roleExtension, roleLink} {
		w := callToolchainRoute(h, role, "")
		if w.Code != http.StatusForbidden {
			t.Errorf("GET toolchain: %s was let through: %d", role, w.Code)
		}
	}
	if got := tn.await(t, 0); len(got) != 0 {
		t.Fatalf("the node heard of a refused request: %q", got)
	}

	const sample = `{"os":"linux","arch":"amd64","cached":false,"cache_ttl_sec":60,"tools":[],"agent_clis":[],"environment":{}}`
	tn.answers = map[string]any{proto.MethodMachineToolchain: json.RawMessage(sample)}

	w := callToolchainRoute(h, roleFull, "")
	if w.Code != http.StatusOK || w.Body.String() != sample {
		t.Fatalf("GET toolchain = %d %s", w.Code, w.Body.String())
	}
	got := tn.await(t, 1)
	if len(got) != 1 || got[0] != proto.MethodMachineToolchain {
		t.Fatalf("node log = %q", got)
	}
	tn.mu.Lock()
	args := tn.args[proto.MethodMachineToolchain]
	tn.mu.Unlock()
	if args != `{}` {
		t.Errorf("node params without refresh = %s, want {}", args)
	}

	// refresh=1 forwards refresh:true to the node.
	w = callToolchainRoute(h, roleFull, "refresh=1")
	if w.Code != http.StatusOK {
		t.Fatalf("GET toolchain?refresh=1 = %d %s", w.Code, w.Body.String())
	}
	tn.await(t, 2)
	tn.mu.Lock()
	args = tn.args[proto.MethodMachineToolchain]
	tn.mu.Unlock()
	if args != `{"refresh":true}` {
		t.Errorf("node params with refresh=1 = %s, want {\"refresh\":true}", args)
	}
}

func callAgentCLIInstallRoute(h *Hub, role, cli string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/machines/m1/agent-clis/"+cli+"/install", nil)
	r.SetPathValue("mid", "m1")
	r.SetPathValue("cli", cli)
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	h.machineAgentCLIInstall(w, r)
	return w
}

func callAgentCLIStatusRoute(h *Hub, role, rawQuery string) *httptest.ResponseRecorder {
	target := "/api/v1/machines/m1/agent-clis/install"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.SetPathValue("mid", "m1")
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	h.machineAgentCLIStatus(w, r)
	return w
}

func TestMachineAgentCLIRoutesRequireFullDeviceAndHandleOldNodes(t *testing.T) {
	tn := newTermNode(t)
	h := tn.hub
	for _, role := range []string{roleAnswer, roleExtension, roleLink} {
		if w := callAgentCLIInstallRoute(h, role, "claude"); w.Code != http.StatusForbidden {
			t.Errorf("POST agent-clis install: %s was let through: %d", role, w.Code)
		}
		if w := callAgentCLIStatusRoute(h, role, ""); w.Code != http.StatusForbidden {
			t.Errorf("GET agent-clis status: %s was let through: %d", role, w.Code)
		}
	}
	if got := tn.await(t, 0); len(got) != 0 {
		t.Fatalf("the node heard of a refused request: %q", got)
	}

	// Older node without machine.agent_cli.install returns 409 node_outdated so clients fall back to manual instructions.
	tn.answers = map[string]any{
		proto.MethodAgentCLIInstall: &rpc.Error{Message: "unknown method " + proto.MethodAgentCLIInstall},
		proto.MethodAgentCLIStatus:  &rpc.Error{Message: "unknown method " + proto.MethodAgentCLIStatus},
	}
	wOld := callAgentCLIInstallRoute(h, roleFull, "claude")
	if wOld.Code != http.StatusConflict || !strings.Contains(wOld.Body.String(), `"code":"`+proto.CodeNodeOutdated+`"`) {
		t.Fatalf("old node POST install = %d %s, want 409 node_outdated", wOld.Code, wOld.Body.String())
	}
	wOldStatus := callAgentCLIStatusRoute(h, roleFull, "cli=claude")
	if wOldStatus.Code != http.StatusConflict || !strings.Contains(wOldStatus.Body.String(), `"code":"`+proto.CodeNodeOutdated+`"`) {
		t.Fatalf("old node GET status = %d %s, want 409 node_outdated", wOldStatus.Code, wOldStatus.Body.String())
	}

	// Connect fake assistant bus peer to verify readiness invalidation when installed.
	invalidated := make(chan string, 4)
	hubIn, assistantOut := io.Pipe()
	assistantIn, hubOut := io.Pipe()
	hp := rpc.New("hub", hubOut)
	ap := rpc.New("assistant", assistantOut)
	ap.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == assistantwire.MethodReadinessInvalidate {
			var p assistantwire.ReadinessInvalidateParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			invalidated <- string(p.MachineID)
			return map[string]any{}, nil
		}
		return nil, errors.New("unknown method " + method)
	}
	go func() { _ = hp.Serve(context.Background(), hubIn) }()
	go func() { _ = ap.Serve(context.Background(), assistantIn) }()
	t.Cleanup(func() {
		hp.Close(io.EOF)
		ap.Close(io.EOF)
		_ = hubIn.Close()
		_ = assistantIn.Close()
		_ = hubOut.Close()
		_ = assistantOut.Close()
	})
	helloed := make(chan struct{})
	close(helloed)
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{busAssistant: {peer: hp, helloed: helloed}}
	h.bus.mu.Unlock()

	const installingSample = `{"cli":"claude","state":"installing","step":"downloading installer"}`
	const installedReport = `{"supported":["claude","codex"],"clis":[{"cli":"claude","state":"installed","version":"2.1.500","path":"/home/dev/.local/bin/claude"}]}`
	tn.answers = map[string]any{
		proto.MethodAgentCLIInstall: json.RawMessage(installingSample),
		proto.MethodAgentCLIStatus:  json.RawMessage(installedReport),
	}

	wInstall := callAgentCLIInstallRoute(h, roleFull, "claude")
	if wInstall.Code != http.StatusOK || wInstall.Body.String() != installingSample {
		t.Fatalf("POST install = %d %s", wInstall.Code, wInstall.Body.String())
	}
	select {
	case mid := <-invalidated:
		t.Fatalf("unexpected readiness invalidate while still installing: %s", mid)
	default:
	}

	wStatus := callAgentCLIStatusRoute(h, roleFull, "cli=claude&invalidate_if_installed=1")
	if wStatus.Code != http.StatusOK || wStatus.Body.String() != installedReport {
		t.Fatalf("GET status = %d %s", wStatus.Code, wStatus.Body.String())
	}
	select {
	case mid := <-invalidated:
		if mid != "m1" {
			t.Fatalf("invalidated machine = %q, want m1", mid)
		}
	default:
		t.Fatal("expected assistant.readiness.invalidate after status reported installed")
	}
}
