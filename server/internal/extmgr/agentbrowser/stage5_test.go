package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

type stage5Log struct {
	mu    sync.Mutex
	lines []string
}

func (l *stage5Log) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *stage5Log) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func hasAudit(lines []string, parts ...string) bool {
	for _, line := range lines {
		ok := true
		for _, part := range parts {
			if !strings.Contains(line, part) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func sendPolicyRequest(handler http.Handler, method, path, body string, headers http.Header) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	for k, values := range headers {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func ownerHeaders() http.Header {
	h := http.Header{}
	h.Set(extwire.HeaderRole, "full")
	h.Set(extwire.HeaderDevice, "owner-phone")
	return h
}

func TestAgentBrowserPolicyDefaultOffAtomicPersistenceAndValidation(t *testing.T) {
	dir := t.TempDir()
	store := NewPolicyStore(dir)
	view, err := store.view()
	if err != nil {
		t.Fatalf("default view: %v", err)
	}
	if view.Enabled || view.Preset != permissionmodel.PresetStrictControl || view.RevocationGen != 0 {
		t.Fatalf("default view = %+v", view)
	}
	if len(view.AllowedOrigins) != 0 || len(view.Machines) != 0 || len(view.EffectiveMachines) != 0 {
		t.Fatalf("default collections = %+v", view)
	}
	if view.EffectivePolicy.Preset != permissionmodel.PresetStrictControl {
		t.Fatalf("default effective preset = %q", view.EffectivePolicy.Preset)
	}
	if _, err := os.Stat(filepath.Join(dir, policyFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default store must not create a policy file: %v", err)
	}

	enabled := true
	machines := map[string]bool{"mac": true, "lab": false}
	preset := string(permissionmodel.PresetDeveloperVelocity)
	tracks := trackOverrides{WorkspaceTier: string(permissionmodel.WorkspaceAutoEdit), MoneySpending: string(permissionmodel.PersonalDisabled)}
	origins := []string{"https://Example.com/", "https://*.example.org:8443", "https://example.com"}
	view, changes, err := store.update(policyPatch{
		Enabled: &enabled, Machines: machines, Preset: &preset, Tracks: &tracks, AllowedOrigins: &origins,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !view.Enabled || !view.Machines["mac"] || view.Machines["lab"] || view.RevocationGen != 0 {
		t.Fatalf("updated view = %+v", view)
	}
	if changes.disabledAll || len(changes.disabledMachines) != 0 {
		t.Fatalf("unexpected changes = %+v", changes)
	}
	wantOrigins := []string{"https://*.example.org:8443", "https://example.com"}
	if !slices.Equal(view.AllowedOrigins, wantOrigins) {
		t.Fatalf("allowed origins = %q, want %q", view.AllowedOrigins, wantOrigins)
	}
	if view.EffectivePolicy.Workspace.Tier != permissionmodel.WorkspaceAutoEdit || !view.EffectivePolicy.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("effective workspace = %+v", view.EffectivePolicy.Workspace)
	}
	if view.EffectivePolicy.Personal.MoneySpending.Tier != permissionmodel.PersonalDisabled {
		t.Fatalf("effective money tier = %q", view.EffectivePolicy.Personal.MoneySpending.Tier)
	}
	if !view.EffectiveMachines["mac"] || view.EffectiveMachines["lab"] {
		t.Fatalf("effective machines = %+v", view.EffectiveMachines)
	}
	info, err := os.Stat(filepath.Join(dir, policyFileName))
	if err != nil {
		t.Fatalf("policy file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("policy file permissions = %o, want 600", info.Mode().Perm())
	}

	reloaded := NewPolicyStore(dir)
	again, err := reloaded.view()
	if err != nil {
		t.Fatalf("reload view: %v", err)
	}
	if !again.Enabled || again.Preset != permissionmodel.PresetDeveloperVelocity || !slices.Equal(again.AllowedOrigins, wantOrigins) ||
		again.EffectivePolicy.Personal.MoneySpending.Tier != permissionmodel.PersonalDisabled {
		t.Fatalf("reloaded view = %+v", again)
	}

	badCases := []struct {
		name  string
		patch policyPatch
	}{
		{"origin path", policyPatch{AllowedOrigins: &[]string{"https://example.com/path"}}},
		{"origin wildcard suffix", policyPatch{AllowedOrigins: &[]string{"https://sub.*.example.com"}}},
		{"origin userinfo", policyPatch{AllowedOrigins: &[]string{"https://user:pass@example.com"}}},
		{"origin bad scheme", policyPatch{AllowedOrigins: &[]string{"ftp://example.com"}}},
		{"preset custom", func() policyPatch { p := string(permissionmodel.PresetCustom); return policyPatch{Preset: &p} }()},
		{"preset unknown", func() policyPatch { p := "chaos"; return policyPatch{Preset: &p} }()},
		{"workspace tier", policyPatch{Tracks: &trackOverrides{WorkspaceTier: "root"}}},
		{"personal tier", policyPatch{Tracks: &trackOverrides{HealthPrivacy: "always"}}},
		{"credential tier", policyPatch{Tracks: &trackOverrides{PasswordsLogin: "open"}}},
		{"machine id", policyPatch{Machines: map[string]bool{"../bad": true}}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := store.view()
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.update(tc.patch); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("update error = %v, want ErrInvalidPolicy", err)
			}
			after, err := store.view()
			if err != nil {
				t.Fatal(err)
			}
			if after.Enabled != before.Enabled || !slices.Equal(after.AllowedOrigins, before.AllowedOrigins) || after.Preset != before.Preset {
				t.Fatalf("invalid update mutated state: before=%+v after=%+v", before, after)
			}
		})
	}

	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, policyFileName), []byte(`{"enabled":true,"preset":"strict_control","unknown":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPolicyStore(badDir).view(); err == nil {
		t.Fatal("malformed policy file must fail closed")
	}
	trailingDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(trailingDir, policyFileName), []byte(`{"enabled":false,"preset":"strict_control"}{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPolicyStore(trailingDir).view(); err == nil {
		t.Fatal("trailing policy data must fail closed")
	}
}

func TestAgentBrowserPolicyRoutesOwnerOnlyAuditAndKillSwitch(t *testing.T) {
	dir := t.TempDir()
	log := &stage5Log{}
	var drainMu sync.Mutex
	var drainReasons []string
	var machineOff []string
	mux := http.NewServeMux()
	RegisterPolicyRoutes(mux, dir, log.logf, func(_ context.Context, reason string) proto.ToolResult {
		drainMu.Lock()
		drainReasons = append(drainReasons, reason)
		drainMu.Unlock()
		return proto.TextResult(`{"closed":2,"failed":0}`, false)
	}, func(_ context.Context, id string) {
		drainMu.Lock()
		machineOff = append(machineOff, id)
		drainMu.Unlock()
	})
	owner := ownerHeaders()

	w := sendPolicyRequest(mux, http.MethodGet, "/api/v1/settings/agent-browser", "", owner)
	if w.Code != http.StatusOK {
		t.Fatalf("owner GET status = %d body=%s", w.Code, w.Body.String())
	}
	var initial map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if initial["enabled"] != false {
		t.Fatalf("default GET = %v", initial)
	}

	w = sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser",
		`{"enabled":true,"machines":{"mac":true},"preset":"developer_velocity","allowed_origins":["https://example.com"]}`, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("owner PUT status = %d body=%s", w.Code, w.Body.String())
	}
	if !hasAudit(log.snapshot(), `"operation":"policy_settings_mutation"`, `"outcome":"allow_audit"`) {
		t.Fatalf("missing owner mutation audit: %v", log.snapshot())
	}

	denied := []struct {
		name    string
		headers http.Header
	}{
		{"answer role", http.Header{extwire.HeaderRole: {"answer"}, extwire.HeaderDevice: {"watch"}}},
		{"paired full", http.Header{extwire.HeaderRole: {"full"}, extwire.HeaderPaired: {"1"}, extwire.HeaderDevice: {"phone"}}},
		{"extension token", http.Header{extwire.HeaderRole: {"extension"}, extwire.HeaderExtension: {"repo-ext"}, extwire.HeaderDevice: {"extension:repo-ext"}}},
		{"visitor", http.Header{extwire.HeaderRole: {"guest"}}},
		{"missing identity", http.Header{}},
		{"duplicate role", http.Header{extwire.HeaderRole: {"full", "answer"}, extwire.HeaderDevice: {"phone"}}},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			beforeLen := len(log.snapshot())
			w := sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser", `{"enabled":false}`, tc.headers)
			if w.Code != http.StatusForbidden {
				t.Fatalf("non-owner PUT status = %d body=%s", w.Code, w.Body.String())
			}
			if !hasAudit(log.snapshot()[beforeLen:], `"operation":"policy_settings_mutation"`, `"outcome":"deny"`, `"requires_audit":true`) {
				t.Fatalf("missing denied mutation audit: %v", log.snapshot()[beforeLen:])
			}
			beforeLen = len(log.snapshot())
			w = sendPolicyRequest(mux, http.MethodPost, "/api/v1/settings/agent-browser/kill-switch", `{}`, tc.headers)
			if w.Code != http.StatusForbidden {
				t.Fatalf("non-owner kill switch status = %d body=%s", w.Code, w.Body.String())
			}
			if !hasAudit(log.snapshot()[beforeLen:], `"policy_settings_mutation"`, `"outcome":"deny"`) {
				t.Fatalf("missing denied kill-switch audit: %v", log.snapshot()[beforeLen:])
			}
		})
	}
	view, err := SharedPolicyStore(dir).view()
	if err != nil || !view.Enabled || !view.Machines["mac"] {
		t.Fatalf("non-owner mutations changed state: %+v err=%v", view, err)
	}

	for _, body := range []string{`{} {}`, `{"enabled":true,"revocation_gen":99}`, `{"allowed_origins":["https://example.com/path"]}`, `{"preset":"chaos"}`} {
		w := sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser", body, owner)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %q status = %d body=%s", body, w.Code, w.Body.String())
		}
	}

	w = sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser", `{"machines":{"mac":false}}`, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("disable machine status = %d body=%s", w.Code, w.Body.String())
	}
	drainMu.Lock()
	gotOff := slices.Clone(machineOff)
	drainMu.Unlock()
	if !slices.Equal(gotOff, []string{"mac"}) {
		t.Fatalf("machine off callbacks = %v", gotOff)
	}
	w = sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser", `{"machines":{"mac":true}}`, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("re-enable machine status = %d body=%s", w.Code, w.Body.String())
	}

	flightCtx, release, ok := SharedPolicyStore(dir).beginFlight(context.Background())
	defer release()
	if !ok || flightCtx.Err() != nil {
		t.Fatal("flight not registered before kill switch")
	}
	beforeLen := len(log.snapshot())
	w = sendPolicyRequest(mux, http.MethodPost, "/api/v1/settings/agent-browser/kill-switch", `{}`, owner)
	if w.Code != http.StatusOK {
		t.Fatalf("kill switch status = %d body=%s", w.Code, w.Body.String())
	}
	var killed map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &killed); err != nil {
		t.Fatal(err)
	}
	if killed["enabled"] != false || killed["revocation_gen"] != float64(1) || killed["closed"] != float64(2) || killed["failed"] != float64(0) {
		t.Fatalf("kill switch response = %v", killed)
	}
	if cancelled, _ := killed["cancelled"].(float64); cancelled < 1 {
		t.Fatalf("kill switch did not report canceled flight: %v", killed)
	}
	if flightCtx.Err() == nil {
		t.Fatal("kill switch did not cancel in-flight call context")
	}
	drainMu.Lock()
	reasons := slices.Clone(drainReasons)
	drainMu.Unlock()
	if !slices.Equal(reasons, []string{RevokeReasonKillSwitch}) {
		t.Fatalf("drain reasons = %v", reasons)
	}
	if !hasAudit(log.snapshot()[beforeLen:], `"action":"agent.browser.kill_switch"`, `"revocation_gen":1`, `"closed":2`) {
		t.Fatalf("missing kill switch audit: %v", log.snapshot()[beforeLen:])
	}
	persisted, err := NewPolicyStore(dir).view()
	if err != nil || persisted.Enabled || persisted.RevocationGen != 1 {
		t.Fatalf("persisted kill switch state = %+v err=%v", persisted, err)
	}
}

