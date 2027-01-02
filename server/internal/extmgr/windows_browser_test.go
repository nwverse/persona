package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func withoutNodeCapability(m *Machine, caps ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.info.Capabilities = slices.DeleteFunc(slices.Clone(m.info.Capabilities), func(c string) bool {
		return slices.Contains(caps, c)
	})
}

func windowsBrowserNode(t *testing.T, h *Manager, id string, status func() proto.Browser) (*Machine, func() []browserCallSeen) {
	t.Helper()
	return fakeBrowserNode(t, h, id, "windows", func(method string, _ json.RawMessage, _ map[string]any) (any, error) {
		switch method {
		case "browser.status":
			return status(), nil
		case "browser.install", "browser.open":
			st := status()
			st.Job = &proto.ComputerJob{Kind: strings.TrimPrefix(method, "browser."), State: "running", Started: time.Now().UTC()}
			return st, nil
		case "browser.cancel":
			st := status()
			st.Job = &proto.ComputerJob{Kind: "install", State: "cancelled", Started: time.Now().UTC()}
			return st, nil
		case "browser.call":
			return proto.ComputerResult{Output: json.RawMessage(`{"value":"windows-ok","url":"https://example.com/"}`)}, nil
		case "browser.cookies.list":
			return proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}}}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	})
}

func TestWindowsBrowserCapabilityGatingAndNoProbeOnLegacyNode(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	mux := h.routes()
	var status atomic.Value
	status.Store(proto.Browser{Installed: true, SetUp: true, Analytics: "off", Ready: true, Desktop: "active", Version: "1.2.3"})
	statusFn := func() proto.Browser {
		st := status.Load().(proto.Browser)
		st.Checked = time.Now().UTC()
		return st
	}
	win, seen := windowsBrowserNode(t, h, "win", statusFn)
	legacy, legacySeen := windowsBrowserNode(t, h, "legacy-win", statusFn)
	withoutNodeCapability(legacy, nodeproto.BrowserWindowsEgoV1)

	if b := h.browserOf(win); b != nil {
		t.Fatalf("plugin off: Windows browser must stay hidden, got %+v", b)
	}
	h.refreshBrowser(ctx, win)
	if calls := browserMethodCalls(seen()); len(calls) != 0 {
		t.Fatalf("plugin off: node must not be probed, saw %v", calls)
	}
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}

	if b := h.browserOf(legacy); b != nil {
		t.Fatalf("legacy Windows node without capability must stay hidden, got %+v", b)
	}
	if got := h.refreshBrowser(ctx, legacy); got != nil {
		t.Fatalf("legacy Windows node refresh = %+v, want nil", got)
	}
	if calls := browserMethodCalls(legacySeen()); len(calls) != 0 {
		t.Fatalf("legacy Windows node must never be probed, saw %v", calls)
	}
	if code, _ := call(t, mux, "GET", "/api/v1/machines/legacy-win/browser", h.cfg.Token, ""); code != 404 {
		t.Fatalf("legacy Windows GET /browser = %d, want 404", code)
	}

	if b := h.browserOf(win); b == nil || b.Backend != "" || b.ScreenPath != "" || strings.Contains(b.Note, "Mac") {
		t.Fatalf("upgraded Windows browser = %+v", b)
	}
	b := h.refreshBrowser(ctx, win)
	if b == nil || !b.Installed || !b.SetUp || !b.Ready || b.Desktop != "active" {
		t.Fatalf("Windows browser status = %+v", b)
	}
	if calls := browserMethodCalls(seen()); !slices.Contains(calls, "browser.status") {
		t.Fatalf("upgraded Windows node was not probed: %v", calls)
	}
	raw, _ := json.Marshal(b)
	for _, forbidden := range []string{"Mac", "Touch ID", "/Applications/ego lite.app"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("Windows browser JSON carries macOS copy %q: %s", forbidden, raw)
		}
	}

	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["win"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	if tools := h.browserTools(); len(tools) != 3 {
		t.Fatalf("Windows-only browserTools = %v, want 3", tools)
	}
	code, out := call(t, mux, "PUT", "/api/v1/machines/win/browser", h.cfg.Token, `{"enabled":true}`)
	if code != 200 || out["enabled"] != true || out["installed"] != true || out["set_up"] != true || out["ready"] != true || out["desktop"] != "active" {
		t.Fatalf("PUT Windows browser: %d %+v", code, out)
	}
	for _, action := range []string{"install", "open", "cancel"} {
		code, out := call(t, mux, "POST", "/api/v1/machines/win/browser/"+action, h.cfg.Token, "")
		if code != 200 {
			t.Fatalf("POST Windows browser/%s = %d %+v", action, code, out)
		}
		if action != "cancel" {
			if job, _ := out["job"].(map[string]any); job["kind"] != action {
				t.Fatalf("POST Windows browser/%s job = %+v", action, out["job"])
			}
		}
	}
	if calls := browserMethodCalls(seen()); !slices.Contains(calls, "browser.install") || !slices.Contains(calls, "browser.open") || !slices.Contains(calls, "browser.cancel") {
		t.Fatalf("Windows browser jobs not sent: %v", calls)
	}

	h.keepBrowser(win, proto.Browser{Backend: CDPBrowserBackend, ScreenPath: "/screen/evil", Installed: true, SetUp: true, Ready: true, Desktop: "active"}, time.Now().Add(time.Hour))
	b = h.browserOf(win)
	if b == nil || b.Backend != "" || b.ScreenPath != "" || b.Desktop != "active" {
		t.Fatalf("Windows status must clamp spoofed fields: %+v", b)
	}
	h.keepBrowser(win, proto.Browser{Installed: false, Note: "ego lite is not installed on this Mac; Touch ID and /Applications/ego lite.app"}, time.Now().Add(2*time.Hour))
	b = h.browserOf(win)
	if b == nil || b.Note != i18n.T(i18n.En, "hub-browser.rpc_windows_missing") || strings.Contains(b.Note, "Mac") {
		t.Fatalf("macOS note leaked to Windows browserOf: %+v", b)
	}

	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, false, "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, win)
	if h.browserOf(win) != nil {
		t.Fatal("disabling the plugin must hide Windows browsers")
	}
}

