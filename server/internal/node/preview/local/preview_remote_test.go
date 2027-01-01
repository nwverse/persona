package local

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

func TestRemoteTopErrorPolicy(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "javascript:alert(1)", "chrome://settings", "data:text/html,x", "ftp://example.com/", "https://user:pass@example.com/"} {
		if err := remoteTopError(raw, true); !errors.Is(err, netaddr.ErrInvalidURL) {
			t.Errorf("%q: %v, want invalid", raw, err)
		}
	}
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		if err := remoteTopError(raw, true); !errors.Is(err, netaddr.ErrMetadataBlocked) {
			t.Errorf("%q: %v, want metadata block", raw, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:8080/", "http://10.0.0.5/", "http://192.168.1.1/", "http://169.254.1.1/", "http://100.64.0.1/"} {
		if err := remoteTopError(raw, false); !errors.Is(err, netaddr.ErrPrivateBlocked) {
			t.Errorf("%q: %v, want private block", raw, err)
		}
		if err := remoteTopError(raw, true); err != nil {
			t.Errorf("%q with allowance: %v", raw, err)
		}
	}
	if err := remoteTopError("about:blank", false); err != nil {
		t.Errorf("about:blank: %v", err)
	}
	if err := remoteTopError("https://93.184.216.34/", false); err != nil {
		t.Errorf("public literal: %v", err)
	}
}