type stage5Approval struct {
	allow   bool
	message string
	prompts []ApprovalRequest
}

func newStage5Bridge(backend Backend, logf func(string, ...any), approval *stage5Approval, machineOS map[string]string, lang func() i18n.Lang) Bridge {
	bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, logf).
		WithPolicy(nil, lang, func(id string) (string, string, string) {
			goos := machineOS[id]
			return id, strings.ToUpper(id), goos
		})
	if approval != nil {
		bridge = bridge.WithApproval(func(_ context.Context, req ApprovalRequest) (bool, string) {
			approval.prompts = append(approval.prompts, req)
			return approval.allow, approval.message
		})
	}
	return bridge
}

func TestAgentBrowserOutcomeConfirmApprovalCardNoSecrets(t *testing.T) {
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"value":"ok"}`}}
	log := &stage5Log{}
	approval := &stage5Approval{allow: true}
	bridge := newStage5Bridge(backend, log.logf, approval, map[string]string{"mac": "darwin"}, nil)
	script := `const marker = "SHOULD-NOT-APPEAR"; await page.click("@1"); return "ok";`
	req := runRequest(permissionmodel.AgentBrowserActionRun).WithScript(script).WithAllowedSites([]string{"https://Example.com/"})
	res := Serve(context.Background(), req, bridge)
	if res.IsError {
		t.Fatalf("approved confirm failed: %+v", res)
	}
	if len(approval.prompts) != 1 {
		t.Fatalf("approval prompts = %d", len(approval.prompts))
	}
	prompt := approval.prompts[0]
	if prompt.ToolName() != "agent_browser_run" || prompt.CallerMachine() != "caller-mac" || prompt.SessionID() != "agent-session-1" || prompt.TargetMachine() != "mac" {
		t.Fatalf("prompt metadata = %+v", prompt)
	}
	for _, want := range []string{"MAC", "https://example.com", "agent-session-1", "owner_direct", "agent.browser.run"} {
		if !strings.Contains(prompt.Summary(), want) {
			t.Fatalf("summary %q missing %q", prompt.Summary(), want)
		}
	}
	card := prompt.Summary() + string(prompt.Input())
	if strings.Contains(card, "SHOULD-NOT-APPEAR") || strings.Contains(card, "page.click") || strings.Contains(card, "marker") {
		t.Fatalf("approval card leaked script content: summary=%q input=%s", prompt.Summary(), prompt.Input())
	}
	if runs := backend.runSnapshot(); len(runs) != 1 {
		t.Fatalf("approved run executed %d times", len(runs))
	}
	if !hasAudit(log.snapshot(), `"card_outcome":"approved"`, `"action":"agent.browser.run"`) {
		t.Fatalf("missing approved audit: %v", log.snapshot())
	}

	declinedBackend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"value":"ok"}`}}
	declinedLog := &stage5Log{}
	declined := &stage5Approval{allow: false, message: "The owner declined this agent browser call."}
	declinedBridge := newStage5Bridge(declinedBackend, declinedLog.logf, declined, map[string]string{"mac": "darwin"}, nil)
	res = Serve(context.Background(), req, declinedBridge)
	if !res.IsError || len(declinedBackend.runSnapshot()) != 0 {
		t.Fatalf("declined confirm result=%+v runs=%d", res, len(declinedBackend.runSnapshot()))
	}
	if len(declined.prompts) != 1 || !hasAudit(declinedLog.snapshot(), `"card_outcome":"declined"`) {
		t.Fatalf("decline audit/prompts = %v %v", declinedLog.snapshot(), declined.prompts)
	}

	isolateBackend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}, out: wire.BrowserRunResult{Output: `{"value":"ok"}`}}
	isolateLog := &stage5Log{}
	isolateBridge := newStage5Bridge(isolateBackend, isolateLog.logf, nil, map[string]string{"mac": "darwin"}, nil)
	secretScript := `await page.fill("@1", "hunter2-otp-SECRET-VALUE");`
	isoRes := Serve(context.Background(), runRequest(permissionmodel.AgentBrowserActionRun).WithScript(secretScript), isolateBridge)
	if !isoRes.IsError || len(isolateBackend.runSnapshot()) != 0 {
		t.Fatalf("isolate result=%+v runs=%d", isoRes, len(isolateBackend.runSnapshot()))
	}
	isoText := isoRes.Content[0].Text
	if strings.Contains(isoText, "hunter2") || strings.Contains(isoText, "SECRET-VALUE") || strings.Contains(isoText, "page.fill") {
		t.Fatalf("takeover notice leaked script/secret: %s", isoText)
	}
}

