package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRemoteCookiesRejectsUnknownAndAssistantProfiles(t *testing.T) {
	var h Hosts
	for _, profile := range []proto.BrowserCookieProfile{"", "bogus", "strict", "remote_strict ", "REMOTE_STRICT"} {
		params, _ := json.Marshal(proto.BrowserCookiesParams{Profile: profile})
		if _, err := h.RemoteCookies(context.Background(), "browser.cookies.list", params, nil); err == nil {
			t.Fatalf("profile %q was accepted", profile)
		}
	}
	args := strings.Join(browserArgs("/tmp/profile"), " ")
	if !strings.Contains(args, "--remote-debugging-pipe") || strings.Contains(args, "--remote-debugging-port") {
		t.Fatalf("browser args must use the pipe and no TCP debug port: %s", args)
	}
}

func TestRemoteCookiesNullProfileFailsClosed(t *testing.T) {
	var h Hosts
	nullProfile := json.RawMessage(`{"profile":null}`)
	if _, err := h.RemoteCookies(context.Background(), "browser.cookies.list", nullProfile, nil); err == nil {
		t.Fatal("RemoteCookies accepted explicit null profile")
	}
	for _, method := range []string{"cookies.list", "cookies.import", "cookies.clear", "cookies.export"} {
		out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", method, nullProfile, nil)
		if !handled || err == nil || out != nil {
			t.Fatalf("%s null profile: handled=%v out=%v err=%v, want fail-closed handled error", method, handled, out, err)
		}
	}
	if out, handled, err := h.RemoteCookiesJSONForCall(context.Background(), "ego", "cookies.list", nullProfile); !handled || err == nil || out != nil {
		t.Fatalf("JSON null profile: handled=%v out=%s err=%v, want fail-closed handled error", handled, out, err)
	}
	for _, raw := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"profile":""}`)} {
		if out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.list", raw, nil); handled || err != nil || out != nil {
			t.Fatalf("assistant profile %s: handled=%v out=%v err=%v, want fallback to assistant path", raw, handled, out, err)
		}
	}
}

func liveRemoteCookies(t *testing.T, h *Hosts, method string, p proto.BrowserCookiesParams) (any, error) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return h.RemoteCookies(ctx, method, raw, t.Logf)
}

func TestRemoteCookiesLiveIdlePipeAndIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a browser")
	}
	bin, err := findBrowser()
	if err != nil {
		t.Skipf("no browser here: %v", err)
	}
	t.Setenv(previewBrowserEnv, bin.path)
	remoteStateEnv(t)
	var h Hosts
	t.Cleanup(h.Close)

	cookie := proto.BrowserCookie{Name: "sid", Value: "strict-s3cr3t", Domain: ".example.com", Path: "/", Expires: float64(time.Now().Add(time.Hour).Unix()), Secure: true, HostOnly: false}
	out, err := liveRemoteCookies(t, &h, "browser.cookies.import", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Cookies: []proto.BrowserCookie{cookie}})
	if err != nil {
		t.Fatalf("idle import: %v", err)
	}
	if got := out.(*proto.BrowserCookies); got.Imported != 1 || got.Profile != proto.BrowserCookieProfileRemoteStrict {
		t.Fatalf("import response = %+v", got)
	}
	if h.remote.b != nil {
		t.Fatal("an idle cookie call must not leave a browser running in the Host")
	}

	// The private-allowed profile is isolated from strict.
	list, err := liveRemoteCookies(t, &h, "browser.cookies.list", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemotePrivateAllowed})
	if err != nil {
		t.Fatalf("private list: %v", err)
	}
	if sites := list.(*proto.BrowserCookies).Sites; len(sites) != 0 {
		t.Fatalf("private-allowed saw strict cookies: %+v", sites)
	}

	exported, err := liveRemoteCookies(t, &h, "browser.cookies.export", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	cookies := exported.(*proto.BrowserCookieExport).Cookies
	if len(cookies) != 1 || cookies[0].Name != "sid" || cookies[0].Value != "strict-s3cr3t" {
		t.Fatalf("export = %+v", cookies)
	}

	privateCookie := proto.BrowserCookie{Name: "pid", Value: "private-s3cr3t", Domain: ".example.org", Path: "/", Expires: float64(time.Now().Add(time.Hour).Unix()), Secure: true}
	if _, err := liveRemoteCookies(t, &h, "browser.cookies.import", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemotePrivateAllowed, Cookies: []proto.BrowserCookie{privateCookie}}); err != nil {
		t.Fatalf("private import: %v", err)
	}
	cleared, err := liveRemoteCookies(t, &h, "browser.cookies.clear", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if cleared.(*proto.BrowserCookies).Removed != 1 {
		t.Fatalf("clear response = %+v", cleared)
	}
	stillPrivate, err := liveRemoteCookies(t, &h, "browser.cookies.list", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemotePrivateAllowed})
	if err != nil {
		t.Fatalf("private list after strict clear: %v", err)
	}
	if sites := stillPrivate.(*proto.BrowserCookies).Sites; len(sites) != 1 || sites[0].Domain != "example.org" {
		t.Fatalf("strict clear touched private-allowed: %+v", sites)
	}
}

func TestPersistRemoteSessionCookiesBoundsSessionOnly(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	got := []browsercookieswire.CDPCookie{{Name: "session", Expires: 0}, {Name: "persistent", Expires: 2_000_000_000}}
	persistRemoteSessionCookies(got, now)
	if want := float64(now.Add(remoteSessionCookieTTL).Unix()); got[0].Expires != want {
		t.Fatalf("session cookie expires = %v, want bounded %v", got[0].Expires, want)
	}
	if got[1].Expires != 2_000_000_000 {
		t.Fatalf("persistent cookie expires = %v, want unchanged", got[1].Expires)
	}
}

// TestRemoteCookiesLiveSessionCookieSurvivesTransientClose imports a session cookie (Expires 0) into an idle remote
// profile, lets the transient headless browser close, and reads it back in a fresh browser invocation.
func TestRemoteCookiesSessionSurvivesClose(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a browser")
	}
	bin, err := findBrowser()
	if err != nil {
		t.Skipf("no browser here: %v", err)
	}
	t.Setenv(previewBrowserEnv, bin.path)
	remoteStateEnv(t)
	var h Hosts
	t.Cleanup(h.Close)

	session := proto.BrowserCookie{Name: "sess", Value: "session-s3cr3t", Domain: ".example.com", Path: "/", Expires: 0, Secure: true}
	out, err := liveRemoteCookies(t, &h, "browser.cookies.import", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Cookies: []proto.BrowserCookie{session}})
	if err != nil {
		t.Fatalf("session import: %v", err)
	}
	if got := out.(*proto.BrowserCookies); got.Imported != 1 || got.Profile != proto.BrowserCookieProfileRemoteStrict {
		t.Fatalf("session import response = %+v", got)
	}
	if h.remote.b != nil {
		t.Fatal("idle session import left a browser running in the Host")
	}

	exported, err := liveRemoteCookies(t, &h, "browser.cookies.export", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}})
	if err != nil {
		t.Fatalf("session export after transient close: %v", err)
	}
	cs := exported.(*proto.BrowserCookieExport).Cookies
	if len(cs) != 1 || cs[0].Name != "sess" || cs[0].Value != "session-s3cr3t" {
		t.Fatalf("session cookie did not survive transient close: %+v", cs)
	}
	now := float64(time.Now().Unix())
	if cs[0].Expires <= now || cs[0].Expires > float64(time.Now().Add(remoteSessionCookieTTL+time.Minute).Unix()) {
		t.Fatalf("surviving session cookie expiry = %v, want bounded around %v", cs[0].Expires, now+remoteSessionCookieTTL.Seconds())
	}
	list, err := liveRemoteCookies(t, &h, "browser.cookies.list", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict})
	if err != nil {
		t.Fatalf("session list after transient close: %v", err)
	}
	if sites := list.(*proto.BrowserCookies).Sites; len(sites) != 1 || sites[0].Domain != "example.com" || sites[0].Count != 1 {
		t.Fatalf("session list after transient close = %+v", sites)
	}
}

func TestRemoteCookiesLiveReusesRunningPipe(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a browser")
	}
	bin, err := findBrowser()
	if err != nil {
		t.Skipf("no browser here: %v", err)
	}
	t.Setenv(previewBrowserEnv, bin.path)
	remoteStateEnv(t)
	var h Hosts
	h.init()
	t.Cleanup(h.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := h.remote.acquire(ctx, t.Logf)
	if err != nil {
		t.Fatalf("start remote browser: %v", err)
	}
	h.remote.release(t.Logf)
	if h.remote.b != b || !b.alive() {
		t.Fatal("remote browser did not stay running")
	}
	cookie := proto.BrowserCookie{Name: "rid", Value: "running-s3cr3t", Domain: ".example.com", Path: "/", Expires: float64(time.Now().Add(time.Hour).Unix()), Secure: true}
	if _, err := liveRemoteCookies(t, &h, "browser.cookies.import", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Cookies: []proto.BrowserCookie{cookie}}); err != nil {
		t.Fatalf("import on running browser: %v", err)
	}
	if h.remote.b != b {
		t.Fatal("cookie call replaced the running remote browser")
	}
	exported, err := liveRemoteCookies(t, &h, "browser.cookies.export", proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}})
	if err != nil {
		t.Fatalf("export on running browser: %v", err)
	}
	if cs := exported.(*proto.BrowserCookieExport).Cookies; len(cs) != 1 || cs[0].Value != "running-s3cr3t" {
		t.Fatalf("export on running browser = %+v", cs)
	}
}

// TestStartRemotePreviewBrowserEarlyExitCleansEphemeralMarker covers a browser that exits during startup: the exit
// goroutine calls b.stop before startRemotePreviewBrowser returns and registers its cleanup. The marker must be
// removed and the stop state must be race-free under -race.
func TestStartRemotePreviewBrowserEarlyExitCleansEphemeralMarker(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fake-chrome")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(previewBrowserEnv, bin)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	old := startRemoteBrowserProcessFn
	t.Cleanup(func() { startRemoteBrowserProcessFn = old })
	for i := 0; i < 40; i++ {
		var stopped sync.WaitGroup
		stopped.Add(1)
		startRemoteBrowserProcessFn = func(_ context.Context, _ browserBin, _ []string, extraStop func()) (*previewBrowser, error) {
			b := &previewBrowser{name: "Fake Chrome 131", exited: make(chan struct{}), pages: map[string]*previewTab{}, targets: map[string]*previewTab{}}
			base := func() {
				close(b.exited)
				if extraStop != nil {
					extraStop()
				}
			}
			b.stop = b.withStopHooks(base)
			// Simulate the exit goroutine racing with the return: call b.stop before and while startRemotePreviewBrowser
			// stores the ephemeral marker and adds its stop hook.
			go func() {
				b.stop()
				stopped.Done()
			}()
			return b, nil
		}
		b, err := startRemotePreviewBrowser(context.Background(), false)
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		stopped.Wait()
		if remoteBrowserEphemeralProfile(b) {
			t.Fatalf("iteration %d: ephemeral marker left behind after early exit", i)
		}
	}
}