func TestOpenPreviewURLValidation(t *testing.T) {
	remote := NewRemoteHost(false)
	private := NewRemoteHost(true)
	local := Host{}
	call := func(body string) error {
		_, err := OpenPreview(context.Background(), json.RawMessage(body), nil, t.Logf, &local, &remote, &private)
		return err
	}
	rpcCode := func(err error) string {
		var re *rpc.Error
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{"id":"s1","url":"file:///etc/passwd"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","url":"javascript:alert(1)"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","url":"data:text/html,x"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","url":"chrome://settings"}`, nodeproto.CodeLinkURLInvalid},
		{`{"url":"https://example.com"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","port":5173,"url":"https://example.com/"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","path":"/x","url":"https://example.com/"}`, nodeproto.CodeLinkURLInvalid},
		{`{"id":"s1","url":"http://169.254.169.254/latest/meta-data/"}`, nodeproto.CodeLinkMetadataBlocked},
		{`{"id":"s1","url":"http://169.254.169.254/","allow_private_network":true}`, nodeproto.CodeLinkMetadataBlocked},
		{`{"id":"s1","url":"http://100.100.100.200/","allow_private_network":true}`, nodeproto.CodeLinkMetadataBlocked},
		{`{"id":"s1","url":"http://metadata.google.internal/","allow_private_network":true}`, nodeproto.CodeLinkMetadataBlocked},
		{`{"id":"s1","url":"http://127.0.0.1:8080/"}`, nodeproto.CodeLinkPrivateNetwork},
		{`{"id":"s1","url":"http://10.0.0.5/"}`, nodeproto.CodeLinkPrivateNetwork},
	} {
		if err := call(tc.body); rpcCode(err) != tc.code {
			t.Errorf("%s: err=%v code=%q want %q", tc.body, err, rpcCode(err), tc.code)
		}
	}
}

func TestRemoteBrowserProfileAndArgs(t *testing.T) {
	_, stateRoot := remoteStateEnv(t)
	base := filepath.Join(stateRoot, "remote-browser")
	wantStrict := filepath.Join(base, "strict")
	wantPrivate := filepath.Join(base, "private-allowed")
	if dir, err := remoteProfileDir(false); err != nil || dir != wantStrict {
		t.Fatalf("strict remote profile at %q (%v), want %q", dir, err, wantStrict)
	}
	if dir, err := remoteProfileDir(true); err != nil || dir != wantPrivate {
		t.Fatalf("private-allowed remote profile at %q (%v), want %q", dir, err, wantPrivate)
	}
	if wantStrict == wantPrivate {
		t.Fatal("strict and private-allowed profiles share a directory")
	}
	for _, dir := range []string{base, wantStrict, wantPrivate} {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("remote profile folder %s: %v (%v), want a 0700 directory", dir, st, err)
		}
	}
	if preview, err := previewProfileDir(); err != nil || preview == base || preview == wantStrict || preview == wantPrivate {
		t.Fatalf("dev preview profile %q must stay separate from remote profiles %q/%q (%v)", preview, wantStrict, wantPrivate, err)
	}

	args := remoteBrowserArgs(wantStrict, "127.0.0.1:12345")
	joined := " " + strings.Join(args, " ") + " "
	for _, flag := range []string{
		"--user-data-dir=" + wantStrict,
		"--proxy-server=http://127.0.0.1:12345",
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--headless=new",
	} {
		if !strings.Contains(joined, " "+flag+" ") {
			t.Errorf("remote browser args missing %q: %v", flag, args)
		}
	}
	if strings.Count(joined, "about:blank") != 1 {
		t.Errorf("about:blank appears %d times: %v", strings.Count(joined, "about:blank"), args)
	}

	// A symlink at the remote-browser parent folder is refused for both policies.
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	theirs := t.TempDir()
	if err := os.Symlink(theirs, base); err != nil {
		t.Fatal(err)
	}
	for _, allow := range []bool{false, true} {
		if dir, err := remoteProfileDir(allow); err == nil {
			t.Fatalf("remote profile at %s through a symlinked parent (allowPrivate=%v)", dir, allow)
		}
	}
	bin := filepath.Join(t.TempDir(), "my-chrome")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(previewBrowserEnv, bin)
	if _, err := startRemotePreviewBrowser(context.Background(), false); err == nil || !strings.Contains(err.Error(), "profile folder") {
		t.Fatalf("started with the remote profile behind a symlink: %v", err)
	}
	if _, err := os.Stat(bin + ".ran"); err == nil {
		t.Fatal("ran the browser with the remote profile behind a symlink")
	}
	if ents, err := os.ReadDir(theirs); err != nil || len(ents) != 0 {
		t.Fatalf("wrote into the symlink's target: %v (%v)", ents, err)
	}

	// A symlink planted at the policy subfolder is refused for that policy, leaving the other one usable.
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	strictDir, err := remoteProfileDir(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(strictDir); err != nil {
		t.Fatal(err)
	}
	theirs2 := t.TempDir()
	if err := os.Symlink(theirs2, strictDir); err != nil {
		t.Fatal(err)
	}
	if dir, err := remoteProfileDir(false); err == nil {
		t.Fatalf("strict remote profile at %s through a symlink", dir)
	}
	if dir, err := remoteProfileDir(true); err != nil || dir != wantPrivate {
		t.Fatalf("private-allowed profile failed beside a strict symlink: %q (%v)", dir, err)
	}
	if _, err := startRemotePreviewBrowser(context.Background(), false); err == nil || !strings.Contains(err.Error(), "profile folder") {
		t.Fatalf("started with the strict profile behind a symlink: %v", err)
	}
	if _, err := os.Stat(bin + ".ran"); err == nil {
		t.Fatal("ran the browser with the policy profile behind a symlink")
	}
	if ents, err := os.ReadDir(theirs2); err != nil || len(ents) != 0 {
		t.Fatalf("wrote into the policy symlink's target: %v (%v)", ents, err)
	}

	// A policy folder another local user could open (loose mode) is refused too.
	if err := os.RemoveAll(strictDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(strictDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strictDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if dir, err := remoteProfileDir(false); err == nil {
		t.Fatalf("strict remote profile at %s with open permissions", dir)
	}
}

// The strict and private-allowed remote browsers use different profile directories, so Chromium's single-instance
// profile lock cannot make one policy's running browser block the other; both start concurrently without a lock
// conflict.
func TestRemoteProfilePoliciesAreSeparateAndConcurrent(t *testing.T) {
	_, stateRoot := remoteStateEnv(t)
	base := filepath.Join(stateRoot, "remote-browser")
	strictDir, err := remoteProfileDir(false)
	if err != nil {
		t.Fatal(err)
	}
	privateDir, err := remoteProfileDir(true)
	if err != nil {
		t.Fatal(err)
	}
	if strictDir != filepath.Join(base, "strict") || privateDir != filepath.Join(base, "private-allowed") || strictDir == privateDir {
		t.Fatalf("profile dirs strict=%q private=%q", strictDir, privateDir)
	}

	oldStart := startRemoteBrowserFn
	t.Cleanup(func() { startRemoteBrowserFn = oldStart })
	var mu sync.Mutex
	got := map[bool]string{}
	attempted := make(chan bool, 2)
	gate := make(chan struct{})
	var gateOnce sync.Once
	release := func() { gateOnce.Do(func() { close(gate) }) }
	defer release()
	startRemoteBrowserFn = func(_ context.Context, allowPrivate bool) (*previewBrowser, error) {
		dir, err := remoteProfileDir(allowPrivate)
		if err != nil {
			attempted <- false
			return nil, err
		}
		// Mirror Chromium's single-instance profile lock: one live browser per profile directory.
		if err := os.Mkdir(filepath.Join(dir, "SingletonLock"), 0o700); err != nil {
			attempted <- false
			return nil, fmt.Errorf("remote browser profile %s is already in use: %w", dir, err)
		}
		mu.Lock()
		got[allowPrivate] = dir
		mu.Unlock()
		attempted <- true
		<-gate // hold both profile locks at the same time until the test has seen both start
		return newTrackedFakeBrowser(fmt.Sprintf("remote-%v", allowPrivate)).b, nil
	}

	strictHost := NewRemoteHost(false)
	privateHost := NewRemoteHost(true)
	t.Cleanup(func() {
		strictHost.Close()
		privateHost.Close()
	})
	results := make(chan error, 2)
	acquire := func(h *Host) {
		_, err := h.acquire(context.Background(), noopPreviewLog)
		results <- err
	}
	go acquire(&strictHost)
	go acquire(&privateHost)
	for i := 0; i < 2; i++ {
		select {
		case ok := <-attempted:
			if !ok {
				release()
				t.Fatalf("a remote policy could not start its own browser profile")
			}
		case <-time.After(5 * time.Second):
			release()
			t.Fatal("timed out waiting for both remote policies to start")
		}
	}
	release()
	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("concurrent remote browser start: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for both remote browsers to start")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got[false] != strictDir || got[true] != privateDir || got[false] == got[true] {
		t.Fatalf("started profiles strict=%q private=%q, want %q and %q", got[false], got[true], strictDir, privateDir)
	}
	for _, dir := range []string{strictDir, privateDir} {
		if st, err := os.Stat(filepath.Join(dir, "SingletonLock")); err != nil || !st.IsDir() {
			t.Fatalf("profile lock for %s: %v (%v)", dir, st, err)
		}
	}
}

// The per-instance proxy credential stays out of the browser's arguments: --proxy-server names only the loopback
// address and the tab answers the proxy's Basic challenge over CDP.
func TestRemoteProxyCredentialsStayOutOfBrowserArgs(t *testing.T) {
	remoteStateEnv(t)
	for _, allowPrivate := range []bool{false, true} {
		profile, proxy, args, err := prepareRemoteBrowser(allowPrivate)
		if err != nil {
			t.Fatal(err)
		}
		joined := " " + strings.Join(args, " ") + " "
		if proxy.auth.user == "" || len(proxy.auth.pass) != 64 {
			t.Fatalf("proxy credential missing or weak (allowPrivate=%v)", allowPrivate)
		}
		if strings.Contains(joined, proxy.auth.user) || strings.Contains(joined, proxy.auth.pass) || strings.Contains(joined, "@") {
			t.Fatalf("browser arguments carry proxy credentials (allowPrivate=%v): %v", allowPrivate, args)
		}
		if !strings.Contains(joined, " --proxy-server=http://"+proxy.addr()+" ") {
			t.Fatalf("--proxy-server must be the bare loopback address (allowPrivate=%v): %v", allowPrivate, args)
		}
		if !strings.Contains(joined, " --user-data-dir="+profile.Dir+" ") {
			t.Fatalf("--user-data-dir must be the policy profile (allowPrivate=%v): %v", allowPrivate, args)
		}
		proxy.close()
	}
}

// Fetch.authRequired answers only the loopback proxy's challenge with the proxy credential; a site's own Server
// challenge (and any challenge on a non-remote tab) is answered Default, so the credential never reaches a site.
func TestRemoteFetchAuthRequiredOnlyAnswersProxyChallenges(t *testing.T) {
	in, browser := io.Pipe()
	defer browser.Close()
	defer in.Close()
	wire := &nopWriteCloser{}
	cdp := newCDPConn(in, wire, nil)
	const user = "proxy-user"
	const pass = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tab := &previewTab{
		b:         &previewBrowser{cdp: cdp},
		session:   "s1",
		remote:    true,
		proxyAuth: remoteProxyAuth{user: user, pass: pass},
	}
	command := func(source, requestID string) map[string]any {
		wire.Reset()
		params, err := json.Marshal(map[string]any{
			"requestId":     requestID,
			"authChallenge": map[string]any{"source": source, "origin": "http://127.0.0.1:8080", "scheme": "basic", "realm": "persona-remote-preview"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if tab.event("Fetch.authRequired", params) {
			t.Fatal("Fetch.authRequired ended the tab")
		}
		raw := strings.TrimRight(wire.String(), "\x00")
		parts := strings.Split(raw, "\x00")
		var msg map[string]any
		if err := json.Unmarshal([]byte(parts[len(parts)-1]), &msg); err != nil {
			t.Fatalf("continueWithAuth command: %q (%v)", raw, err)
		}
		if msg["method"] != "Fetch.continueWithAuth" {
			t.Fatalf("method = %v, want Fetch.continueWithAuth", msg["method"])
		}
		body, _ := msg["params"].(map[string]any)
		if body["requestId"] != requestID {
			t.Fatalf("requestId = %v, want %s", body["requestId"], requestID)
		}
		challenge, _ := body["authChallengeResponse"].(map[string]any)
		return challenge
	}

	proxyChallenge := command("Proxy", "req-proxy")
	if proxyChallenge["response"] != "ProvideCredentials" || proxyChallenge["username"] != user || proxyChallenge["password"] != pass {
		t.Fatalf("proxy challenge answer = %#v, want ProvideCredentials with the proxy credential", proxyChallenge)
	}

	serverChallenge := command("Server", "req-server")
	if serverChallenge["response"] != "Default" {
		t.Fatalf("server challenge answer = %#v, want Default", serverChallenge)
	}
	if _, ok := serverChallenge["username"]; ok {
		t.Fatalf("server challenge received a username: %#v", serverChallenge)
	}
	if _, ok := serverChallenge["password"]; ok {
		t.Fatalf("server challenge received a password: %#v", serverChallenge)
	}
	if raw := wire.String(); strings.Contains(raw, user) || strings.Contains(raw, pass) {
		t.Fatalf("server challenge command leaked the proxy credential: %s", raw)
	}

	tab.remote = false
	localChallenge := command("Proxy", "req-local")
	if localChallenge["response"] != "Default" {
		t.Fatalf("non-remote tab proxy challenge answer = %#v, want Default", localChallenge)
	}
	if raw := wire.String(); strings.Contains(raw, user) || strings.Contains(raw, pass) {
		t.Fatalf("non-remote tab command leaked the proxy credential: %s", raw)
	}
}

func TestRemoteHostLimitsAreIndependent(t *testing.T) {
	remote := NewRemoteHost(false)
	private := NewRemoteHost(true)
	local := Host{}
	if remote.tabsMax() != remoteTabsMax || remote.idleAfter() != remoteIdle {
		t.Fatalf("remote limits: tabs=%d idle=%v", remote.tabsMax(), remote.idleAfter())
	}
	if local.tabsMax() != previewTabsMax || local.idleAfter() != previewIdle {
		t.Fatalf("local limits changed: tabs=%d idle=%v", local.tabsMax(), local.idleAfter())
	}
	if remoteTabsMax > previewTabsMax || remoteIdle == previewIdle {
		t.Fatalf("remote browser must keep its own ceiling and idle timeout: tabs=%d/%d idle=%v/%v", remoteTabsMax, previewTabsMax, remoteIdle, previewIdle)
	}
	if private.remote == nil || private.remote.allowPrivate != true || remote.remote.allowPrivate != false {
		t.Fatalf("each remote host fixes its own private-network policy")
	}
}

// newRemoteOpenTestBrowser returns a previewBrowser backed by a minimal in-memory CDP responder, enough for
// preview.open URL mode to create one tab without starting Chromium.
func newRemoteOpenTestBrowser(t *testing.T, extraStop func()) *previewBrowser {
	t.Helper()
	toClientR, toClientW := io.Pipe()
	fromClientR, fromClientW := io.Pipe()
	cdp := newCDPConn(toClientR, fromClientW, nil)
	go func() {
		br := bufio.NewReader(fromClientR)
		for {
			line, err := readCDPMessage(br)
			if err != nil {
				return
			}
			var msg struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &msg) != nil || msg.ID == 0 {
				continue
			}
			var result any = map[string]any{}
			switch msg.Method {
			case "Target.createTarget":
				result = map[string]any{"targetId": "target-1"}
			case "Target.attachToTarget":
				result = map[string]any{"sessionId": "session-1"}
			case "Browser.getVersion":
				result = map[string]any{"userAgent": "HeadlessChrome/131"}
			case "Page.getFrameTree":
				result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "frame-1"}}}
			}
			reply, err := json.Marshal(map[string]any{"id": msg.ID, "result": result})
			if err != nil {
				return
			}
			if _, err := toClientW.Write(append(reply, 0)); err != nil {
				return
			}
		}
	}()
	exited := make(chan struct{})
	var stopOnce sync.Once
	closeAll := func() {
		_ = fromClientR.Close()
		_ = fromClientW.Close()
		_ = toClientR.Close()
		_ = toClientW.Close()
		select {
		case <-exited:
		default:
			close(exited)
		}
		if extraStop != nil {
			extraStop()
		}
	}
	b := &previewBrowser{
		name:    "Remote Chrome 131",
		cdp:     cdp,
		exited:  exited,
		pages:   map[string]*previewTab{},
		targets: map[string]*previewTab{},
	}
	b.stop = func() { stopOnce.Do(closeAll) }
	t.Cleanup(func() { stopOnce.Do(closeAll) })
	return b
}

// preview.open URL mode reports ephemeral_profile true when no durable user state folder exists, and omits the field
// for a durable profile.
func TestOpenPreviewRemoteReportsEphemeralProfile(t *testing.T) {
	openRemote := func(t *testing.T) map[string]any {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "fake-chrome")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv(previewBrowserEnv, bin)
		oldProcess := startRemoteBrowserProcessFn
		t.Cleanup(func() { startRemoteBrowserProcessFn = oldProcess })
		var gotArgs []string
		startRemoteBrowserProcessFn = func(_ context.Context, _ browserBin, args []string, extraStop func()) (*previewBrowser, error) {
			gotArgs = append([]string(nil), args...)
			return newRemoteOpenTestBrowser(t, extraStop), nil
		}
		mux := streams.New(func(string, any) error { return nil })
		remote := NewRemoteHost(false)
		t.Cleanup(func() {
			remote.Close()
			mux.CloseAll()
		})
		resp, err := OpenPreview(context.Background(), json.RawMessage(`{"id":"s1","url":"https://example.com/"}`), mux, noopPreviewLog, nil, &remote, nil)
		if err != nil {
			t.Fatal(err)
		}
		joined := " " + strings.Join(gotArgs, " ") + " "
		if !strings.Contains(joined, " --user-data-dir=") {
			t.Fatalf("remote browser args missing --user-data-dir: %v", gotArgs)
		}
		raw, err := json.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("ephemeral without durable state folder", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())
		t.Setenv("HOME", "")
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("XDG_CACHE_HOME", "")
		out := openRemote(t)
		if out["ephemeral_profile"] != true {
			t.Fatalf("preview.open response = %#v, want ephemeral_profile true", out)
		}
		if out["browser"] != "Remote Chrome 131" || out["mode"] != "url" {
			t.Fatalf("preview.open response = %#v", out)
		}
	})

	t.Run("durable state folder omits ephemeral_profile", func(t *testing.T) {
		remoteStateEnv(t)
		out := openRemote(t)
		if v, ok := out["ephemeral_profile"]; ok {
			t.Fatalf("preview.open response = %#v, want ephemeral_profile omitted, got %v", out, v)
		}
		if out["mode"] != "url" {
			t.Fatalf("preview.open response = %#v", out)
		}
	})
}