func TestAgentBrowserOutcomeIsolateTakeoverNoticesByOS(t *testing.T) {
	cases := []struct {
		name      string
		machineID string
		goos      string
		kind      string
		link      string
		wantText  string
	}{
		{"linux screen link", "linux-1", "linux", "screen_link", "/screen/linux-1", "/screen/linux-1"},
		{"macos ego lite handoff", "mac-1", "darwin", "ego_lite_handoff", "", "ego lite"},
		{"windows ego lite handoff", "win-1", "windows", "ego_lite_handoff", "", "ego lite"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: tc.machineID, Name: "Box", Backend: "ego"}}}
			log := &stage5Log{}
			bridge := newStage5Bridge(backend, log.logf, nil, map[string]string{tc.machineID: tc.goos}, nil)
			req := runRequest(permissionmodel.AgentBrowserActionRun).
				WithTargetMachine(tc.machineID).
				WithScript(`await page.fill("@1", "password");`)
			res := Serve(context.Background(), req, bridge)
			if !res.IsError || len(backend.runSnapshot()) != 0 {
				t.Fatalf("isolate result=%+v runs=%d", res, len(backend.runSnapshot()))
			}
			var notice takeoverNotice
			if err := json.Unmarshal([]byte(res.Content[0].Text), &notice); err != nil {
				t.Fatalf("takeover notice is not structured JSON: %v %s", err, res.Content[0].Text)
			}
			if notice.Outcome != string(permissionmodel.OutcomeIsolate) || notice.ReasonCode != string(permissionmodel.ReasonIsolateCredentialOwnerIsolated) {
				t.Fatalf("notice = %+v", notice)
			}
			if notice.Takeover.Kind != tc.kind || notice.Takeover.ScreenLink != tc.link {
				t.Fatalf("takeover target = %+v, want kind=%q link=%q", notice.Takeover, tc.kind, tc.link)
			}
			if !strings.Contains(notice.Takeover.Instructions, tc.wantText) || !strings.Contains(notice.Message, tc.wantText) {
				t.Fatalf("takeover instructions = %q, want %q", notice.Takeover.Instructions, tc.wantText)
			}
			if !hasAudit(log.snapshot(), `"takeover_kind":"`+tc.kind+`"`) {
				t.Fatalf("missing takeover audit: %v", log.snapshot())
			}
		})
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{"agent_confirm", "agent_no_origins", "agent_takeover_linux", "agent_takeover_macos", "agent_takeover_windows", "agent_takeover_generic"} {
			if got := i18n.T(lang, "hub-browser."+key, i18n.Args{
				"action": "agent.browser.run", "machine": "Box", "origins": "https://example.com",
				"session": "s1", "source": "owner_direct", "reason": "isolate_credential_owner_isolated", "screen": "/screen/linux-1",
			}); strings.TrimSpace(got) == "" || strings.Contains(got, "hub-browser.") {
				t.Fatalf("locale %s key %s is missing: %q", lang, key, got)
			}
		}
	}
}