func TestWindowsBrowserDesktopAndSecretFillRefusal(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	mux := h.routes()
	master := h.cfg.Token
	const ref = "exv://Example/item/ok"
	_, pv := call(t, mux, "POST", "/api/v1/plugins/-/preview", master,
		`{"source": "dir:`+secretProviderPackage(t, "example-vault", "exv", filepath.Join(t.TempDir(), "calls.jsonl"))+`"}`)
	if c, body := call(t, mux, "POST", "/api/v1/plugins/-/install", master, `{"preview_id": "`+pv["preview_id"].(string)+`", "permissions_digest": "`+pv["permissions_digest"].(string)+`"}`); c != 200 {
		t.Fatalf("install secret provider: %d %v", c, body)
	}
	waitLong(t, "the provider found", func() bool { _, ok := h.SecretProviderOf(ref); return ok })

	var status atomic.Value
	status.Store(proto.Browser{Installed: true, SetUp: true, Analytics: "off", Ready: true, Desktop: "active"})
	statusFn := func() proto.Browser {
		st := status.Load().(proto.Browser)
		st.Checked = time.Now().UTC()
		return st
	}
	win, seen := windowsBrowserNode(t, h, "win", statusFn)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["win"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, win)

	setDesktop := func(desktop string) {
		st := status.Load().(proto.Browser)
		st.Desktop = desktop
		st.Ready = desktop == "active"
		status.Store(st)
		h.refreshBrowser(ctx, win)
	}
	callCount := func() int {
		n := 0
		for _, c := range seen() {
			if c.Method == "browser.call" {
				n++
			}
		}
		return n
	}

	setDesktop("locked")
	before := callCount()
	res := h.callBrowserTool(ctx, "win", "conv-locked", "browser_look", json.RawMessage(`{"machine":"win"}`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "Windows desktop is locked") || strings.Contains(res.Content[0].Text, "Mac") ||
		strings.Contains(res.Content[0].Text, "Screen Sharing") || strings.Contains(res.Content[0].Text, "VNC") {
		t.Fatalf("locked Windows call = %+v", res)
	}
	if callCount() != before {
		t.Fatal("browser.call reached a locked Windows node")
	}
	setDesktop("away")
	res = h.callBrowserTool(ctx, "win", "conv-away", "browser_run", json.RawMessage(`{"machine":"win","script":"return 1"}`))
	if !res.IsError || !strings.Contains(res.Content[0].Text, "no one is logged in to this Windows desktop") ||
		strings.Contains(res.Content[0].Text, "Mac") || strings.Contains(res.Content[0].Text, "VNC") {
		t.Fatalf("away Windows call = %+v", res)
	}
	if callCount() != before {
		t.Fatal("browser.call reached an away Windows node")
	}

	setDesktop("active")
	res = h.callBrowserTool(ctx, "win", "conv-ok", "browser_run", json.RawMessage(`{"machine":"win","script":"return 1"}`))
	if res.IsError || !strings.Contains(res.Content[0].Text, "windows-ok") {
		t.Fatalf("active Windows call = %+v", res)
	}

	const fillScript = `await page.fill(target, {secret: "exv://Example/item/ok"}); return 1;`
	before = callCount()
	res = h.callBrowserTool(ctx, "win", "conv-secret", "browser_run", json.RawMessage(`{"machine":"win","script":`+string(windowsJSONString(fillScript))+`}`))
	if !res.IsError || res.Content[0].Text != browserWindowsSecretFillRefusal {
		t.Fatalf("Windows secret fill = %+v", res)
	}
	if strings.Contains(res.Content[0].Text, "Mac") || strings.Contains(res.Content[0].Text, "VNC") {
		t.Fatalf("Windows secret refusal carries other-platform guidance: %q", res.Content[0].Text)
	}
	if callCount() != before {
		t.Fatal("browser.call with secrets reached Windows node")
	}

}

func windowsJSONString(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func TestWindowsBrowserExtensionSiteAllowlistParity(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	granted := kbExtensionSpec(t, h, "win-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	guarded := kbExtensionSpec(t, h, "win-sites-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	h.extensions.reg.Get("win-sites-ext").Full.Permissions.Browser = &extension.BrowserPermission{Sites: []string{"https://docs.example.com"}}
	var status atomic.Value
	status.Store(proto.Browser{Installed: true, SetUp: true, Analytics: "off", Ready: true, Desktop: "active"})
	win, seen := windowsBrowserNode(t, h, "win", func() proto.Browser {
		st := status.Load().(proto.Browser)
		st.Checked = time.Now().UTC()
		return st
	})
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["win"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, win)
	out, err := granted.Handle(ctx, "browser.machines", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("browser.machines: %v", err)
	}
	list := out.(wire.BrowserMachinesResult).Machines
	if len(list) != 1 || list[0].MachineID != "win" || list[0].Backend != DefaultBrowserBackend || !list[0].Ready {
		t.Fatalf("Windows browser.machines = %+v", list)
	}
	if _, err := guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"win","backend":"ego","slot":"worker","script":"return 1"}`)); err != nil {
		t.Fatalf("Windows browser.run with sites: %v", err)
	}
	var lastCall map[string]any
	for _, c := range seen() {
		if c.Method == "browser.call" {
			lastCall = c.Params
		}
	}
	allowed, _ := lastCall["allowed_sites"].([]any)
	if lastCall["site_policy"] != "allowlist" || len(allowed) != 1 || allowed[0] != "https://docs.example.com" || lastCall["session"] != browserSessionName("win-sites-ext", "worker") {
		t.Fatalf("Windows browser.call params = %+v", lastCall)
	}
	withoutNodeCapability(win, nodeproto.BrowserSiteAllowlist)
	_, err = guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"win","backend":"ego","slot":"worker","script":"return 1"}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != extension.CodeBrowserSiteGuardUnavailable {
		t.Fatalf("old Windows node browser.run err = %v, want browser_site_guard_unavailable", err)
	}
}
