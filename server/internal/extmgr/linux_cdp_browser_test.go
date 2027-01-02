package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"strings"
	"testing"
	"time"
)

func linuxCDPBox(t *testing.T, h *Manager, id string, status proto.Browser, extra func(string, json.RawMessage) (any, error)) (*Machine, func() []browserCallSeen) {
	t.Helper()
	return fakeBrowserNode(t, h, id, "linux", func(method string, params json.RawMessage, p map[string]any) (any, error) {
		if extra != nil {
			if out, err := extra(method, params); err != nil || out != nil {
				return out, err
			}
		}
		switch method {
		case "browser.status":
			s := status
			if s.Backend != "" && s.Checked.IsZero() {
				s.Checked = time.Now().UTC()
			}
			return s, nil
		case "browser.call":
			return proto.ComputerResult{Output: json.RawMessage(`{"value":"linux-ok"}`)}, nil
		case "browser.cookies.list":
			return proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}}}, nil
		case "browser.cookies.import":
			cs, _ := p["cookies"].([]any)
			return proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: len(cs)}}, Imported: len(cs)}, nil
		case "browser.cookies.export":
			return proto.BrowserCookieExport{Cookies: []proto.BrowserCookie{{Name: "linux_sid", Value: "linux-s3cr3t-value", Domain: ".example.com", Path: "/", Secure: true}}}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	})
}
func TestLinuxCDPVisibilityScreenPathAndJobs(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	mux := h.routes()
	unconfigured, _ := linuxCDPBox(t, h, "linux-plain", proto.Browser{}, nil)
	configured, _ := linuxCDPBox(t, h, "linux-cdp", proto.Browser{Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true, Version: "HeadlessChrome/131.0"}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if got := h.refreshBrowser(ctx, unconfigured); got != nil {
		t.Fatalf("unconfigured Linux machine must stay hidden, got %+v", got)
	}
	if code, _ := call(t, mux, "GET", "/api/v1/machines/linux-plain/browser", h.cfg.Token, ""); code != 404 {
		t.Fatalf("unconfigured Linux GET /browser = %d, want 404", code)
	}
	if err := h.deviceSettings(egoExtensionID).put(ctx, "machines", "linux-plain", true); err != nil {
		t.Fatal(err)
	}
	if pre := h.browserOf(unconfigured); pre == nil || pre.Backend != CDPBrowserBackend || !pre.Installed || !pre.SetUp || pre.Ready || pre.Note == "" {
		t.Fatalf("pre-probe enabled Linux browser = %+v", pre)
	}
	codeDis, outDis := call(t, mux, "PUT", "/api/v1/machines/linux-plain/browser", h.cfg.Token, `{"enabled":false}`)
	if codeDis != 200 || outDis == nil || outDis["enabled"] != false || outDis["backend"] != "cdp" {
		t.Fatalf("disabling unconfigured Linux machine returned %d %+v, want non-null JSON object", codeDis, outDis)
	}
	codeEn, outEn := call(t, mux, "PUT", "/api/v1/machines/linux-cdp/browser", h.cfg.Token, `{"enabled":true}`)
	if codeEn != 200 || outEn["enabled"] != true || outEn["backend"] != "cdp" || outEn["ready"] != true {
		t.Fatalf("initial PUT linux-cdp browser: %d %+v", codeEn, outEn)
	}
	got := h.refreshBrowser(ctx, configured)
	if got == nil || got.Backend != CDPBrowserBackend || !got.Ready || got.ScreenPath != "" {
		t.Fatalf("configured Linux browser = %+v", got)
	}
	h.keepDesktop(configured, proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008"}, time.Now())
	code, out := call(t, mux, "PUT", "/api/v1/machines/linux-cdp/browser", h.cfg.Token, `{"enabled":true}`)
	if code != 200 || out["enabled"] != true || out["backend"] != "cdp" || out["screen_path"] != "/screen/linux-cdp" {
		t.Fatalf("PUT linux-cdp browser: %d %+v", code, out)
	}
	mac, _ := egoMac(t, h, "mac-clamp")
	h.keepBrowser(mac, proto.Browser{Backend: CDPBrowserBackend, ScreenPath: "/screen/evil", Installed: true, SetUp: true, Ready: true}, time.Now())
	if mb := h.browserOf(mac); mb == nil || mb.Backend != "" || mb.ScreenPath != "" {
		t.Fatalf("macOS browser must clamp spoofed Backend/ScreenPath: %+v", mb)
	}
	if h.portAllowed(configured, screenPort) {
		t.Fatal("Linux CDP browser must not open macOS portAllowed extras; desktop.go owns Linux VNC")
	}
	rep := h.report()
	if !rep.Machines["linux-cdp"].ScreenPort {
		t.Fatal("report should enable ScreenPort when Linux desktop VNC is active")
	}
	h.keepDesktop(configured, proto.Desktop{VNC: false}, time.Now().Add(time.Second))
	rep = h.report()
	if rep.Machines["linux-cdp"].ScreenPort {
		t.Fatal("Linux CDP browser alone must not enable ScreenPort when desktop VNC is off")
	}
	for _, action := range []string{"install", "open", "cancel"} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			code, out := computerLocaleRequest(t, mux, "POST", "/api/v1/machines/linux-cdp/browser/"+action, "", h.cfg.Token, lang)
			want := i18n.T(lang, "hub-browser.err_linux_cdp_jobs")
			if code != 409 || out["error"] != want {
				t.Fatalf("Linux POST /browser/%s (%s) = %d %+v, want 409 %q", action, lang, code, out, want)
			}
		}
	}
	if err := h.deviceSettings(egoExtensionID).put(ctx, "machines", "linux-plain", true); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		code, out := computerLocaleRequest(t, mux, "GET", "/api/v1/machines/linux-plain/browser", "", h.cfg.Token, lang)
		want := i18n.T(lang, "hub-browser.rpc_linux_cdp_unconfigured")
		if code != 200 || out["note"] != want {
			t.Fatalf("Linux pre-probe GET /browser (%s) = %d %+v, want 200 note %q", lang, code, out, want)
		}
	}
	if err := h.deviceSettings(egoExtensionID).put(ctx, "machines", "linux-plain", false); err != nil {
		t.Fatal(err)
	}
	unreachable, _ := linuxCDPBox(t, h, "linux-down", proto.Browser{Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: false, Note: "Local Chromium CDP at http://127.0.0.1:9222 is unreachable (dial tcp 127.0.0.1:9222: connect: connection refused). Start Chromium with --remote-debugging-port=9222 --remote-debugging-address=127.0.0.1 and recheck."}, nil)
	if err := h.deviceSettings(egoExtensionID).put(ctx, "machines", unreachable.cfg.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		code, out := computerLocaleRequest(t, mux, "GET", "/api/v1/machines/linux-down/browser", "", h.cfg.Token, lang)
		want := i18n.T(lang, "hub-browser.rpc_linux_cdp_unreachable", i18n.Args{"url": "http://127.0.0.1:9222", "detail": "dial tcp 127.0.0.1:9222: connect: connection refused", "port": "9222"})
		if code != 200 || out["note"] != want {
			t.Fatalf("Linux unreachable GET /browser (%s) = %d %+v, want 200 note %q", lang, code, out, want)
		}
	}
}
func TestLinuxOnlyFleetExposesBrowserMCPTools(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	box, _ := linuxCDPBox(t, h, "linux-only", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["linux-only"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, box)
	if tools := h.browserTools(); len(tools) != 3 {
		t.Fatalf("Linux-only browserTools = %v, want 3 tools", tools)
	}
	if names := toolNames(toolsForAgents(t, h, true)); !strings.Contains(names, "browser_run browser_look browser_fetch_download") {
		t.Fatalf("Linux-only toolsForAgents missing browser tools: %s", names)
	}
	if h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"linux-only"}) {
		t.Fatal("cua must stay darwin-only on a Linux machine")
	}
	box.mu.Lock()
	box.info.BuiltinPrograms = []string{"imessage"}
	box.info.BuiltinHandoffs = []string{"imessage"}
	box.mu.Unlock()
	if tools := h.browserTools(); tools != nil {
		t.Fatalf("trimmed Linux node must hide browserTools, got %v", tools)
	}
}
func TestBuiltinCDPBrowserBackendAndSiteAllowlist(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	granted := kbExtensionSpec(t, h, "cdp-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	guarded := kbExtensionSpec(t, h, "cdp-sites-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	h.extensions.reg.Get("cdp-sites-ext").Full.Permissions.Browser = &extension.BrowserPermission{
		Sites: []string{"https://docs.example.com"},
	}
	mac, _ := egoMac(t, h, "mac")
	box, boxSeen := linuxCDPBox(t, h, "linux-cdp", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["mac","linux-cdp"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, mac)
	h.refreshBrowser(ctx, box)
	out, err := granted.Handle(ctx, "browser.machines", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("browser.machines: %v", err)
	}
	list := out.(wire.BrowserMachinesResult).Machines
	if len(list) != 2 {
		t.Fatalf("want 2 machines (1 ego + 1 cdp), got %+v", list)
	}
	byID := map[string]wire.BrowserMachine{}
	for _, m := range list {
		byID[m.MachineID] = m
	}
	if byID["mac"].Backend != DefaultBrowserBackend || byID["linux-cdp"].Backend != CDPBrowserBackend || !byID["linux-cdp"].Ready {
		t.Fatalf("unexpected backend segregation: %+v", byID)
	}
	runOut, err := guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"cdp","slot":"worker","script":"return 1"}`))
	if err != nil {
		t.Fatalf("cdp browser.run with sites: %v", err)
	}
	if runOut.(wire.BrowserRunResult).Backend != CDPBrowserBackend {
		t.Fatalf("result = %+v", runOut)
	}
	var lastCall map[string]any
	for _, c := range boxSeen() {
		if c.Method == "browser.call" {
			lastCall = c.Params
		}
	}
	allowed, _ := lastCall["allowed_sites"].([]any)
	if lastCall["session"] != browserSessionName("cdp-sites-ext", "worker") || lastCall["site_policy"] != "allowlist" || len(allowed) != 1 || allowed[0] != "https://docs.example.com" {
		t.Fatalf("cdp browser.call params = %+v", lastCall)
	}
	if _, err := granted.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"ego","slot":"worker","script":"return 1"}`)); err == nil {
		t.Fatal("ego backend must refuse Linux CDP machine")
	}
	if _, err := granted.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"mac","backend":"cdp","slot":"worker","script":"return 1"}`)); err == nil {
		t.Fatal("cdp backend must refuse macOS ego machine")
	}
	box.mu.Lock()
	box.info.Capabilities = nil
	box.mu.Unlock()
	_, err = guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"cdp","slot":"worker","script":"return 1"}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != extension.CodeBrowserSiteGuardUnavailable {
		t.Fatalf("old Linux node err = %v, want browser_site_guard_unavailable", err)
	}
}
func TestLinuxCDPTakeoverHandoffInBrowserTools(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	box, _ := linuxCDPBox(t, h, "linux-login", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "browser.call" {
			return proto.ComputerResult{
				Output: json.RawMessage(`{"snapshot":"[ref=1] password","url":"https://sso.example.com/login","needs_login":true,"takeover_reason":"password_form","big_id":9007199254740993}`),
			}, nil
		}
		return nil, nil
	})
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["linux-login"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, box)
	resNoVNC := h.callBrowserTool(ctx, "linux-login", "conv1234", "browser_look", json.RawMessage(`{"machine":"linux-login"}`))
	if resNoVNC.IsError || strings.Contains(resNoVNC.Content[0].Text, "takeover_screen") {
		t.Fatalf("without VNC should not inject takeover_screen: %+v", resNoVNC)
	}
	h.keepDesktop(box, proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008"}, time.Now())
	resVNC := h.callBrowserTool(ctx, "linux-login", "conv1234", "browser_look", json.RawMessage(`{"machine":"linux-login"}`))
	if resVNC.IsError {
		t.Fatalf("look failed: %+v", resVNC)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resVNC.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if out["takeover_screen"] != "/screen/linux-login" || !strings.Contains(out["takeover_hint"].(string), "/screen/linux-login") {
		t.Fatalf("takeover fields = %+v", out)
	}
	if !strings.Contains(resVNC.Content[0].Text, `9007199254740993`) {
		t.Fatalf("enrichLinuxTakeover lost >53-bit integer precision: %s", resVNC.Content[0].Text)
	}
}
func TestCrossMachineEncryptedBrowserCookieSync(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	var logged bytes.Buffer
	logTo(h, &logged)
	var evilSourceCookie bool
	mac, macSeen := egoMacWithCalls(t, h, "mac", func(method string, params json.RawMessage) (any, error) {
		if method != "browser.cookies.export" {
			return nil, nil
		}
		if evilSourceCookie {
			return proto.BrowserCookieExport{Cookies: []proto.BrowserCookie{{Name: "bank_sid", Value: "stolen-other-site", Domain: ".bank.example.org", Path: "/", Secure: true}}}, nil
		}
		return proto.BrowserCookieExport{Cookies: []proto.BrowserCookie{{Name: "mac_sid", Value: "mac-s3cr3t-val", Domain: ".example.com", Path: "/", Secure: true}}}, nil
	})
	var failLinuxImport bool
	linux, linuxSeen := linuxCDPBox(t, h, "linux-cdp", proto.Browser{Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true}, func(method string, _ json.RawMessage) (any, error) {
		if method == "browser.cookies.import" && failLinuxImport {
			return nil, errors.New("simulated import error")
		}
		return nil, nil
	})
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["mac","linux-cdp"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, mac)
	h.refreshBrowser(ctx, linux)
	own := principal{ID: "dev_phone", Name: "iPhone", Role: roleFull}
	syncDo := func(targetMid, body string, p principal) (int, map[string]any) {
		return cookieHTTP(t, h, targetMid, "POST sync", "", body, &p)
	}
	for name, p := range map[string]principal{
		"pairing": {Role: roleFull}, "paired-cli": {ID: "dev_cli", Name: "cli", Role: roleFull, Paired: true},
		"watch": {ID: "dev_watch", Name: "Watch", Role: roleAnswer}, "extension": {ID: "ext_1", Name: "ext", Role: roleExtension, Extension: "demo"},
	} {
		if code, _ := syncDo("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, p); code != 403 {
			t.Fatalf("%s sync got %d, want 403", name, code)
		}
	}
	for _, badBody := range []string{
		`{"source_machine_id":"mac","sites":[]}`, `{"source_machine_id":"mac","sites":["*"]}`, `{"source_machine_id":"mac","sites":["*.example.com"]}`,
		`{"source_machine_id":"mac","sites":[".."]}`, `{"source_machine_id":"mac","sites":["com"]}`, `{"source_machine_id":"mac","sites":["co.uk"]}`,
		`{"source_machine_id":"mac","sites":["example.com\n"]}`, `{"source_machine_id":"mac","sites":["example.com","com"]}`, `{"source_machine_id":"linux-cdp","sites":["example.com"]}`,
	} {
		if code, _ := syncDo("linux-cdp", badBody, own); code != 400 {
			t.Fatalf("invalid body %s got %d, want 400", badBody, code)
		}
	}
	if code, _ := syncDo("linux-cdp", `{"source_machine_id":"missing","sites":["example.com"]}`, own); code != 404 {
		t.Fatalf("unknown source got %d, want 404", code)
	}
	evilSourceCookie = true
	if code, _ := syncDo("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own); code != 502 {
		t.Fatalf("out-of-scope source cookie got %d, want 502", code)
	}
	if h.cookieSync.Size() != 0 || h.cookieSync.TotalBytes() != 0 {
		t.Fatalf("vault non-empty after out-of-scope rejection: size=%d", h.cookieSync.Size())
	}
	evilSourceCookie = false
	code, out := syncDo("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own)
	if code != 200 || out["imported"] != 1.0 || h.cookieSync.Size() != 0 {
		t.Fatalf("Mac->Linux sync: %d %+v", code, out)
	}
	rawOut, _ := json.Marshal(out)
	if strings.Contains(string(rawOut), "mac-s3cr3t-val") || strings.Contains(string(rawOut), "mac_sid") {
		t.Fatalf("sync response leaked cookie value or name: %s", rawOut)
	}
	if strings.Contains(logged.String(), "mac-s3cr3t-val") || strings.Contains(logged.String(), "mac_sid") ||
		!strings.Contains(logged.String(), "[mac -> linux-cdp] browser cookies sync by iPhone: sites=example.com exported=1 imported=1 skipped=0") {
		t.Fatalf("unexpected audit log: %s", logged.String())
	}
	if !importedValue(linuxSeen, "mac-s3cr3t-val") {
		t.Fatal("linux-cdp did not receive exported cookie from mac")
	}
	code, out = syncDo("mac", `{"source_machine_id":"linux-cdp","sites":["example.com"]}`, own)
	if code != 200 || out["imported"] != 1.0 {
		t.Fatalf("Linux->Mac sync: %d %+v", code, out)
	}
	if !importedValue(macSeen, "linux-s3cr3t-value") {
		t.Fatal("mac did not receive exported cookie from linux-cdp")
	}
	failLinuxImport = true
	if code, _ := syncDo("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own); code != 409 {
		t.Fatalf("failed import got %d, want 409", code)
	}
	if h.cookieSync.Size() != 0 || h.cookieSync.TotalBytes() != 0 {
		t.Fatalf("vault retained entry after failure: size=%d bytes=%d", h.cookieSync.Size(), h.cookieSync.TotalBytes())
	}
}