func TestAgentBrowserPolicyGatesServe(t *testing.T) {
	dir := t.TempDir()
	store := NewPolicyStore(dir)
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{
		{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true},
		{MachineID: "linux-cdp", Name: "Linux", Backend: "ego", Online: true, Ready: true},
	}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	log := &stage5Log{}
	bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(id string) bool { return id == "mac" || id == "linux-cdp" }, log.logf).
		WithPolicy(store, nil, func(id string) (string, string, string) { return id, id, "darwin" })

	req := runRequest(permissionmodel.AgentBrowserActionLook).WithAllowedSites([]string{"https://docs.example.com/"})
	res := Serve(context.Background(), req, bridge)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "policy is disabled") || len(backend.runSnapshot()) != 0 {
		t.Fatalf("default-off serve = %+v runs=%d", res, len(backend.runSnapshot()))
	}

	enable := true
	preset := string(permissionmodel.PresetDeveloperVelocity)
	origins := []string{"https://*.example.com"}
	if _, _, err := store.update(policyPatch{Enabled: &enable, Preset: &preset, AllowedOrigins: &origins, Machines: map[string]bool{"mac": true}}); err != nil {
		t.Fatal(err)
	}
	res = Serve(context.Background(), req, bridge)
	if res.IsError || len(backend.runSnapshot()) != 1 {
		t.Fatalf("enabled look result=%+v runs=%d", res, len(backend.runSnapshot()))
	}

	disabledMachine := runRequest(permissionmodel.AgentBrowserActionLook).WithTargetMachine("linux-cdp").WithAllowedSites([]string{"https://docs.example.com/"})
	res = Serve(context.Background(), disabledMachine, bridge)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "does not enable this machine") {
		t.Fatalf("machine-disabled look = %+v", res)
	}
	outside := runRequest(permissionmodel.AgentBrowserActionLook).WithAllowedSites([]string{"https://evil.example/"})
	res = Serve(context.Background(), outside, bridge)
	if !res.IsError || !strings.Contains(res.Content[0].Text, "outside the agent browser policy allowed origins") {
		t.Fatalf("origin policy look = %+v", res)
	}

	machinesReq := runRequest(permissionmodel.AgentBrowserActionMachines).WithAllowedSites(nil)
	machinesRes := Serve(context.Background(), machinesReq, bridge)
	if machinesRes.IsError {
		t.Fatalf("machines = %+v", machinesRes)
	}
	var listed struct {
		Machines []struct {
			MachineID string `json:"machine_id"`
		} `json:"machines"`
	}
	if err := json.Unmarshal([]byte(machinesRes.Content[0].Text), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Machines) != 1 || listed.Machines[0].MachineID != "mac" {
		t.Fatalf("policy-filtered machines = %+v", listed.Machines)
	}
}

func TestAgentBrowserRapidPolicyInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"https", "http", "ftp", "", "HTTPS"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"example.com", "*.example.com", "sub.example.com", "127.0.0.1", "*.com", "localhost", "a.b.example.co.uk"}).Draw(rt, "host")
		port := rapid.SampledFrom([]string{"", ":443", ":80", ":8443", ":0", ":99999"}).Draw(rt, "port")
		suffix := rapid.SampledFrom([]string{"", "/", "/path", "?q=1", "#h"}).Draw(rt, "suffix")
		raw := scheme + "://" + host + port + suffix
		canonical, err := permissionmodel.ParseOriginPattern(raw)
		state := policyState{Preset: defaultPolicyPreset, AllowedOrigins: []string{raw}}
		normalized, normErr := normalizePolicyState(state)
		if err != nil {
			if !errors.Is(normErr, ErrInvalidPolicy) {
				rt.Fatalf("invalid pattern %q normalized without ErrInvalidPolicy: %v", raw, normErr)
			}
			return
		}
		if normErr != nil {
			rt.Fatalf("valid pattern %q rejected: %v", raw, normErr)
		}
		if len(normalized.AllowedOrigins) != 1 || normalized.AllowedOrigins[0] != canonical {
			rt.Fatalf("normalized origins %q, want [%q]", normalized.AllowedOrigins, canonical)
		}
		again, err := normalizePolicyState(normalized)
		if err != nil || !slices.Equal(again.AllowedOrigins, normalized.AllowedOrigins) {
			rt.Fatalf("normalization not idempotent: %v %q", err, again.AllowedOrigins)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp("", "ab-policy-")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		store := NewPolicyStore(dir)
		view, err := store.view()
		if err != nil {
			rt.Fatal(err)
		}
		if view.Enabled || view.RevocationGen != 0 || len(view.EffectiveMachines) != 0 {
			rt.Fatalf("default store not off: %+v", view)
		}
		global := rapid.Bool().Draw(rt, "global")
		macOn := rapid.Bool().Draw(rt, "mac")
		view, _, err = store.update(policyPatch{Enabled: &global, Machines: map[string]bool{"mac": macOn}})
		if err != nil {
			rt.Fatal(err)
		}
		if view.Enabled != global || view.EffectiveMachines["mac"] != (global && macOn) {
			rt.Fatalf("effective mismatch: global=%v mac=%v view=%+v", global, macOn, view)
		}
		if st, err := store.snapshot(); err != nil || st.RevocationGen != 0 {
			rt.Fatalf("update changed revocation gen: %+v err=%v", st, err)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp("", "ab-policy-")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		store := NewPolicyStore(dir)
		var gen uint64
		steps := rapid.IntRange(1, 12).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.SampledFrom([]string{"enable", "machine", "origin", "kill"}).Draw(rt, "op") {
			case "enable":
				on := rapid.Bool().Draw(rt, "on")
				view, _, err := store.update(policyPatch{Enabled: &on})
				if err != nil {
					rt.Fatal(err)
				}
				if view.RevocationGen != gen {
					rt.Fatalf("update changed rev gen %d -> %d", gen, view.RevocationGen)
				}
			case "machine":
				on := rapid.Bool().Draw(rt, "machineOn")
				view, _, err := store.update(policyPatch{Machines: map[string]bool{"mac": on}})
				if err != nil {
					rt.Fatal(err)
				}
				if view.RevocationGen != gen {
					rt.Fatalf("machine update changed rev gen %d -> %d", gen, view.RevocationGen)
				}
			case "origin":
				patterns := []string{"https://example.com", "https://*.example.org:8443"}
				if rapid.Bool().Draw(rt, "swap") {
					patterns = patterns[1:]
				}
				view, _, err := store.update(policyPatch{AllowedOrigins: &patterns})
				if err != nil {
					rt.Fatal(err)
				}
				if view.RevocationGen != gen {
					rt.Fatalf("origin update changed rev gen %d -> %d", gen, view.RevocationGen)
				}
			case "kill":
				view, _, err := store.killSwitch()
				if err != nil {
					rt.Fatal(err)
				}
				if view.Enabled || view.RevocationGen <= gen {
					rt.Fatalf("kill switch gen %d -> %d enabled=%v", gen, view.RevocationGen, view.Enabled)
				}
				gen = view.RevocationGen
			}
		}
		persisted, err := NewPolicyStore(dir).view()
		if err != nil {
			rt.Fatal(err)
		}
		if persisted.RevocationGen != gen {
			rt.Fatalf("persisted gen = %d, want %d", persisted.RevocationGen, gen)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp("", "ab-policy-")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		log := &stage5Log{}
		mux := http.NewServeMux()
		RegisterPolicyRoutes(mux, dir, log.logf, nil, nil)
		role := rapid.SampledFrom([]string{"full", "answer", "extension", "guest", ""}).Draw(rt, "role")
		paired := rapid.Bool().Draw(rt, "paired")
		ext := rapid.SampledFrom([]string{"", "ext"}).Draw(rt, "ext")
		h := http.Header{}
		if role != "" {
			h.Set(extwire.HeaderRole, role)
		}
		if paired {
			h.Set(extwire.HeaderPaired, "1")
		}
		if ext != "" {
			h.Set(extwire.HeaderExtension, ext)
		}
		h.Set(extwire.HeaderDevice, "caller")
		isOwner := role == "full" && !paired && ext == ""
		w := sendPolicyRequest(mux, http.MethodPut, "/api/v1/settings/agent-browser", `{"enabled":true}`, h)
		view, err := SharedPolicyStore(dir).view()
		if err != nil {
			rt.Fatal(err)
		}
		if isOwner {
			if w.Code != http.StatusOK || !view.Enabled {
				rt.Fatalf("owner PUT status=%d view=%+v", w.Code, view)
			}
		} else {
			if w.Code != http.StatusForbidden || view.Enabled {
				rt.Fatalf("non-owner PUT status=%d view=%+v", w.Code, view)
			}
			if !hasAudit(log.snapshot(), `"policy_settings_mutation"`, `"outcome":"deny"`) {
				rt.Fatalf("missing non-owner audit: %v", log.snapshot())
			}
		}
	})
}

type blockingBackend struct {
	mu       sync.Mutex
	machines []wire.BrowserMachine
	started  chan struct{}
	runs     int
}

func (b *blockingBackend) Name() string  { return "ego" }
func (b *blockingBackend) Guarded() bool { return true }
func (b *blockingBackend) Machines(context.Context) ([]wire.BrowserMachine, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wire.BrowserMachine(nil), b.machines...), nil
}
func (b *blockingBackend) Run(ctx context.Context, _, _, _, _ string, _ int, _ extwire.BrowserSitePolicy) (wire.BrowserRunResult, error) {
	b.mu.Lock()
	b.runs++
	b.mu.Unlock()
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return wire.BrowserRunResult{}, ctx.Err()
}
func (b *blockingBackend) runCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.runs
}

func TestPolicyKillSwitchRacesInFlightCalls(t *testing.T) {
	dir := t.TempDir()
	store := NewPolicyStore(dir)
	enable := true
	preset := string(permissionmodel.PresetDeveloperVelocity)
	origins := []string{"https://example.com"}
	if _, _, err := store.update(policyPatch{Enabled: &enable, Preset: &preset, AllowedOrigins: &origins, Machines: map[string]bool{"mac": true}}); err != nil {
		t.Fatal(err)
	}
	backend := &blockingBackend{
		machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}},
		started:  make(chan struct{}, 32),
	}
	log := &stage5Log{}
	bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, log.logf).
		WithPolicy(store, nil, func(id string) (string, string, string) { return id, id, "darwin" })

	const callers = 12
	var wg sync.WaitGroup
	results := make(chan bool, callers)
	for i := 0; i < callers; i++ {
		slot := fmt.Sprintf("s%d", i)
		req := runRequest(permissionmodel.AgentBrowserActionLook).WithSlot(slot)
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := Serve(context.Background(), req, bridge)
			results <- res.IsError
		}()
	}
	for i := 0; i < callers; i++ {
		select {
		case <-backend.started:
		case <-time.After(5 * time.Second):
			t.Fatal("in-flight calls did not reach the backend")
		}
	}
	var killWG sync.WaitGroup
	killWG.Add(1)
	var cancelled int
	go func() {
		defer killWG.Done()
		_, n, err := store.killSwitch()
		if err != nil {
			t.Errorf("kill switch: %v", err)
		}
		cancelled = n
	}()
	killWG.Wait()
	if cancelled < callers {
		t.Fatalf("cancelled flights = %d, want at least %d", cancelled, callers)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight calls did not finish after kill switch")
	}
	close(results)
	for isErr := range results {
		if !isErr {
			t.Fatal("in-flight call succeeded after kill switch")
		}
	}
	view, err := store.view()
	if err != nil || view.Enabled || view.RevocationGen != 1 {
		t.Fatalf("kill switch state = %+v err=%v", view, err)
	}
}

func TestGlobalRevocationValidationAndCleanup(t *testing.T) {
	if _, err := NewGlobalRevocation(RevokeReasonKillSwitch); err != nil {
		t.Fatalf("global kill switch revocation rejected: %v", err)
	}
	if _, err := NewGlobalRevocation(RevokeReasonGateOff); err != nil {
		t.Fatalf("global gate-off revocation rejected: %v", err)
	}
	if _, err := NewGlobalRevocation(RevokeReasonMachineDisabled); err == nil {
		t.Fatal("global machine revocation accepted")
	}
	if _, err := NewGlobalRevocation(RevokeReasonPolicyDowngrade); err == nil {
		t.Fatal("global policy downgrade accepted")
	}
	scoped := Revocation{reason: RevokeReasonKillSwitch}
	if err := scoped.Validate(); err == nil {
		t.Fatal("unscoped literal kill switch revocation accepted")
	}
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{
		{MachineID: "mac", Name: "Mac", Backend: "ego"},
		{MachineID: "linux", Name: "Linux", Backend: "ego"},
	}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	bridge, _ := runTestBridge(backend)
	for _, id := range []string{"mac", "linux"} {
		space := trackedSpace{
			MachineID: id, SessionID: "s-" + id, Slot: "main",
			ExtID: AgentRunPrefix + "s-" + id, TaskSpace: AgentSessionName("s-"+id, "main"),
			Backend: "ego", Policy: extwire.BrowserSitePolicy{Sites: []string{"https://example.com"}},
		}
		if !bridge.tracker.track(space, bridge.tracker.Epoch()) {
			t.Fatalf("track %s failed", id)
		}
	}
	global, _ := NewGlobalRevocation(RevokeReasonKillSwitch)
	res := ServeRevocation(context.Background(), global, bridge)
	if res.IsError || bridge.tracker.Len() != 0 || backend.closeCount() != 2 {
		t.Fatalf("global revocation result=%+v tracked=%d closes=%d", res, bridge.tracker.Len(), backend.closeCount())
	}
}

func TestAgentBrowserBlockedPolicyMutationActionAudits(t *testing.T) {
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego"}}}
	log := &stage5Log{}
	bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, log.logf)
	for _, action := range []string{permissionmodel.AgentBrowserActionPolicyChange, permissionmodel.AgentBrowserActionCookieAccess} {
		res := Serve(context.Background(), runRequest(action), bridge)
		if !res.IsError || len(backend.runSnapshot()) != 0 {
			t.Fatalf("%s result=%+v runs=%d", action, res, len(backend.runSnapshot()))
		}
		if !strings.Contains(res.Content[0].Text, string(permissionmodel.ReasonDenyAgentBrowserBlocked)) {
			t.Fatalf("%s message = %q", action, res.Content[0].Text)
		}
	}
	lines := log.snapshot()
	if !hasAudit(lines, `"action":"agent.browser.policy_change"`, `"credential_domain":"policy_settings_mutation"`, `"reason_code":"deny_agent_browser_blocked_action"`, `"requires_audit":true`) {
		t.Fatalf("missing policy mutation audit: %v", lines)
	}
	if !hasAudit(lines, `"action":"agent.browser.cookie_access"`, `"reason_code":"deny_agent_browser_blocked_action"`) {
		t.Fatalf("missing cookie access audit: %v", lines)
	}
}

func TestAgentBrowserPolicySymlinkRejectedFailClosed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "policy-target.json")
	if err := os.WriteFile(target, []byte(`{"enabled":true,"preset":"developer_velocity","machines":{"mac":true},"allowed_origins":["https://example.com"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, policyFileName)); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symbolic links unavailable on windows: %v", err)
		}
		t.Fatal(err)
	}
	store := NewPolicyStore(dir)
	if _, err := store.view(); err == nil {
		t.Fatal("symlink policy file was accepted")
	}
	if _, err := store.snapshot(); err == nil {
		t.Fatal("symlink policy snapshot was accepted")
	}
	log := &stage5Log{}
	mux := http.NewServeMux()
	RegisterPolicyRoutes(mux, dir, log.logf, nil, nil)
	w := sendPolicyRequest(mux, http.MethodGet, "/api/v1/settings/agent-browser", "", ownerHeaders())
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("symlink GET status=%d body=%s", w.Code, w.Body.String())
	}
	backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
	bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, log.logf).WithPolicy(store, nil, nil)
	res := Serve(context.Background(), runRequest(permissionmodel.AgentBrowserActionLook), bridge)
	if !res.IsError || len(backend.runSnapshot()) != 0 {
		t.Fatalf("symlink policy serve result=%+v runs=%d", res, len(backend.runSnapshot()))
	}
	if !hasAudit(log.snapshot(), `"reason_code":"deny_policy_unavailable"`) {
		t.Fatalf("missing symlink fail-closed audit: %v", log.snapshot())
	}
}

type stage5PolicyFixture struct {
	dir      string
	store    *PolicyStore
	mux      *http.ServeMux
	log      *stage5Log
	mu       sync.Mutex
	drains   []string
	machines []string
}

func newStage5PolicyFixture(t *testing.T) *stage5PolicyFixture {
	t.Helper()
	dir := t.TempDir()
	f := &stage5PolicyFixture{dir: dir, store: SharedPolicyStore(dir), log: &stage5Log{}}
	f.mux = http.NewServeMux()
	RegisterPolicyRoutes(f.mux, dir, f.log.logf, func(_ context.Context, reason string) proto.ToolResult {
		f.mu.Lock()
		f.drains = append(f.drains, reason)
		f.mu.Unlock()
		return proto.TextResult(`{"closed":1,"failed":0}`, false)
	}, func(_ context.Context, id string) {
		f.mu.Lock()
		f.machines = append(f.machines, id)
		f.mu.Unlock()
	})
	return f
}

func (f *stage5PolicyFixture) cleanupCalls() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.drains), slices.Clone(f.machines)
}

func enableFixturePolicy(t *testing.T, f *stage5PolicyFixture) {
	t.Helper()
	enable := true
	preset := string(permissionmodel.PresetDeveloperVelocity)
	origins := []string{"https://example.com"}
	if _, _, err := f.store.update(policyPatch{Enabled: &enable, Machines: map[string]bool{"mac": true}, Preset: &preset, AllowedOrigins: &origins}); err != nil {
		t.Fatalf("enable fixture policy: %v", err)
	}
}

func TestAgentBrowserPolicyPersistFailureFailsClosed(t *testing.T) {
	t.Run("kill switch persist failure", func(t *testing.T) {
		f := newStage5PolicyFixture(t)
		enableFixturePolicy(t, f)
		f.store.persist = func(policyState) error { return errors.New("injected persist failure") }
		flightCtx, release, ok := f.store.beginFlight(context.Background())
		defer release()
		if !ok || flightCtx.Err() != nil {
			t.Fatal("flight not registered before failing kill switch")
		}
		beforeLen := len(f.log.snapshot())
		w := sendPolicyRequest(f.mux, http.MethodPost, "/api/v1/settings/agent-browser/kill-switch", `{}`, ownerHeaders())
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "persist") {
			t.Fatalf("kill switch persist failure status=%d body=%s", w.Code, w.Body.String())
		}
		if flightCtx.Err() == nil {
			t.Fatal("kill switch persist failure did not cancel in-flight context")
		}
		if !hasAudit(f.log.snapshot()[beforeLen:], `"action":"agent.browser.kill_switch"`, `"persist_failed":true`, `"revocation_gen":1`, `"cancelled":1`, `"closed":1`, `"outcome":"deny"`, `"reason_code":"policy_persist_failed"`) {
			t.Fatalf("missing kill switch persist failure audit: %v", f.log.snapshot()[beforeLen:])
		}
		drains, machines := f.cleanupCalls()
		if !slices.Equal(drains, []string{RevokeReasonKillSwitch}) || !slices.Equal(machines, []string{"mac"}) {
			t.Fatalf("kill switch persist failure cleanup drains=%v machines=%v", drains, machines)
		}
		view, err := f.store.view()
		if err != nil || view.Enabled || view.RevocationGen != 1 {
			t.Fatalf("kill switch persist failure memory state = %+v err=%v", view, err)
		}
		backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
		bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, f.log.logf).WithPolicy(f.store, nil, nil)
		res := Serve(context.Background(), runRequest(permissionmodel.AgentBrowserActionLook), bridge)
		if !res.IsError || len(backend.runSnapshot()) != 0 {
			t.Fatalf("call after failing kill switch result=%+v runs=%d", res, len(backend.runSnapshot()))
		}
		if !hasAudit(f.log.snapshot(), `"reason_code":"deny_policy_disabled"`) {
			t.Fatalf("missing disabled rejection audit: %v", f.log.snapshot())
		}
		w = sendPolicyRequest(f.mux, http.MethodGet, "/api/v1/settings/agent-browser", "", ownerHeaders())
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) || !strings.Contains(w.Body.String(), `"revocation_gen":1`) {
			t.Fatalf("GET after failing kill switch status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("global disable update persist failure", func(t *testing.T) {
		f := newStage5PolicyFixture(t)
		enableFixturePolicy(t, f)
		f.store.persist = func(policyState) error { return errors.New("injected persist failure") }
		flightCtx, release, ok := f.store.beginFlight(context.Background())
		defer release()
		if !ok || flightCtx.Err() != nil {
			t.Fatal("flight not registered before failing disable update")
		}
		beforeLen := len(f.log.snapshot())
		w := sendPolicyRequest(f.mux, http.MethodPut, "/api/v1/settings/agent-browser", `{"enabled":false}`, ownerHeaders())
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "persist") {
			t.Fatalf("disable persist failure status=%d body=%s", w.Code, w.Body.String())
		}
		if flightCtx.Err() == nil {
			t.Fatal("disable persist failure did not cancel in-flight context")
		}
		if !hasAudit(f.log.snapshot()[beforeLen:], `"operation":"policy_settings_mutation"`, `"persist_failed":true`, `"revocation_gen":1`, `"cancelled":1`, `"closed":1`, `"outcome":"deny"`, `"reason_code":"policy_persist_failed"`) {
			t.Fatalf("missing disable persist failure audit: %v", f.log.snapshot()[beforeLen:])
		}
		drains, machines := f.cleanupCalls()
		if !slices.Equal(drains, []string{RevokeReasonGateOff}) || !slices.Equal(machines, []string{"mac"}) {
			t.Fatalf("disable persist failure cleanup drains=%v machines=%v", drains, machines)
		}
		view, err := f.store.view()
		if err != nil || view.Enabled || view.RevocationGen != 1 {
			t.Fatalf("disable persist failure memory state = %+v err=%v", view, err)
		}
		backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
		bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, f.log.logf).WithPolicy(f.store, nil, nil)
		res := Serve(context.Background(), runRequest(permissionmodel.AgentBrowserActionLook), bridge)
		if !res.IsError || len(backend.runSnapshot()) != 0 {
			t.Fatalf("call after failing disable update result=%+v runs=%d", res, len(backend.runSnapshot()))
		}
		w = sendPolicyRequest(f.mux, http.MethodGet, "/api/v1/settings/agent-browser", "", ownerHeaders())
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) || !strings.Contains(w.Body.String(), `"revocation_gen":1`) {
			t.Fatalf("GET after failing disable update status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("enable update persist failure stays disabled", func(t *testing.T) {
		f := newStage5PolicyFixture(t)
		f.store.persist = func(policyState) error { return errors.New("injected persist failure") }
		beforeLen := len(f.log.snapshot())
		w := sendPolicyRequest(f.mux, http.MethodPut, "/api/v1/settings/agent-browser",
			`{"enabled":true,"machines":{"mac":true},"preset":"developer_velocity","allowed_origins":["https://example.com"]}`, ownerHeaders())
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "persist") {
			t.Fatalf("enable persist failure status=%d body=%s", w.Code, w.Body.String())
		}
		if !hasAudit(f.log.snapshot()[beforeLen:], `"operation":"policy_settings_mutation"`, `"persist_failed":true`, `"outcome":"deny"`, `"reason_code":"policy_persist_failed"`) {
			t.Fatalf("missing enable persist failure audit: %v", f.log.snapshot()[beforeLen:])
		}
		view, err := f.store.view()
		if err != nil || view.Enabled || view.RevocationGen != 0 || len(view.EffectiveMachines) != 0 {
			t.Fatalf("enable persist failure memory state = %+v err=%v", view, err)
		}
		drains, machines := f.cleanupCalls()
		if len(drains) != 0 || len(machines) != 0 {
			t.Fatalf("enable persist failure cleanup drains=%v machines=%v", drains, machines)
		}
		backend := &syncBackend{name: "ego", guarded: true, machines: []wire.BrowserMachine{{MachineID: "mac", Name: "Mac", Backend: "ego", Online: true, Ready: true}}, out: wire.BrowserRunResult{Output: `{"snapshot":"ok"}`}}
		bridge := NewBridge(func() []Backend { return []Backend{backend} }, func(string) bool { return true }, f.log.logf).WithPolicy(f.store, nil, nil)
		res := Serve(context.Background(), runRequest(permissionmodel.AgentBrowserActionLook), bridge)
		if !res.IsError || len(backend.runSnapshot()) != 0 {
			t.Fatalf("call after failing enable update result=%+v runs=%d", res, len(backend.runSnapshot()))
		}
	})
}
