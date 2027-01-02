package nodebrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/browserhost"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// resetManagedSlotsForTest reopens the package slots after a test called CloseManagedCDPBrowsers.
func resetManagedSlotsForTest() {
	for _, s := range []*managedSlot{managedSlots[false], managedSlots[true]} {
		s.mu.Lock()
		s.closed = false
		s.b = nil
		s.refs = 0
		s.starting = nil
		s.startCancel = nil
		s.gen++
		s.stopIdleLocked()
		s.mu.Unlock()
	}
}

// managedTestEnv prepares the isolated filesystem/env for managed Linux CDP tests and resets package seams.
func managedTestEnv(t *testing.T) string {
	t.Helper()
	resetManagedSlotsForTest()
	withLinuxBrowser(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, "")
	t.Setenv(envBrowserManaged, "1")

	oldHome := egoHome
	egoHome = func() string { return home }
	oldFind, oldStart := managedFindBrowser, managedStartProcess
	oldIdle, oldMax := managedCDPIdle, managedTabsMax
	t.Cleanup(func() {
		CloseManagedCDPBrowsers()
		time.Sleep(150 * time.Millisecond) // sleep-ok: let Chromium helper exit before temp cleanup
		managedFindBrowser, managedStartProcess = oldFind, oldStart
		managedCDPIdle, managedTabsMax = oldIdle, oldMax
		egoHome = oldHome
		cdpSessions.reset()
	})
	return home
}

type managedFakeStarts struct {
	mu      sync.Mutex
	starts  []managedLaunch
	stopped []chan struct{}
}

func (m *managedFakeStarts) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.starts)
}

func (m *managedFakeStarts) last(t *testing.T) managedLaunch {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.starts) == 0 {
		t.Fatal("no managed browser was started")
	}
	return m.starts[len(m.starts)-1]
}

// managedPipeBridgeGate is a test-only gate over the fake browser websocket bridge. It emulates Chromium pausing a
// target after Target.setAutoAttach(waitForDebuggerOnStart: true): commands for a paused target are held until the
// auto-attach session receives Runtime.runIfWaitingForDebugger, which makes the freeze regression test fail if the
// production resume path regresses.
type managedPipeBridgeGate interface {
	observeBrowserFrame(data []byte)
	routeCommand(msg []byte) [][]byte
}

var managedPipeBridgeGates sync.Map // *fakeCDPServer -> managedPipeBridgeGate

type managedPipePauseGate struct {
	mu              sync.Mutex
	targetBySession map[string]string
	pausedTargets   map[string]string // targetId -> auto-attach sessionId
	held            map[string][][]byte
}

func newManagedPipePauseGate() *managedPipePauseGate {
	return &managedPipePauseGate{
		targetBySession: map[string]string{},
		pausedTargets:   map[string]string{},
		held:            map[string][][]byte{},
	}
}

func (g *managedPipePauseGate) observeBrowserFrame(data []byte) {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			SessionID          string `json:"sessionId"`
			WaitingForDebugger bool   `json:"waitingForDebugger"`
			TargetInfo         struct {
				TargetID string `json:"targetId"`
			} `json:"targetInfo"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &msg) != nil || msg.Method != "Target.attachedToTarget" {
		return
	}
	sid, tid := msg.Params.SessionID, msg.Params.TargetInfo.TargetID
	if sid == "" || tid == "" {
		return
	}
	g.mu.Lock()
	g.targetBySession[sid] = tid
	if msg.Params.WaitingForDebugger {
		g.pausedTargets[tid] = sid
	}
	g.mu.Unlock()
}

func (g *managedPipePauseGate) routeCommand(msg []byte) [][]byte {
	var req struct {
		Method    string `json:"method"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(msg, &req) != nil {
		return [][]byte{msg}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	tid := g.targetBySession[req.SessionID]
	if req.Method == "Runtime.runIfWaitingForDebugger" && tid != "" {
		if autoSID, paused := g.pausedTargets[tid]; paused && autoSID == req.SessionID {
			delete(g.pausedTargets, tid)
			held := g.held[tid]
			delete(g.held, tid)
			out := make([][]byte, 0, 1+len(held))
			out = append(out, msg)
			out = append(out, held...)
			return out
		}
	}
	if tid != "" {
		if _, paused := g.pausedTargets[tid]; paused {
			g.held[tid] = append(g.held[tid], msg)
			return nil
		}
	}
	return [][]byte{msg}
}

// startFakeManagedPipeBridge connects a managed NUL-delimited CDP pipe to the existing loopback WebSocket fake so
// managed-mode tests exercise the real pipe transport, framing, shared handle dispatch and event fanout.
func startFakeManagedPipeBridge(t *testing.T, fake *fakeCDPServer) (*managedCDPPipe, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	wsURL := "ws" + strings.TrimPrefix(fake.srv.URL, "http") + "/devtools/browser/test"
	hc := newLoopbackHTTPClient(cdpProbeTimeout)
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		cancel()
		hc.CloseIdleConnections()
		t.Fatal(err)
	}
	clientR, clientW := io.Pipe()
	serverR, serverW := io.Pipe()
	pipe := newManagedCDPPipe(serverR, clientW)
	var gate managedPipeBridgeGate
	if loaded, ok := managedPipeBridgeGates.Load(fake); ok {
		gate = loaded.(managedPipeBridgeGate)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		br := bufio.NewReader(clientR)
		writeFrame := func(frame []byte) bool {
			if err := ws.Write(ctx, websocket.MessageText, frame); err != nil {
				_ = serverW.Close()
				return false
			}
			return true
		}
		for {
			msg, err := readManagedCDPMessage(br)
			if err != nil {
				_ = ws.Close(websocket.StatusNormalClosure, "")
				_ = serverW.Close()
				return
			}
			if gate == nil {
				if !writeFrame(msg) {
					return
				}
				continue
			}
			for _, frame := range gate.routeCommand(msg) {
				if !writeFrame(frame) {
					return
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				_ = serverW.CloseWithError(err)
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			if gate != nil {
				gate.observeBrowserFrame(data)
			}
			frame := append(append([]byte(nil), data...), 0)
			if _, err := serverW.Write(frame); err != nil {
				return
			}
		}
	}()
	var once sync.Once
	closeBridge := func() {
		once.Do(func() {
			cancel()
			_ = ws.CloseNow()
			_ = clientR.Close()
			_ = clientW.Close()
			_ = serverR.Close()
			_ = serverW.Close()
			wg.Wait()
			hc.CloseIdleConnections()
		})
	}
	t.Cleanup(closeBridge)
	return pipe, closeBridge
}

func installFakeManagedProcess(t *testing.T, fake *fakeCDPServer) *managedFakeStarts {
	t.Helper()
	rec := &managedFakeStarts{}
	managedFindBrowser = func() (browserhost.BrowserBin, error) {
		return browserhost.NewBrowserBin("Fake Chromium", "/fake/chromium"), nil
	}
	managedStartProcess = func(_ context.Context, launch managedLaunch) (*managedBrowser, error) {
		pipe, closeBridge := startFakeManagedPipeBridge(t, fake)
		fake.mu.Lock()
		version := fake.versionBrowser
		fake.mu.Unlock()
		rec.mu.Lock()
		rec.starts = append(rec.starts, launch)
		exited := make(chan struct{})
		rec.stopped = append(rec.stopped, exited)
		rec.mu.Unlock()
		var once sync.Once
		return &managedBrowser{
			pipe:    pipe,
			version: cdpVersionInfo{Browser: version, ProtocolVersion: "1.3"},
			exited:  exited,
			stopProc: func() {
				once.Do(func() {
					close(exited)
					go closeBridge()
				})
			},
		}, nil
	}
	return rec
}

func TestManagedLinuxCDPDefaultOffAndExplicitPrecedence(t *testing.T) {
	withLinuxBrowser(t)
	ctx := context.Background()

	// Default off: no env -> zero status, no discovery, no sockets.
	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, "")
	t.Setenv(envBrowserManaged, "")
	oldFind := managedFindBrowser
	findCalls := 0
	managedFindBrowser = func() (browserhost.BrowserBin, error) {
		findCalls++
		return browserhost.BrowserBin{}, errors.New("must not discover")
	}
	t.Cleanup(func() { managedFindBrowser = oldFind })
	if got := Status(ctx); !reflect.DeepEqual(got, proto.Browser{}) || findCalls != 0 {
		t.Fatalf("default-off Linux status = %+v (discover calls=%d), want zero without probing", got, findCalls)
	}
	if ep, configured, err := loadCDPEndpoint(); configured || err != nil || ep.managed {
		t.Fatalf("default-off endpoint = (%+v, %v, %v), want unconfigured", ep, configured, err)
	}

	// Invalid managed opt-in fails closed with a configuration error, still without discovery.
	t.Setenv(envBrowserManaged, "maybe")
	if ep, configured, err := loadCDPEndpoint(); !configured || err == nil || ep.managed {
		t.Fatalf("invalid managed opt-in = (%+v, %v, %v), want configured error", ep, configured, err)
	}
	if findCalls != 0 {
		t.Fatalf("invalid managed opt-in probed discovery %d times", findCalls)
	}

	// Explicit PERSONA_BROWSER_CDP_URL / PORT wins even when managed mode is on and keeps working unchanged.
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserManaged, "1")
	t.Setenv(envBrowserCDPPort, fmt.Sprintf("%d", fake.port()))
	t.Setenv(envBrowserCDPURL, "")
	ep, configured, err := loadCDPEndpoint()
	if err != nil || !configured || ep.managed || ep.cfg.Port != fake.port() || ep.cfg.BaseURL != fmt.Sprintf("http://127.0.0.1:%d", fake.port()) {
		t.Fatalf("explicit port with managed on = (%+v, %v, %v)", ep, configured, err)
	}
	t.Setenv(envBrowserCDPURL, fmt.Sprintf("http://localhost:%d", fake.port()))
	ep, configured, err = loadCDPEndpoint()
	if err != nil || !configured || ep.managed || ep.cfg.Host != "localhost" || ep.cfg.Port != fake.port() {
		t.Fatalf("explicit URL with managed on = (%+v, %v, %v)", ep, configured, err)
	}
	invalidateCDPCache()
	got := Status(ctx)
	if got.Backend != "cdp" || !got.Ready || got.Version != "HeadlessChrome/131.0.6778.0" || findCalls != 0 {
		t.Fatalf("explicit status with managed on = %+v (discover calls=%d)", got, findCalls)
	}
}

func TestManagedLinuxCDPStatusLaunchProfileProxyAndIdleShutdown(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = 80 * time.Millisecond
	ctx := context.Background()

	got := Status(ctx)
	if got.Backend != "cdp" || !got.Installed || !got.SetUp || got.Analytics != "off" || !got.Ready ||
		got.Version != "HeadlessChrome/131.0.6778.0" || got.Note != "" {
		t.Fatalf("managed status = %+v", got)
	}
	if rec.count() != 1 {
		t.Fatalf("managed starts = %d, want 1", rec.count())
	}
	launch := rec.last(t)
	if launch.allowPrivate {
		t.Fatal("managed status used the private-allowed profile")
	}
	wantDir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "persona", managedProfileBase, browserhost.ProfileStrict)
	if runtime.GOOS == "darwin" {
		wantDir = filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "Persona", managedProfileBase, browserhost.ProfileStrict)
	}
	if launch.profile.Dir() != wantDir {
		t.Fatalf("managed profile = %q, want isolated strict profile %q", launch.profile.Dir(), wantDir)
	}
	if st, err := os.Lstat(wantDir); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("managed profile mode = %v (%v), want 0700 directory", st, err)
	}
	joined := " " + strings.Join(launch.args, " ") + " "
	for _, flag := range []string{
		"--headless=new",
		"--remote-debugging-pipe",
		"--user-data-dir=" + wantDir,
		"--proxy-server=http://" + launch.proxy.Addr(),
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	} {
		if !strings.Contains(joined, " "+flag+" ") {
			t.Errorf("managed browser args missing %q: %v", flag, launch.args)
		}
	}
	for _, forbidden := range []string{"--remote-debugging-port", "--remote-debugging-address"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("managed browser args must not expose a TCP debugging port; found %q: %v", forbidden, launch.args)
		}
	}
	auth := launch.proxy.Auth()
	if auth.Username() == "" || len(auth.Password()) != 64 {
		t.Fatalf("managed proxy credential weak: user=%q passlen=%d", auth.Username(), len(auth.Password()))
	}
	if strings.Contains(joined, auth.Username()) || strings.Contains(joined, auth.Password()) || strings.Contains(joined, "@") {
		t.Fatalf("managed browser args leaked proxy credentials: %v", launch.args)
	}
	// The managed profile is not any personal desktop browser profile.
	for _, personal := range []string{".config/google-chrome", ".config/chromium", ".config/microsoft-edge", ".mozilla/firefox"} {
		if strings.Contains(launch.profile.Dir(), personal) {
			t.Fatalf("managed profile %q points at a personal browser profile", launch.profile.Dir())
		}
	}

	// A second status while the browser is alive reuses the same process.
	if got := Status(ctx); !got.Ready || rec.count() != 1 {
		t.Fatalf("second status = %+v (starts=%d), want reuse of running browser", got, rec.count())
	}

	// After the idle timeout the browser process and proxy shut down cleanly, and a later status starts a new one.
	rec.mu.Lock()
	stopped := rec.stopped[0]
	proxyAddr := launch.proxy.Addr()
	rec.mu.Unlock()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("managed browser did not shut down after idle timeout")
	}
	if c, err := net.DialTimeout("tcp", proxyAddr, 200*time.Millisecond); err == nil {
		c.Close()
		t.Fatalf("managed proxy %s still accepts connections after idle shutdown", proxyAddr)
	}
	if got := Status(ctx); !got.Ready || rec.count() != 2 {
		t.Fatalf("status after idle restart = %+v (starts=%d), want new managed browser", got, rec.count())
	}
}

func TestManagedLinuxCDPStrictAndPrivateAllowedProfilesAreSeparated(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx := context.Background()

	strictLease, err := acquireManagedCDP(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	privateLease, err := acquireManagedCDP(ctx, true)
	if err != nil {
		strictLease.Release()
		t.Fatal(err)
	}
	defer strictLease.Release()
	defer privateLease.Release()
	if rec.count() != 2 {
		t.Fatalf("managed starts = %d, want separate strict and private-allowed browsers", rec.count())
	}
	rec.mu.Lock()
	strictLaunch, privateLaunch := rec.starts[0], rec.starts[1]
	rec.mu.Unlock()
	if strictLaunch.allowPrivate || !privateLaunch.allowPrivate {
		t.Fatalf("policies strict=%v private=%v", strictLaunch.allowPrivate, privateLaunch.allowPrivate)
	}
	if strictLaunch.profile.Dir() == privateLaunch.profile.Dir() {
		t.Fatalf("strict and private-allowed share profile %q", strictLaunch.profile.Dir())
	}
	for _, tc := range []struct {
		launch managedLaunch
		want   string
	}{{strictLaunch, browserhost.ProfileStrict}, {privateLaunch, browserhost.ProfilePrivateAllowed}} {
		if filepath.Base(tc.launch.profile.Dir()) != tc.want {
			t.Fatalf("profile %q, want %s subfolder", tc.launch.profile.Dir(), tc.want)
		}
		if st, err := os.Lstat(tc.launch.profile.Dir()); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("profile %q mode %v (%v), want 0700", tc.launch.profile.Dir(), st, err)
		}
		if !strings.Contains(" "+strings.Join(tc.launch.args, " ")+" ", " --user-data-dir="+tc.launch.profile.Dir()+" ") {
			t.Fatalf("args do not use profile %q: %v", tc.launch.profile.Dir(), tc.launch.args)
		}
	}
	if strictLaunch.proxy == privateLaunch.proxy || strictLaunch.proxy.Addr() == privateLaunch.proxy.Addr() {
		t.Fatal("strict and private-allowed browsers share one proxy")
	}
	if a, b := strictLaunch.proxy.Auth(), privateLaunch.proxy.Auth(); a.Username() == b.Username() && a.Password() == b.Password() {
		t.Fatal("strict and private-allowed proxies share one credential")
	}
}

func TestManagedLinuxCDPTabCeilingAndConcurrentSessionIsolation(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	managedTabsMax = 2
	ctx := context.Background()

	// Two concurrent sessions each get their own tab and run concurrently under -race.
	var entered atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		if entered.Add(1) == 2 {
			unblock()
		}
		select {
		case <-release:
		case <-rctx.Done():
			return nil, rctx.Err()
		}
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()

	run := func(session string, wg *sync.WaitGroup, errs chan<- error) {
		defer wg.Done()
		res, err := Call(ctx, json.RawMessage(`{"session":"`+session+`","script":"return 1"}`))
		if err != nil {
			errs <- fmt.Errorf("%s: %w", session, err)
			return
		}
		if !strings.Contains(string(res.Output), "ok") {
			errs <- fmt.Errorf("%s output = %s", session, res.Output)
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, session := range []string{"managed-session-a", "managed-session-b"} {
		wg.Add(1)
		go run(session, &wg, errs)
	}
	waitDone := make(chan struct{})
	go func() { wg.Wait(); close(waitDone) }()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		unblock()
		t.Fatal("concurrent managed sessions did not finish")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if rec.count() != 1 {
		t.Fatalf("concurrent sessions started %d browsers, want 1 shared managed browser", rec.count())
	}

	// Each session owns only its own tab; closing session B cannot inspect or close session A's tab.
	stA := cdpSessions.get("managed-session-a")
	stB := cdpSessions.get("managed-session-b")
	stA.mu.Lock()
	tidA := stA.pages["p1"]
	stA.mu.Unlock()
	stB.mu.Lock()
	tidB := stB.pages["p1"]
	stB.mu.Unlock()
	if tidA == "" || tidB == "" || tidA == tidB {
		t.Fatalf("session targets A=%q B=%q, want distinct live tabs", tidA, tidB)
	}

	// A third session hits the machine-wide managed tab ceiling before creating a tab.
	_, err := Call(ctx, json.RawMessage(`{"session":"managed-session-c","script":"return 1"}`))
	if err == nil || !strings.Contains(err.Error(), "tab ceiling") {
		t.Fatalf("third session err = %v, want managed tab ceiling refusal", err)
	}

	clientB, _, err := cdpConnect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer clientB.close()
	closed, err := cdpSessions.closeSession(ctx, clientB, "managed-session-b")
	if err != nil || closed != 1 {
		t.Fatalf("closeSession(B) = (%d, %v), want 1 closed", closed, err)
	}
	fake.mu.Lock()
	closedTargets := append([]string(nil), fake.closedTargets...)
	_, targetAAlive := fake.targets[tidA]
	fake.mu.Unlock()
	if !targetAAlive {
		t.Fatalf("closing session B closed session A's target %s", tidA)
	}
	for _, tid := range closedTargets {
		if tid == tidA {
			t.Fatalf("closing session B closed session A's target %s", tidA)
		}
	}
	stA.mu.Lock()
	stillA := stA.pages["p1"]
	stA.mu.Unlock()
	if stillA != tidA {
		t.Fatalf("session A mapping changed after B closed: %q, want %q", stillA, tidA)
	}
	// A closed B slot frees capacity for a new session.
	if res, err := Call(ctx, json.RawMessage(`{"session":"managed-session-c","script":"return 1"}`)); err != nil {
		t.Fatalf("new session after B closed: %v", err)
	} else if !strings.Contains(string(res.Output), "ok") {
		t.Fatalf("new session output = %s", res.Output)
	}

	// Closing one logical handle releases only its lease and subscriptions; the shared pipe stays open for another
	// concurrent handle and remains alive after both handles close until the browser is actually stopped.
	clientX, _, err := cdpConnect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clientY, _, err := cdpConnect(ctx)
	if err != nil {
		clientX.close()
		t.Fatal(err)
	}
	slot := managedSlotFor(false)
	slot.mu.Lock()
	shared := slot.b
	slot.mu.Unlock()
	if shared == nil || shared.pipe == nil {
		t.Fatal("managed browser has no shared CDP pipe")
	}
	clientX.close()
	if shared.pipe.isDone() {
		t.Fatal("closing one logical client handle closed the shared CDP pipe")
	}
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfos"`
	}
	if err := clientY.call(ctx, "", "Target.getTargets", map[string]any{}, &targets); err != nil {
		t.Fatalf("other handle call after closing first handle: %v", err)
	}
	clientY.close()
	if shared.pipe.isDone() {
		t.Fatal("shared CDP pipe closed before browser stop")
	}
}

func TestManagedLinuxCDPAnswersLoopbackProxyAuthOnlyForProxyChallenges(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx := context.Background()

	findP1Session := func(session string) string {
		st := cdpSessions.get(session)
		st.mu.Lock()
		tid := st.pages["p1"]
		st.mu.Unlock()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for sid, target := range fake.sessions {
			if target == tid && strings.HasPrefix(sid, "sid-") {
				return sid
			}
		}
		return ""
	}
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, _ string, _ string) (json.RawMessage, error) {
		sid := findP1Session("managed-auth-session")
		if sid == "" {
			return nil, errors.New("p1 session not found")
		}
		_ = fc.emitEvent(rctx, sid, "Fetch.authRequired", map[string]any{
			"requestId":     "auth-proxy-1",
			"authChallenge": map[string]any{"source": "Proxy", "scheme": "basic", "realm": "persona-remote-preview"},
		})
		_ = fc.emitEvent(rctx, sid, "Fetch.authRequired", map[string]any{
			"requestId":     "auth-server-1",
			"authChallenge": map[string]any{"source": "Server", "scheme": "basic", "realm": "site"},
		})
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			fake.mu.Lock()
			found := 0
			for _, c := range fake.methodsSeen {
				if c.Method == "Fetch.continueWithAuth" {
					found++
				}
			}
			fake.mu.Unlock()
			if found >= 2 {
				return json.RawMessage(`{"value":"ok"}`), nil
			}
			time.Sleep(10 * time.Millisecond) // sleep-ok: poll for async Fetch.continueWithAuth
		}
		return nil, errors.New("timeout waiting for Fetch.continueWithAuth")
	}
	fake.mu.Unlock()

	res, err := Call(ctx, json.RawMessage(`{"session":"managed-auth-session","script":"return 1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Output), "ok") {
		t.Fatalf("managed proxy auth output = %s", res.Output)
	}
	launch := rec.last(t)
	auth := launch.proxy.Auth()
	var proxyAnswer, serverAnswer map[string]any
	fetchEnabled := false
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Fetch.enable" {
			if handle, _ := c.Params["handleAuthRequests"].(bool); handle {
				fetchEnabled = true
			}
		}
		if c.Method != "Fetch.continueWithAuth" {
			continue
		}
		reqID, _ := c.Params["requestId"].(string)
		resp, _ := c.Params["authChallengeResponse"].(map[string]any)
		switch reqID {
		case "auth-proxy-1":
			proxyAnswer = resp
		case "auth-server-1":
			serverAnswer = resp
		}
	}
	fake.mu.Unlock()
	if !fetchEnabled {
		t.Fatal("managed tab did not enable Fetch with handleAuthRequests")
	}
	if proxyAnswer == nil || proxyAnswer["response"] != "ProvideCredentials" ||
		proxyAnswer["username"] != auth.Username() || proxyAnswer["password"] != auth.Password() {
		t.Fatalf("proxy challenge answer = %#v, want ProvideCredentials with managed proxy credential", proxyAnswer)
	}
	if serverAnswer == nil || serverAnswer["response"] != "Default" {
		t.Fatalf("server challenge answer = %#v, want Default", serverAnswer)
	}
	if _, leaked := serverAnswer["username"]; leaked {
		t.Fatal("proxy credential offered to a site Server challenge")
	}
	// The credential appears only in Fetch.continueWithAuth for the Proxy challenge, never in browser args.
	if strings.Contains(" "+strings.Join(launch.args, " ")+" ", auth.Password()) {
		t.Fatal("proxy credential appeared in managed browser arguments")
	}
}

func TestManagedLinuxCDPRealChromiumLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a real headless Chromium")
	}
	if _, err := browserhost.FindBrowser(); err != nil {
		t.Skipf("no browser on this computer: %v", err)
	}
	managedTestEnv(t)
	managedCDPIdle = 150 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	got := Status(ctx)
	if got.Backend != "cdp" || !got.Installed || !got.SetUp || !got.Ready || got.Version == "" {
		t.Fatalf("real managed status = %+v", got)
	}
	slot := managedSlotFor(false)
	slot.mu.Lock()
	b := slot.b
	slot.mu.Unlock()
	if b == nil {
		t.Fatal("managed browser was not started")
	}
	if st, err := os.Lstat(b.profile.Dir()); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("real managed profile %q mode %v (%v), want 0700", b.profile.Dir(), st, err)
	}
	markerPath := filepath.Join(b.profile.Dir(), managedProcessMarker)
	if _, err := os.Lstat(markerPath); err != nil {
		t.Fatalf("real managed process marker missing: %v", err)
	}
	if st, err := os.Lstat(filepath.Join(b.profile.Dir(), managedProfileLockFile)); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("real managed profile lock missing or not regular: %v (%v)", st, err)
	}
	rec, present, err := readManagedProcessMarker(b.profile.Dir())
	if err != nil || !present {
		t.Fatalf("real managed process marker unreadable: present=%v err=%v", present, err)
	}
	selfID := osproc.Identify(os.Getpid()).Canonical()
	if !rec.ownerKnown || rec.ownerPID != os.Getpid() || !rec.ownerID.Matches(selfID) {
		t.Fatalf("real managed process marker owner = %d %q known=%v, want current node %d %q",
			rec.ownerPID, rec.ownerID.Start, rec.ownerKnown, os.Getpid(), selfID.Start)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		slot.mu.Lock()
		alive := slot.b != nil && slot.b.alive()
		slot.mu.Unlock()
		if !alive {
			slot.mu.Lock()
			nilNow := slot.b == nil
			slot.mu.Unlock()
			if nilNow {
				return
			}
		}
		time.Sleep(25 * time.Millisecond) // sleep-ok: poll real Chromium idle shutdown
	}
	t.Fatal("real managed Chromium did not shut down after idle timeout")
}

func TestManagedLinuxCDPRecoversLiveProfileOrphan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix process group fixture")
	}
	managedTestEnv(t)
	ctx := context.Background()
	profile, err := browserhost.EnsureProfile(managedProfileBase, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := profile.Dir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	portFile := filepath.Join(dir, "DevToolsActivePort")
	lockFile := filepath.Join(dir, "SingletonLock")
	closedPort := func() int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		return port
	}
	assertProfileClear := func() {
		t.Helper()
		for _, name := range append([]string{"DevToolsActivePort", managedProcessMarker}, managedProfileLockEntries...) {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("profile entry %s still present (%v)", name, err)
			}
		}
	}

	// Stale crash leftovers with no live process are cleared before a new start.
	if err := os.WriteFile(portFile, []byte(fmt.Sprintf("%d\n/devtools/browser/stale\n", closedPort())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("%s-2000000000", host), lockFile); err != nil {
		t.Fatal(err)
	}
	if err := recoverManagedProfile(ctx, dir); err != nil {
		t.Fatalf("stale profile recovery: %v", err)
	}
	assertProfileClear()

	// A live orphan left by an abnormal node exit holds the profile marker and singleton lock; recovery stops its
	// process group before clearing the port file so a replacement browser can acquire the profile lock.
	oldCmdline := managedProcessCmdline
	defer func() { managedProcessCmdline = oldCmdline }()
	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"sleep", "--user-data-dir=" + dir, "30"}, nil
	}
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Skipf("sleep fixture unavailable: %v", err)
	}
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = osproc.StopGroup(pid, true)
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
		}
	})
	deadOwnerPID, deadOwnerID := deadManagedProcessIdentity(t)
	if err := writeManagedProcessMarker(dir, pid, deadOwnerPID, deadOwnerID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(portFile, []byte(fmt.Sprintf("%d\n/devtools/browser/stale\n", closedPort())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, pid), lockFile); err != nil {
		t.Fatal(err)
	}
	if err := recoverManagedProfile(ctx, dir); err != nil {
		t.Fatalf("live orphan profile recovery: %v", err)
	}
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("orphaned managed browser process still running after profile recovery")
	}
	assertProfileClear()
}

func startManagedSleepFixture(t *testing.T, ownGroup bool) (int, <-chan struct{}) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix process fixture")
	}
	cmd := exec.Command("sleep", "30")
	if ownGroup {
		cmd.SysProcAttr = osproc.GroupAttr()
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("sleep fixture unavailable: %v", err)
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		if ownGroup {
			_ = osproc.StopGroup(pid, true)
		} else {
			_ = osproc.Kill(pid)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
	return pid, done
}

func deadManagedProcessIdentity(t *testing.T) (int, osproc.ProcIdentity) {
	t.Helper()
	pid, done := startManagedSleepFixture(t, true)
	id := osproc.Identify(pid).Canonical()
	if id.Start == "" {
		t.Fatal("sleep fixture has no start identity")
	}
	_ = osproc.StopGroup(pid, true)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sleep fixture did not exit")
	}
	return pid, id
}

func writeManagedLockAndPort(t *testing.T, dir string, host string, pid int) (string, string) {
	t.Helper()
	lock := filepath.Join(dir, "SingletonLock")
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, pid), lock); err != nil {
		t.Fatal(err)
	}
	port := filepath.Join(dir, "DevToolsActivePort")
	if err := os.WriteFile(port, []byte(fmt.Sprintf("%d\n/devtools/browser/legacy\n", closedLoopbackPort(t))), 0o600); err != nil {
		t.Fatal(err)
	}
	return lock, port
}

func closedLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func assertManagedProfileEntriesPresent(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("profile entry %s should be preserved: %v", name, err)
		}
	}
}

func TestManagedLinuxCDPRecoveryRejectsSelfPID(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	self := os.Getpid()
	deadOwnerPID, deadOwnerID := deadManagedProcessIdentity(t)
	if err := writeManagedProcessMarker(dir, self, deadOwnerPID, deadOwnerID); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, self)
	if err := recoverManagedProfile(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "own process") {
		t.Fatalf("self-pid recovery error = %v, want fail-closed own-process refusal", err)
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))
}

func TestManagedLinuxCDPRecoveryRejectsOwnProcessGroup(t *testing.T) {
	pid, _ := startManagedSleepFixture(t, false)
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	deadOwnerPID, deadOwnerID := deadManagedProcessIdentity(t)
	if err := writeManagedProcessMarker(dir, pid, deadOwnerPID, deadOwnerID); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, pid)
	err = recoverManagedProfile(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "own process group") {
		t.Fatalf("same-group recovery error = %v, want fail-closed process-group refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("same-group process was signaled despite guard")
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))

	// pid == selfPGID is rejected before any signal even when the target is in another group.
	ownPID, _ := startManagedSleepFixture(t, true)
	oldPGID := managedProcessPGID
	defer func() { managedProcessPGID = oldPGID }()
	managedProcessPGID = func(p int) (int, bool) {
		switch p {
		case os.Getpid():
			return ownPID, true
		case ownPID:
			return ownPID + 100000, true
		default:
			return 0, false
		}
	}
	id := osproc.Identify(ownPID).Canonical()
	if id.Start == "" {
		t.Fatal("sleep fixture has no start identity")
	}
	if err := stopManagedOrphanProcessGroup(ownPID, id); err == nil || !strings.Contains(err.Error(), "own process group") {
		t.Fatalf("pid == selfPGID error = %v, want refusal", err)
	}
	if !osproc.AliveMine(ownPID) {
		t.Fatal("pid == selfPGID fixture was signaled")
	}
}

func TestManagedLinuxCDPRecoveryRejectsUnverifiedIdentity(t *testing.T) {
	pid, _ := startManagedSleepFixture(t, true)
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, managedProcessMarker), []byte(fmt.Sprintf("%d -\n", pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, pid)
	err = recoverManagedProfile(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("empty-identity recovery error = %v, want fail-closed identity refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("unverified process was signaled")
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))
	if err := stopManagedOrphanProcessGroup(pid, osproc.ProcIdentity{}); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("empty-identity stop error = %v, want refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("unverified process was signaled by direct stop")
	}
}

func TestManagedLinuxCDPRecoveryLockRequiresProfileOwnership(t *testing.T) {
	pid, done := startManagedSleepFixture(t, true)
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, pid)
	oldCmdline := managedProcessCmdline
	defer func() { managedProcessCmdline = oldCmdline }()

	managedProcessCmdline = func(int) ([]string, error) {
		return nil, errors.New("permission denied")
	}
	if err := recoverManagedProfile(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "command line") {
		t.Fatalf("unreadable cmdline error = %v, want fail-closed refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("process with unreadable cmdline was signaled")
	}
	assertManagedProfileEntriesPresent(t, dir, filepath.Base(lock), filepath.Base(port))

	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"/opt/chromium", "--user-data-dir=" + filepath.Join(dir, "another-profile")}, nil
	}
	if err := recoverManagedProfile(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "does not own profile") {
		t.Fatalf("different-profile lock error = %v, want fail-closed refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("process with a different user-data-dir was signaled")
	}
	assertManagedProfileEntriesPresent(t, dir, filepath.Base(lock), filepath.Base(port))

	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"/opt/chromium", "--no-sandbox", "--user-data-dir=" + dir}, nil
	}
	if err := recoverManagedProfile(context.Background(), dir); err != nil {
		t.Fatalf("matching-profile recovery: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("matching-profile orphan still running")
	}
	for _, name := range []string{filepath.Base(lock), filepath.Base(port)} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("matching-profile recovery left %s (%v)", name, err)
		}
	}
}

func TestManagedLinuxCDPRecoveryMarkerRequiresProfileOwnership(t *testing.T) {
	pid, done := startManagedSleepFixture(t, true)
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	deadOwnerPID, deadOwnerID := deadManagedProcessIdentity(t)
	if err := writeManagedProcessMarker(dir, pid, deadOwnerPID, deadOwnerID); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, pid)
	oldCmdline := managedProcessCmdline
	defer func() { managedProcessCmdline = oldCmdline }()

	managedProcessCmdline = func(int) ([]string, error) {
		return nil, errors.New("permission denied")
	}
	if err := recoverManagedProfile(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "command line") {
		t.Fatalf("marker unreadable cmdline error = %v, want fail-closed refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("marker owner with unreadable cmdline was signaled")
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))

	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"/opt/chromium", "--user-data-dir=" + filepath.Join(dir, "another-profile")}, nil
	}
	if err := recoverManagedProfile(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "does not own profile") {
		t.Fatalf("marker different-profile error = %v, want fail-closed refusal", err)
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("marker owner with a different user-data-dir was signaled")
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))

	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"/opt/chromium", "--user-data-dir=" + dir}, nil
	}
	if err := recoverManagedProfile(context.Background(), dir); err != nil {
		t.Fatalf("matching marker recovery: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("matching-marker orphan still running")
	}
	for _, name := range []string{managedProcessMarker, filepath.Base(lock), filepath.Base(port)} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("matching marker recovery left %s (%v)", name, err)
		}
	}
}

func TestManagedStopChildProcessSkipsExitedProcess(t *testing.T) {
	pid, _ := startManagedSleepFixture(t, true)
	procID := osproc.Identify(pid).Canonical()
	if procID.Start == "" {
		t.Fatal("sleep fixture has no start identity")
	}
	exited := make(chan struct{})
	close(exited)
	called := false
	stopManagedChildProcess(pid, procID, exited, func() { called = true })
	if !called {
		t.Fatal("afterExit cleanup was not called for an exited child")
	}
	if !osproc.AliveMine(pid) {
		t.Fatal("exited child path signaled a live process with a reused PID")
	}
}

func TestManagedLinuxCDPRecoveryRejectsLiveOwner(t *testing.T) {
	ownerPID, _ := startManagedSleepFixture(t, true)
	browserPID, _ := startManagedSleepFixture(t, true)
	ownerID := osproc.Identify(ownerPID).Canonical()
	if ownerID.Start == "" {
		t.Fatal("owner fixture has no start identity")
	}
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeManagedProcessMarker(dir, browserPID, ownerPID, ownerID); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, browserPID)
	err = recoverManagedProfile(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "owned by live node process") {
		t.Fatalf("live-owner recovery error = %v, want active-owner refusal", err)
	}
	if !osproc.AliveMine(browserPID) {
		t.Fatal("another live node's browser was signaled during recovery")
	}
	if !osproc.AliveMine(ownerPID) {
		t.Fatal("live owning node was signaled during recovery")
	}
	assertManagedProfileEntriesPresent(t, dir, managedProcessMarker, filepath.Base(lock), filepath.Base(port))
}

func TestManagedLinuxCDPRecoveryClearsStaleSelfOwnedMarker(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	selfPID := os.Getpid()
	selfID := osproc.Identify(selfPID).Canonical()
	if selfID.Start == "" {
		t.Fatal("current node has no start identity")
	}
	deadPID, deadID := deadManagedProcessIdentity(t)
	line := fmt.Sprintf("%d %s %d %s\n", selfPID, selfID.Start, deadPID, deadID.Start)
	if err := os.WriteFile(filepath.Join(dir, managedProcessMarker), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, port := writeManagedLockAndPort(t, dir, host, deadPID)
	if err := recoverManagedProfile(context.Background(), dir); err != nil {
		t.Fatalf("stale self-owned marker recovery: %v", err)
	}
	for _, name := range []string{managedProcessMarker, filepath.Base(lock), filepath.Base(port)} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale self-owned recovery left %s (%v)", name, err)
		}
	}

	// A still-running browser left by this node under the held profile lock is stopped with the usual identity and
	// command-line proof rather than blocking every later start.
	pid, done := startManagedSleepFixture(t, true)
	oldCmdline := managedProcessCmdline
	defer func() { managedProcessCmdline = oldCmdline }()
	managedProcessCmdline = func(int) ([]string, error) {
		return []string{"sleep", "--user-data-dir=" + dir, "30"}, nil
	}
	if err := writeManagedProcessMarker(dir, pid, selfPID, selfID); err != nil {
		t.Fatal(err)
	}
	lock, port = writeManagedLockAndPort(t, dir, host, pid)
	if err := recoverManagedProfile(context.Background(), dir); err != nil {
		t.Fatalf("self-owned live orphan recovery: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("self-owned orphan still running after recovery")
	}
	for _, name := range []string{managedProcessMarker, filepath.Base(lock), filepath.Base(port)} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("self-owned orphan recovery left %s (%v)", name, err)
		}
	}
}

func TestManagedLinuxCDPProfileOwnershipLock(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, managedProfileLockFile)
	lock, err := acquireManagedProfileOwnerLock(dir)
	if err != nil {
		t.Fatalf("first owner lock: %v", err)
	}
	if _, err := acquireManagedProfileOwnerLock(dir); err == nil || !strings.Contains(err.Error(), "owned by live node process") {
		t.Fatalf("second owner lock error = %v, want active-owner refusal", err)
	}
	lock.release()
	if st, err := os.Lstat(lockPath); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("owner lock file after release: st=%v err=%v, want regular 0600 file", st, err)
	}
	recovered, err := acquireManagedProfileOwnerLock(dir)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	recovered.release()

	// Stale owner text from a dead process must not block acquisition; the kernel lock, not file contents, decides.
	if err := os.WriteFile(lockPath, []byte("999999 stale-start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale, err := acquireManagedProfileOwnerLock(dir)
	if err != nil {
		t.Fatalf("acquire over stale lock content: %v", err)
	}
	stale.release()
}

func TestManagedCmdlineOwnsProfile(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other")
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"equals form", []string{"chromium", "--user-data-dir=" + dir}, true},
		{"separate form", []string{"chromium", "--user-data-dir", dir}, true},
		{"another dir", []string{"chromium", "--user-data-dir=" + other}, false},
		{"separate another dir", []string{"chromium", "--user-data-dir", other}, false},
		{"missing value", []string{"chromium", "--user-data-dir"}, false},
		{"last matching", []string{"chromium", "--user-data-dir=" + other, "--user-data-dir=" + dir}, true},
		{"last different", []string{"chromium", "--user-data-dir=" + dir, "--user-data-dir=" + other}, false},
		{"no flag", []string{"chromium", "--headless=new"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := managedCmdlineOwnsProfile(tc.args, dir); got != tc.want {
				t.Fatalf("managedCmdlineOwnsProfile(%q, %q) = %v, want %v", tc.args, dir, got, tc.want)
			}
		})
	}
}

func TestManagedProcStatPGID(t *testing.T) {
	pgid, ok := managedProcStatPGID("1234 (chrome (renderer)) S 1 5678 5678 0 -1")
	if !ok || pgid != 5678 {
		t.Fatalf("managedProcStatPGID = (%d, %v), want (5678, true)", pgid, ok)
	}
	if _, ok := managedProcStatPGID("malformed"); ok {
		t.Fatal("managedProcStatPGID accepted malformed stat")
	}
}

func TestManagedLinuxCDPOpSecretFillGuidance(t *testing.T) {
	withLinuxBrowser(t)
	_, err := Call(context.Background(), json.RawMessage(`{"session":"s","script":"return 1","secrets":{}}`))
	if err == nil {
		t.Fatal("op:// secret fill was accepted on Linux CDP")
	}
	for _, want := range []string{"op:// secret fill is only supported on macOS ego lite", "/screen/<mid>", "VNC"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("secret fill refusal %q missing %q", err.Error(), want)
		}
	}
}

// rapidManagedTimer is a deterministic idle timer: the state machine decides when a callback (including a stale or
// already stopped one) fires, never wall-clock time.
type rapidManagedTimer struct {
	mu      sync.Mutex
	fn      func()
	stopped bool
	fired   int
}

func (t *rapidManagedTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasActive := !t.stopped && t.fired == 0
	t.stopped = true
	return wasActive
}

func (t *rapidManagedTimer) fire() {
	t.mu.Lock()
	t.fired++
	fn := t.fn
	t.mu.Unlock()
	fn()
}

// rapidManagedResource models one process group plus one policy proxy allocated by a start attempt.
type rapidManagedResource struct {
	id           int
	allowPrivate bool
	procAlive    bool
	proxyAlive   bool
	exited       chan struct{}
	exitOnce     sync.Once
	proceed      chan bool
	canceled     chan struct{}
	cancelOnce   sync.Once
	b            *managedBrowser
}

func (r *rapidManagedResource) closeExited() { r.exitOnce.Do(func() { close(r.exited) }) }

// rapidManagedLauncher is a fake managed browser launcher: immediate starts return success or failure, blocked starts
// publish their resource and wait for the state machine to choose the result.
type rapidManagedLauncher struct {
	mu        sync.Mutex
	block     [2]bool
	fail      [2]bool
	nextID    int
	active    map[int]*rapidManagedResource
	byBrowser map[*managedBrowser]int
	starts    [2]int
	started   chan *rapidManagedResource
}

func rapidSlotIndex(allowPrivate bool) int {
	if allowPrivate {
		return 1
	}
	return 0
}

func newRapidManagedLauncher() *rapidManagedLauncher {
	return &rapidManagedLauncher{
		active:    make(map[int]*rapidManagedResource),
		byBrowser: make(map[*managedBrowser]int),
		started:   make(chan *rapidManagedResource, 8),
	}
}

func (l *rapidManagedLauncher) setImmediate(allowPrivate, fail bool) {
	idx := rapidSlotIndex(allowPrivate)
	l.mu.Lock()
	l.block[idx] = false
	l.fail[idx] = fail
	l.mu.Unlock()
}

func (l *rapidManagedLauncher) setBlocked(allowPrivate bool) {
	idx := rapidSlotIndex(allowPrivate)
	l.mu.Lock()
	l.block[idx] = true
	l.fail[idx] = false
	l.mu.Unlock()
}

func (l *rapidManagedLauncher) start(ctx context.Context, allowPrivate bool) (*managedBrowser, error) {
	var errRapidStartFailed = errors.New("rapid fake managed browser failed to start")
	idx := rapidSlotIndex(allowPrivate)
	l.mu.Lock()
	l.nextID++
	id := l.nextID
	res := &rapidManagedResource{
		id: id, allowPrivate: allowPrivate, procAlive: true, proxyAlive: true, exited: make(chan struct{}),
	}
	l.active[id] = res
	l.starts[idx]++
	block, fail := l.block[idx], l.fail[idx]
	l.mu.Unlock()
	if !block {
		if fail {
			l.discardFailure(res)
			return nil, errRapidStartFailed
		}
		return l.completeSuccess(res), nil
	}
	res.proceed = make(chan bool, 1)
	res.canceled = make(chan struct{})
	go func() {
		<-ctx.Done()
		res.cancelOnce.Do(func() { close(res.canceled) })
	}()
	l.started <- res
	success := <-res.proceed
	if !success {
		l.discardFailure(res)
		return nil, errRapidStartFailed
	}
	return l.completeSuccess(res), nil
}

func (l *rapidManagedLauncher) completeSuccess(res *rapidManagedResource) *managedBrowser {
	b := &managedBrowser{
		allowPrivate: res.allowPrivate,
		exited:       res.exited,
		stopProc: func() {
			l.mu.Lock()
			res.procAlive = false
			res.closeExited()
			l.cleanupLocked(res)
			l.mu.Unlock()
		},
		proxyClose: func() {
			l.mu.Lock()
			res.proxyAlive = false
			l.cleanupLocked(res)
			l.mu.Unlock()
		},
	}
	l.mu.Lock()
	res.b = b
	l.byBrowser[b] = res.id
	l.mu.Unlock()
	return b
}

func (l *rapidManagedLauncher) cleanupLocked(res *rapidManagedResource) {
	if res.procAlive || res.proxyAlive {
		return
	}
	delete(l.active, res.id)
	if res.b != nil {
		delete(l.byBrowser, res.b)
	}
}

func (l *rapidManagedLauncher) discardFailure(res *rapidManagedResource) {
	l.mu.Lock()
	res.procAlive = false
	res.proxyAlive = false
	delete(l.active, res.id)
	l.mu.Unlock()
}

func (l *rapidManagedLauncher) crash(res *rapidManagedResource) {
	l.mu.Lock()
	res.procAlive = false
	res.closeExited()
	l.cleanupLocked(res)
	l.mu.Unlock()
}

func (l *rapidManagedLauncher) resourceID(b *managedBrowser) int {
	if b == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byBrowser[b]
}

func (l *rapidManagedLauncher) resource(id int) *rapidManagedResource {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[id]
}

func (l *rapidManagedLauncher) snapshot() (starts [2]int, active [2]int, allAlive bool, activeByID map[int]*rapidManagedResource) {
	l.mu.Lock()
	defer l.mu.Unlock()
	starts = l.starts
	allAlive = true
	activeByID = make(map[int]*rapidManagedResource, len(l.active))
	for id, res := range l.active {
		active[rapidSlotIndex(res.allowPrivate)]++
		if !res.procAlive || !res.proxyAlive {
			allAlive = false
		}
		activeByID[id] = res
	}
	return starts, active, allAlive, activeByID
}

type rapidManagedAcquireResult struct {
	lease *managedLease
	err   error
}

type rapidManagedLeaseModel struct {
	lease        *managedLease
	allowPrivate bool
	resID        int
	released     bool
}

type rapidManagedSlotModel struct {
	allowPrivate    bool
	closed          bool
	browserID       int
	refs            int
	inFlightID      int
	pendingAcquires int
	idleTimer       *rapidManagedTimer
	starts          int
}

type rapidWatchedExit struct {
	slot *managedSlot
	b    *managedBrowser
}

type rapidManagedSM struct {
	launcher     *rapidManagedLauncher
	timers       []*rapidManagedTimer
	results      [2]chan rapidManagedAcquireResult
	slots        [2]rapidManagedSlotModel
	leases       []*rapidManagedLeaseModel
	watches      []rapidWatchedExit
	closed       bool
	closeWaiters []chan struct{}
}

func newRapidManagedSM() *rapidManagedSM {
	resetManagedSlotsForTest()
	m := &rapidManagedSM{
		launcher: newRapidManagedLauncher(),
	}
	for i := range m.results {
		m.results[i] = make(chan rapidManagedAcquireResult, 32)
	}
	m.slots[0].allowPrivate = false
	m.slots[1].allowPrivate = true
	managedCDPIdle = 7 * time.Minute
	managedStartBrowser = m.launcher.start
	managedAfterFunc = func(d time.Duration, fn func()) managedTimer {
		timer := &rapidManagedTimer{fn: fn}
		m.timers = append(m.timers, timer)
		return timer
	}
	managedWatchExit = func(slot *managedSlot, b *managedBrowser) {
		m.watches = append(m.watches, rapidWatchedExit{slot: slot, b: b})
	}
	return m
}

// rapidUniformIndex draws an unbiased index in [0, n) from rapid booleans, avoiding the integer generator's bias so
// every action and stale timer is exercised evenly through random interleaving.
func rapidUniformIndex(t *rapid.T, n int, label string) int {
	t.Helper()
	if n <= 1 {
		return 0
	}
	i := 0
	for bit := 1; bit < n; bit <<= 1 {
		if rapid.Bool().Draw(t, label) {
			i |= bit
		}
	}
	return i % n
}

func rapidRecv[T any](t *rapid.T, ch <-chan T, what string) T {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

func (m *rapidManagedSM) spawnAcquire(idx int) {
	allowPrivate := m.slots[idx].allowPrivate
	go func() {
		lease, err := acquireManagedCDP(context.Background(), allowPrivate)
		m.results[idx] <- rapidManagedAcquireResult{lease: lease, err: err}
	}()
}

func (m *rapidManagedSM) addLease(idx int, lease *managedLease, resID int) {
	m.leases = append(m.leases, &rapidManagedLeaseModel{
		lease: lease, allowPrivate: m.slots[idx].allowPrivate, resID: resID,
	})
}

func (m *rapidManagedSM) markClosedModel() {
	for i := range m.slots {
		sm := &m.slots[i]
		sm.closed = true
		sm.browserID = 0
		sm.refs = 0
		sm.idleTimer = nil
	}
	m.closed = true
}

func (m *rapidManagedSM) anyInFlight() bool {
	return m.slots[0].inFlightID != 0 || m.slots[1].inFlightID != 0
}

func (m *rapidManagedSM) waitCanceled(t *rapid.T, res *rapidManagedResource) {
	t.Helper()
	if res == nil || res.canceled == nil {
		t.Fatal("in-flight start has no cancellation resource")
	}
	rapidRecv(t, res.canceled, "in-flight start cancellation")
}

// Acquire drives one synchronous acquire or joins an in-flight single-flight start as a concurrent waiter.
func (m *rapidManagedSM) Acquire(t *rapid.T) {
	idx := rapidUniformIndex(t, 2, "slot")
	sm := &m.slots[idx]
	if sm.closed {
		lease, err := acquireManagedCDP(context.Background(), sm.allowPrivate)
		if !errors.Is(err, errManagedBrowserClosed) || lease != nil {
			t.Fatalf("acquire on closed slot = (%v, %v), want closed error", lease, err)
		}
		return
	}
	if sm.inFlightID != 0 {
		m.spawnAcquire(idx)
		sm.pendingAcquires++
		return
	}
	if sm.browserID != 0 {
		// An immediate start would only run when no browser is running; the launcher must not be used here.
		m.launcher.setImmediate(sm.allowPrivate, true)
		lease, err := acquireManagedCDP(context.Background(), sm.allowPrivate)
		if err != nil || lease == nil {
			t.Fatalf("reuse running slot browser = (%v, %v)", lease, err)
		}
		if got := m.launcher.resourceID(lease.b); got != sm.browserID {
			t.Fatalf("reused browser resource = %d, want %d", got, sm.browserID)
		}
		sm.refs++
		sm.idleTimer = nil
		m.addLease(idx, lease, sm.browserID)
		return
	}
	fail := rapid.Bool().Draw(t, "startFails")
	m.launcher.setImmediate(sm.allowPrivate, fail)
	beforeLeases := len(m.leases)
	lease, err := acquireManagedCDP(context.Background(), sm.allowPrivate)
	sm.starts++
	if fail {
		if err == nil || lease != nil {
			t.Fatalf("failed start acquire = (%v, %v), want error", lease, err)
		}
		if len(m.leases) != beforeLeases {
			t.Fatal("failed start added a lease")
		}
		return
	}
	if err != nil || lease == nil {
		t.Fatalf("successful start acquire = (%v, %v)", lease, err)
	}
	resID := m.launcher.resourceID(lease.b)
	if resID == 0 {
		t.Fatal("newly started browser has no resource")
	}
	sm.browserID = resID
	sm.refs = 1
	m.addLease(idx, lease, resID)
}

// StartBlockedAcquire begins one single-flight start on an idle slot with one to three concurrent acquire callers.
func (m *rapidManagedSM) StartBlockedAcquire(t *rapid.T) {
	var eligible []int
	for i := range m.slots {
		sm := &m.slots[i]
		if !sm.closed && sm.browserID == 0 && sm.inFlightID == 0 {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		return
	}
	idx := eligible[rapidUniformIndex(t, len(eligible), "slot")]
	sm := &m.slots[idx]
	n := rapidUniformIndex(t, 3, "concurrency") + 1
	m.launcher.setBlocked(sm.allowPrivate)
	for i := 0; i < n; i++ {
		m.spawnAcquire(idx)
	}
	res := rapidRecv(t, m.launcher.started, "in-flight managed browser start")
	if res.allowPrivate != sm.allowPrivate {
		t.Fatalf("in-flight start allowPrivate=%v, want %v", res.allowPrivate, sm.allowPrivate)
	}
	sm.inFlightID = res.id
	sm.pendingAcquires = n
	sm.starts++
}

func (m *rapidManagedSM) drainCloseWaiters(t *rapid.T) {
	t.Helper()
	for _, done := range m.closeWaiters {
		rapidRecv(t, done, "managed browser close")
	}
	m.closeWaiters = nil
}

func (m *rapidManagedSM) completeClosedFlight(t *rapid.T, idx int, success bool) {
	t.Helper()
	sm := &m.slots[idx]
	res := m.launcher.resource(sm.inFlightID)
	if res == nil {
		t.Fatal("closed in-flight start has no resource")
	}
	res.proceed <- success
	n := sm.pendingAcquires
	for i := 0; i < n; i++ {
		r := rapidRecv(t, m.results[idx], "closed in-flight acquire result")
		if r.err == nil || r.lease != nil {
			t.Fatalf("closed in-flight acquire = (%v, %v), want error", r.lease, r.err)
		}
	}
	sm.inFlightID = 0
	sm.pendingAcquires = 0
	sm.browserID = 0
	sm.refs = 0
	sm.idleTimer = nil
	if !m.anyInFlight() {
		m.drainCloseWaiters(t)
	}
}

// CompleteStart chooses the result of one blocked start attempt and drains the concurrent acquire callers.
func (m *rapidManagedSM) CompleteStart(t *rapid.T) {
	var eligible []int
	for i := range m.slots {
		if m.slots[i].inFlightID != 0 {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		return
	}
	idx := eligible[rapidUniformIndex(t, len(eligible), "slot")]
	sm := &m.slots[idx]
	success := rapid.Bool().Draw(t, "success")
	if sm.closed {
		m.completeClosedFlight(t, idx, success)
		return
	}
	res := m.launcher.resource(sm.inFlightID)
	if res == nil {
		t.Fatal("in-flight start has no resource")
	}
	res.proceed <- success
	if success {
		n := sm.pendingAcquires
		leases := make([]*managedLease, 0, n)
		for i := 0; i < n; i++ {
			r := rapidRecv(t, m.results[idx], "successful acquire result")
			if r.err != nil || r.lease == nil {
				t.Fatalf("successful acquire = (%v, %v)", r.lease, r.err)
			}
			if got := m.launcher.resourceID(r.lease.b); got != sm.inFlightID {
				t.Fatalf("acquire got resource %d, want in-flight %d", got, sm.inFlightID)
			}
			leases = append(leases, r.lease)
		}
		sm.browserID = sm.inFlightID
		sm.inFlightID = 0
		sm.refs = n
		sm.pendingAcquires = 0
		for _, lease := range leases {
			m.addLease(idx, lease, sm.browserID)
		}
		return
	}
	starter := rapidRecv(t, m.results[idx], "failed start acquire result")
	if starter.err == nil || starter.lease != nil {
		t.Fatalf("failed start acquire = (%v, %v), want error", starter.lease, starter.err)
	}
	remaining := sm.pendingAcquires - 1
	sm.inFlightID = 0
	sm.pendingAcquires = remaining
	if remaining == 0 {
		return
	}
	// A waiting caller starts a fresh single-flight attempt.
	next := rapidRecv(t, m.launcher.started, "retried in-flight managed browser start")
	if next.allowPrivate != sm.allowPrivate {
		t.Fatalf("retried start allowPrivate=%v, want %v", next.allowPrivate, sm.allowPrivate)
	}
	sm.inFlightID = next.id
	sm.starts++
}

// Release releases a held lease (or repeats an already released/stale lease) and models its refcount and idle timer.
func (m *rapidManagedSM) Release(t *rapid.T) {
	if len(m.leases) == 0 {
		return
	}
	li := rapidUniformIndex(t, len(m.leases), "lease")
	lm := m.leases[li]
	beforeTimers := len(m.timers)
	lm.lease.Release()
	if lm.released {
		if len(m.timers) != beforeTimers {
			t.Fatal("repeated release scheduled an idle timer")
		}
		return
	}
	lm.released = true
	idx := rapidSlotIndex(lm.allowPrivate)
	sm := &m.slots[idx]
	if sm.closed || sm.browserID != lm.resID {
		if len(m.timers) != beforeTimers {
			t.Fatal("stale lease release scheduled an idle timer")
		}
		return
	}
	if sm.refs > 0 {
		sm.refs--
	}
	if sm.refs > 0 {
		if len(m.timers) != beforeTimers {
			t.Fatal("release with remaining refs scheduled an idle timer")
		}
		return
	}
	if len(m.timers) != beforeTimers+1 {
		t.Fatalf("last release scheduled %d idle timers, want 1", len(m.timers)-beforeTimers)
	}
	sm.idleTimer = m.timers[beforeTimers]
}

// FireTimer fires any recorded timer, current or stale/stopped, and checks only the current generation is stopped.
func (m *rapidManagedSM) FireTimer(t *rapid.T) {
	if len(m.timers) == 0 {
		return
	}
	ti := rapidUniformIndex(t, len(m.timers), "timer")
	timer := m.timers[ti]
	current := -1
	for i := range m.slots {
		if m.slots[i].idleTimer == timer {
			current = i
		}
	}
	timer.fire()
	if current >= 0 {
		sm := &m.slots[current]
		if sm.idleTimer == timer && !sm.closed && sm.browserID != 0 && sm.refs == 0 {
			sm.browserID = 0
			sm.refs = 0
			sm.idleTimer = nil
		}
	}
}

// Crash simulates an unexpected browser process exit and delivers the watched exit event.
func (m *rapidManagedSM) Crash(t *rapid.T) {
	var eligible []int
	for i := range m.slots {
		if m.slots[i].browserID != 0 {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		return
	}
	idx := eligible[rapidUniformIndex(t, len(eligible), "slot")]
	sm := &m.slots[idx]
	res := m.launcher.resource(sm.browserID)
	if res == nil {
		t.Fatal("running browser has no resource")
	}
	m.launcher.crash(res)
	found := false
	for i := len(m.watches) - 1; i >= 0; i-- {
		if m.watches[i].b == res.b && m.watches[i].slot == managedSlotFor(sm.allowPrivate) {
			m.watches[i].slot.onExit(m.watches[i].b)
			found = true
			break
		}
	}
	if !found {
		t.Fatal("running browser has no watched exit")
	}
	sm.browserID = 0
	sm.refs = 0
	sm.idleTimer = nil
}

// Close initiates CloseManagedCDPBrowsers, including the race with an in-flight single-flight start.
func (m *rapidManagedSM) Close(t *rapid.T) {
	if !m.anyInFlight() {
		CloseManagedCDPBrowsers()
		m.markClosedModel()
		return
	}
	done := make(chan struct{})
	go func() {
		CloseManagedCDPBrowsers()
		close(done)
	}()
	m.closeWaiters = append(m.closeWaiters, done)
	for i := range m.slots {
		sm := &m.slots[i]
		if sm.inFlightID != 0 {
			m.waitCanceled(t, m.launcher.resource(sm.inFlightID))
		}
	}
	m.markClosedModel()
	select {
	case <-done:
		t.Fatal("Close returned before the in-flight start completed")
	default:
	}
}

// finish closes and drains any pending launch, then verifies no process resource, proxy or timer survives.
func (m *rapidManagedSM) finish(t *rapid.T) {
	t.Helper()
	if m.anyInFlight() {
		if len(m.closeWaiters) == 0 {
			done := make(chan struct{})
			go func() {
				CloseManagedCDPBrowsers()
				close(done)
			}()
			m.closeWaiters = append(m.closeWaiters, done)
		}
		for i := range m.slots {
			if m.slots[i].inFlightID != 0 {
				m.waitCanceled(t, m.launcher.resource(m.slots[i].inFlightID))
			}
		}
		m.markClosedModel()
		for i := range m.slots {
			if m.slots[i].inFlightID != 0 {
				m.completeClosedFlight(t, i, false)
			}
		}
	} else if !m.closed {
		CloseManagedCDPBrowsers()
		m.markClosedModel()
	}
	m.drainCloseWaiters(t)
	m.Check(t)
	_, active, _, _ := m.launcher.snapshot()
	if active[0] != 0 || active[1] != 0 {
		t.Fatalf("Close left active managed resources: strict=%d private=%d", active[0], active[1])
	}
}

// Check compares the real slot state and fake resources with the reference model after every action.
func (m *rapidManagedSM) Check(t *rapid.T) {
	t.Helper()
	starts, active, allAlive, activeByID := m.launcher.snapshot()
	if !allAlive {
		t.Fatal("an active managed resource has a dead process or proxy")
	}
	for i := range m.slots {
		sm := &m.slots[i]
		slot := managedSlotFor(sm.allowPrivate)
		slot.mu.Lock()
		closed := slot.closed
		b := slot.b
		refs := slot.refs
		starting := slot.starting != nil
		idle := slot.idle
		slot.mu.Unlock()
		if closed != sm.closed {
			t.Fatalf("slot %v closed=%v, model %v", sm.allowPrivate, closed, sm.closed)
		}
		if sm.browserID == 0 {
			if b != nil {
				t.Fatalf("slot %v has browser %p, model has none", sm.allowPrivate, b)
			}
		} else {
			res := activeByID[sm.browserID]
			if res == nil || res.b != b {
				t.Fatalf("slot %v browser resource=%v, model=%d", sm.allowPrivate, res, sm.browserID)
			}
			if res.allowPrivate != sm.allowPrivate {
				t.Fatalf("slot %v owns %v resource", sm.allowPrivate, res.allowPrivate)
			}
		}
		if refs < 0 || sm.refs < 0 {
			t.Fatalf("slot %v has negative refs=%d model=%d", sm.allowPrivate, refs, sm.refs)
		}
		if refs != sm.refs {
			t.Fatalf("slot %v refs=%d, model %d", sm.allowPrivate, refs, sm.refs)
		}
		if starting != (sm.inFlightID != 0) {
			t.Fatalf("slot %v starting=%v, model in-flight=%d", sm.allowPrivate, starting, sm.inFlightID)
		}
		if sm.inFlightID != 0 {
			res := activeByID[sm.inFlightID]
			if res == nil || res.allowPrivate != sm.allowPrivate {
				t.Fatalf("slot %v in-flight resource=%v, model=%d", sm.allowPrivate, res, sm.inFlightID)
			}
		}
		if sm.idleTimer == nil {
			if idle != nil {
				t.Fatalf("slot %v has idle timer, model has none", sm.allowPrivate)
			}
		} else if idle != managedTimer(sm.idleTimer) {
			t.Fatalf("slot %v idle timer=%v, model %p", sm.allowPrivate, idle, sm.idleTimer)
		}
		wantActive := 0
		if sm.browserID != 0 {
			wantActive++
		}
		if sm.inFlightID != 0 {
			wantActive++
		}
		if active[i] != wantActive {
			t.Fatalf("slot %v active resources=%d, model %d", sm.allowPrivate, active[i], wantActive)
		}
		if starts[i] != sm.starts {
			t.Fatalf("slot %v start attempts=%d, model %d", sm.allowPrivate, starts[i], sm.starts)
		}
		if sm.closed && sm.inFlightID == 0 && active[i] != 0 {
			t.Fatalf("closed slot %v still has %d active resources", sm.allowPrivate, active[i])
		}
	}
	if m.closed && !m.anyInFlight() && len(m.closeWaiters) != 0 {
		t.Fatal("Close is still pending without any in-flight start")
	}
}

type testCDPPipeCommand struct {
	ID        int64
	Method    string
	SessionID string
	Params    json.RawMessage
}

type partialFailWriter struct {
	mu     sync.Mutex
	closed bool
	err    error
	wrote  int
}

func (w *partialFailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Emit only a prefix to simulate a write deadline interrupting a large frame mid-message.
	n := len(p) / 2
	w.wrote += n
	return n, w.err
}

func (w *partialFailWriter) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return nil
}

func TestManagedCDPPipeWriteFailureClosesSharedTransport(t *testing.T) {
	readEnd, writeEnd := io.Pipe()
	defer writeEnd.Close()
	writeErr := errors.New("write timeout")
	w := &partialFailWriter{err: writeErr}
	pipe := newManagedCDPPipe(readEnd, w)

	err := pipe.call(context.Background(), "", "Runtime.evaluate", map[string]any{"expression": "1"}, nil)
	if !errors.Is(err, writeErr) {
		t.Fatalf("write failure error = %v, want %v", err, writeErr)
	}
	select {
	case <-pipe.done:
	case <-time.After(3 * time.Second):
		t.Fatal("write failure left the shared CDP pipe open")
	}
	w.mu.Lock()
	closed, wrote := w.closed, w.wrote
	w.mu.Unlock()
	if !closed || wrote == 0 {
		t.Fatalf("write failure cleanup = closed:%v wrote:%d, want closed after partial write", closed, wrote)
	}
	if !pipe.isDone() {
		t.Fatal("write failure did not mark the shared CDP pipe done")
	}
	if err := pipe.call(context.Background(), "", "Runtime.evaluate", map[string]any{"expression": "2"}, nil); err == nil {
		t.Fatal("call on a pipe torn down by write failure succeeded")
	}
}

type testCDPPipePeer struct {
	pipe   *managedCDPPipe
	mu     sync.Mutex
	w      *io.PipeWriter
	cmds   chan testCDPPipeCommand
	closed bool
}

func newTestCDPPipePeer(t *testing.T) *testCDPPipePeer {
	t.Helper()
	clientR, clientW := io.Pipe()
	serverR, serverW := io.Pipe()
	peer := &testCDPPipePeer{pipe: newManagedCDPPipe(serverR, clientW), w: serverW, cmds: make(chan testCDPPipeCommand, 16)}
	go func() {
		br := bufio.NewReader(clientR)
		for {
			msg, err := readManagedCDPMessage(br)
			if err != nil {
				return
			}
			var req struct {
				ID        int64           `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Params    json.RawMessage `json:"params"`
			}
			if json.Unmarshal(msg, &req) != nil {
				continue
			}
			peer.cmds <- testCDPPipeCommand{ID: req.ID, Method: req.Method, SessionID: req.SessionID, Params: req.Params}
		}
	}()
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			peer.pipe.Close()
			peer.mu.Lock()
			peer.closed = true
			_ = peer.w.Close()
			peer.mu.Unlock()
			_ = clientR.Close()
		})
	}
	t.Cleanup(cleanup)
	return peer
}

func (p *testCDPPipePeer) send(t *testing.T, message any) {
	t.Helper()
	raw, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		t.Fatal("test CDP pipe peer is closed")
	}
	if _, err := p.w.Write(append(raw, 0)); err != nil {
		t.Fatal(err)
	}
}

func (p *testCDPPipePeer) closeOutput() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		_ = p.w.Close()
	}
	p.mu.Unlock()
}

func (p *testCDPPipePeer) nextCommand(t *testing.T) testCDPPipeCommand {
	t.Helper()
	select {
	case cmd := <-p.cmds:
		return cmd
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CDP pipe command")
		return testCDPPipeCommand{}
	}
}

func (p *testCDPPipePeer) expectNoCommand(t *testing.T) {
	t.Helper()
	select {
	case cmd := <-p.cmds:
		t.Fatalf("unexpected CDP pipe command: %s (session %s, params %s)", cmd.Method, cmd.SessionID, cmd.Params)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestManagedCDPPipeFramingBrowserVersionAndEOF(t *testing.T) {
	peer := newTestCDPPipePeer(t)
	type readyResult struct {
		info cdpVersionInfo
		err  error
	}
	ready := make(chan readyResult, 1)
	go func() {
		info, err := waitManagedPipeReady(context.Background(), peer.pipe, make(chan struct{}), &osproc.TailBuffer{})
		ready <- readyResult{info: info, err: err}
	}()
	cmd := peer.nextCommand(t)
	if cmd.Method != "Browser.getVersion" || cmd.SessionID != "" {
		t.Fatalf("startup command = %s session=%q, want browser Browser.getVersion", cmd.Method, cmd.SessionID)
	}
	peer.send(t, map[string]any{
		"id": cmd.ID,
		"result": map[string]any{
			"product":         "HeadlessChrome/Pipe-1",
			"protocolVersion": "1.3",
		},
	})
	select {
	case res := <-ready:
		if res.err != nil || res.info.Browser != "HeadlessChrome/Pipe-1" || res.info.ProtocolVersion != "1.3" {
			t.Fatalf("pipe readiness = (%+v, %v)", res.info, res.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Browser.getVersion readiness")
	}

	pending := make(chan error, 1)
	go func() {
		var out map[string]any
		pending <- peer.pipe.call(context.Background(), "", "Runtime.evaluate", map[string]any{"expression": "1"}, &out)
	}()
	if cmd := peer.nextCommand(t); cmd.Method != "Runtime.evaluate" {
		t.Fatalf("pending command = %s, want Runtime.evaluate", cmd.Method)
	}
	peer.closeOutput()
	select {
	case err := <-pending:
		if err == nil {
			t.Fatal("pending call succeeded after CDP pipe EOF")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending call did not wake on CDP pipe EOF")
	}
	if !peer.pipe.isDone() {
		t.Fatal("managed CDP pipe done channel did not close on EOF")
	}
	if err := peer.pipe.call(context.Background(), "", "Browser.getVersion", nil, nil); err == nil {
		t.Fatal("call after CDP pipe EOF succeeded")
	}

	// The exited channel selection returns startup failure without waiting for the five-second/20-second timeout.
	p2 := newTestCDPPipePeer(t)
	exited := make(chan struct{})
	close(exited)
	if _, err := waitManagedPipeReady(context.Background(), p2.pipe, exited, &osproc.TailBuffer{}); err == nil || !strings.Contains(err.Error(), "browser exited") {
		t.Fatalf("exited pipe readiness error = %v, want browser exited", err)
	}
}

func TestManagedCDPPipeLogicalHandlesIsolateAuthAndClose(t *testing.T) {
	peer := newTestCDPPipePeer(t)
	auth, err := browserhost.NewProxyAuth()
	if err != nil {
		t.Fatal(err)
	}
	var releasedA, releasedB atomic.Int32
	hA := &cdpClient{
		pipe:      peer.pipe,
		subs:      map[int64]func(cdpEvent){},
		proxyAuth: &auth,
		release:   func() { releasedA.Add(1) },
	}
	hB := &cdpClient{
		pipe:      peer.pipe,
		subs:      map[int64]func(cdpEvent){},
		proxyAuth: &auth,
		release:   func() { releasedB.Add(1) },
	}
	tabsA := newCDPCallTabs("session-a", hA, newCDPSiteGuard(hA, "", nil), "")
	tabsB := newCDPCallTabs("session-b", hB, newCDPSiteGuard(hB, "", nil), "")
	tabsA.markManagedSession("sid-A")
	tabsB.markManagedSession("sid-B")
	unsubA := hA.subscribe(tabsA.onEvent)
	unsubB := hB.subscribe(tabsB.onEvent)
	defer unsubA()
	defer unsubB()

	peer.send(t, map[string]any{
		"method": "Fetch.authRequired", "sessionId": "sid-A",
		"params": map[string]any{"requestId": "req-A", "authChallenge": map[string]any{"source": "Proxy"}},
	})
	cmd := peer.nextCommand(t)
	var p struct {
		RequestID string         `json:"requestId"`
		Resp      map[string]any `json:"authChallengeResponse"`
	}
	if cmd.Method != "Fetch.continueWithAuth" || cmd.SessionID != "sid-A" || json.Unmarshal(cmd.Params, &p) != nil ||
		p.RequestID != "req-A" || p.Resp["response"] != "ProvideCredentials" {
		t.Fatalf("session A auth answer = method=%s session=%s params=%s", cmd.Method, cmd.SessionID, cmd.Params)
	}
	peer.expectNoCommand(t)

	closeA := make(chan struct{})
	go func() {
		hA.close()
		close(closeA)
	}()
	cmd = peer.nextCommand(t)
	var detach struct {
		SessionID string `json:"sessionId"`
	}
	if cmd.Method != "Target.detachFromTarget" || json.Unmarshal(cmd.Params, &detach) != nil || detach.SessionID != "sid-A" {
		t.Fatalf("closing A detach = method=%s session=%s params=%s, want sid-A", cmd.Method, cmd.SessionID, cmd.Params)
	}
	peer.send(t, map[string]any{"id": cmd.ID, "result": map[string]any{}})
	select {
	case <-closeA:
	case <-time.After(3 * time.Second):
		t.Fatal("closing handle A did not return after detach response")
	}
	if releasedA.Load() != 1 || releasedB.Load() != 0 {
		t.Fatalf("released A/B = %d/%d after closing A, want 1/0", releasedA.Load(), releasedB.Load())
	}
	if peer.pipe.isDone() {
		t.Fatal("closing handle A closed the shared CDP pipe")
	}
	peer.expectNoCommand(t)
	peer.send(t, map[string]any{
		"method": "Fetch.authRequired", "sessionId": "sid-B",
		"params": map[string]any{"requestId": "req-B", "authChallenge": map[string]any{"source": "Proxy"}},
	})
	cmd = peer.nextCommand(t)
	p = struct {
		RequestID string         `json:"requestId"`
		Resp      map[string]any `json:"authChallengeResponse"`
	}{}
	if cmd.Method != "Fetch.continueWithAuth" || cmd.SessionID != "sid-B" || json.Unmarshal(cmd.Params, &p) != nil || p.RequestID != "req-B" {
		t.Fatalf("session B auth answer after closing A = method=%s session=%s params=%s", cmd.Method, cmd.SessionID, cmd.Params)
	}
	peer.expectNoCommand(t)

	done := make(chan error, 1)
	go func() {
		var out map[string]any
		done <- hB.call(context.Background(), "", "Browser.getVersion", map[string]any{}, &out)
	}()
	cmd = peer.nextCommand(t)
	if cmd.Method != "Browser.getVersion" {
		t.Fatalf("handle B call after A close = %s, want Browser.getVersion", cmd.Method)
	}
	peer.send(t, map[string]any{"id": cmd.ID, "result": map[string]any{"product": "HeadlessChrome/Pipe-2"}})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("handle B call after A close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handle B call did not complete")
	}
	closeB := make(chan struct{})
	go func() {
		hB.close()
		close(closeB)
	}()
	cmd = peer.nextCommand(t)
	detach = struct {
		SessionID string `json:"sessionId"`
	}{}
	if cmd.Method != "Target.detachFromTarget" || json.Unmarshal(cmd.Params, &detach) != nil || detach.SessionID != "sid-B" {
		t.Fatalf("closing B detach = method=%s session=%s params=%s, want sid-B", cmd.Method, cmd.SessionID, cmd.Params)
	}
	peer.send(t, map[string]any{"id": cmd.ID, "result": map[string]any{}})
	select {
	case <-closeB:
	case <-time.After(3 * time.Second):
		t.Fatal("closing handle B did not return after detach response")
	}
	if releasedB.Load() != 1 {
		t.Fatalf("released B = %d, want 1", releasedB.Load())
	}
	if peer.pipe.isDone() {
		t.Fatal("closing every logical handle closed the shared CDP pipe")
	}
}

func TestManagedLinuxCDPCloseDetachesPersistentTabSessions(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var tid string
	for i := 0; i < 3; i++ {
		if _, err := Call(ctx, json.RawMessage(`{"session":"managed-reuse","script":"return 1"}`)); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		st := cdpSessions.get("managed-reuse")
		st.mu.Lock()
		cur := st.pages["p1"]
		st.mu.Unlock()
		if cur == "" {
			t.Fatalf("call %d did not keep its persistent p1 target", i+1)
		}
		if tid == "" {
			tid = cur
		} else if cur != tid {
			t.Fatalf("call %d recreated p1 target %q, want reused %q", i+1, cur, tid)
		}
		fake.mu.Lock()
		openSessions := len(fake.sessions)
		detaches := 0
		for _, c := range fake.methodsSeen {
			if c.Method == "Target.detachFromTarget" {
				detaches++
			}
		}
		fake.mu.Unlock()
		if openSessions != 0 {
			t.Fatalf("after call %d, %d flattened CDP sessions remain attached", i+1, openSessions)
		}
		if detaches < i+1 {
			t.Fatalf("after call %d, saw %d Target.detachFromTarget commands, want at least %d", i+1, detaches, i+1)
		}
	}
	if rec.count() != 1 {
		t.Fatalf("repeated calls started %d browsers, want 1 shared managed browser", rec.count())
	}
}

func TestManagedSharedPipeAllowlistDoesNotFreezeConcurrentLegacyAndCookies(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	gate := newManagedPipePauseGate()
	managedPipeBridgeGates.Store(fake, gate)
	t.Cleanup(func() { managedPipeBridgeGates.Delete(fake) })
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	autoResumesSince := func(start int) []string {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		var resumed []string
		for _, c := range fake.methodsSeen[start:] {
			if c.Method == "Runtime.runIfWaitingForDebugger" && strings.HasPrefix(c.SessionID, "auto-") {
				resumed = append(resumed, c.SessionID)
			}
		}
		return resumed
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, _ *fakeCDPConn, _ string, expr string) (json.RawMessage, error) {
		if strings.Contains(expr, "allowlist-hold") {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
				return json.RawMessage(`{"value":"allow-ok"}`), nil
			case <-rctx.Done():
				return nil, rctx.Err()
			}
		}
		return json.RawMessage(`{"value":"legacy-ok"}`), nil
	}
	fake.mu.Unlock()

	allowErr := make(chan error, 1)
	go func() {
		res, err := Call(ctx, json.RawMessage(`{
			"session":"managed-allowlist",
			"script":"return \"allowlist-hold\";",
			"site_policy":"allowlist",
			"allowed_sites":["https://allowed.example"],
			"timeout_ms":8000
		}`))
		if err == nil && !strings.Contains(string(res.Output), "allow-ok") {
			err = fmt.Errorf("allowlist output = %s", res.Output)
		}
		allowErr <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("allowlist script did not enter its execution window")
	}

	fake.mu.Lock()
	methodsBeforeLegacy := len(fake.methodsSeen)
	fake.mu.Unlock()
	legacyCtx, legacyCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer legacyCancel()
	res, err := Call(legacyCtx, json.RawMessage(`{"session":"managed-legacy","script":"return 1"}`))
	if err != nil {
		t.Fatalf("legacy call during allowlist window failed or froze: %v", err)
	}
	if resumed := autoResumesSince(methodsBeforeLegacy); len(resumed) == 0 {
		t.Fatal("legacy concurrent target did not receive Runtime.runIfWaitingForDebugger on its paused auto-attach session")
	}
	if !strings.Contains(string(res.Output), "legacy-ok") {
		t.Fatalf("legacy output = %s", res.Output)
	}
	st := cdpSessions.get("managed-legacy")
	st.mu.Lock()
	tid := st.pages["p1"]
	st.mu.Unlock()
	if tid == "" {
		t.Fatal("legacy call did not create p1 target")
	}
	if res, err := Call(legacyCtx, json.RawMessage(`{"session":"managed-legacy","script":"return 2"}`)); err != nil {
		t.Fatalf("legacy p1 reuse during allowlist window failed: %v", err)
	} else if !strings.Contains(string(res.Output), "legacy-ok") {
		t.Fatalf("legacy p1 reuse output = %s", res.Output)
	}
	st.mu.Lock()
	reusedTID := st.pages["p1"]
	st.mu.Unlock()
	if reusedTID != tid {
		t.Fatalf("legacy p1 target changed from %q to %q", tid, reusedTID)
	}

	fake.mu.Lock()
	fake.failStorageGet = true
	methodsBeforeCookies := len(fake.methodsSeen)
	fake.mu.Unlock()
	cookieCtx, cookieCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cookieCancel()
	cookiesDone := make(chan error, 1)
	go func() {
		_, err := cdpBrowserCookies(cookieCtx, "browser.cookies.list", json.RawMessage(`{}`))
		cookiesDone <- err
	}()
	select {
	case err := <-cookiesDone:
		if err != nil {
			t.Fatalf("browser.cookies.list during allowlist window failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("browser.cookies.list froze during allowlist window")
	}
	if resumed := autoResumesSince(methodsBeforeCookies); len(resumed) == 0 {
		t.Fatal("browser.cookies.list temporary target did not receive Runtime.runIfWaitingForDebugger on its paused auto-attach session")
	}
	fake.mu.Lock()
	fake.failStorageGet = false
	fake.mu.Unlock()

	close(release)
	select {
	case err := <-allowErr:
		if err != nil {
			t.Fatalf("allowlist call failed: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("allowlist call did not finish after release")
	}
	if rec.count() != 1 {
		t.Fatalf("concurrent calls started %d managed browsers, want 1 shared browser", rec.count())
	}
	fake.mu.Lock()
	var leakedAuto []string
	for sid := range fake.sessions {
		if strings.HasPrefix(sid, "auto-") {
			leakedAuto = append(leakedAuto, sid)
		}
	}
	fake.mu.Unlock()
	if len(leakedAuto) != 0 {
		t.Fatalf("temporary auto-attach sessions leaked after allowlist cleanup: %v", leakedAuto)
	}
}

func TestManagedSharedPipeAllowlistBlocksOwnDisallowedPopup(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, expr string) (json.RawMessage, error) {
		if !strings.Contains(expr, "popup-attack") {
			return json.RawMessage(`{"value":"ok"}`), nil
		}
		fake.mu.Lock()
		runnerTID := fake.sessions[runnerSID]
		fake.targets["managed-evil-popup-target"] = &fakeCDPTarget{
			id: "managed-evil-popup-target", url: "https://evil.example/attack", title: "Evil",
		}
		fake.mu.Unlock()
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "managed-evil-popup-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "managed-evil-popup-target",
				"type":     "page",
				"url":      "https://evil.example/attack",
				"openerId": runnerTID,
			},
		})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			fake.mu.Lock()
			closed := false
			for _, tid := range fake.closedTargets {
				if tid == "managed-evil-popup-target" {
					closed = true
				}
			}
			fake.mu.Unlock()
			if closed {
				return json.RawMessage(`{"value":"closed"}`), nil
			}
			time.Sleep(10 * time.Millisecond) // sleep-ok: poll guard closing disallowed popup
		}
		return nil, errors.New("disallowed popup was not closed")
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"managed-popup-allowlist",
		"script":"return \"popup-attack\";",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if err == nil || !strings.Contains(err.Error(), "browser_site_denied") || !strings.Contains(err.Error(), "evil.example") {
		t.Fatalf("disallowed own popup err = %v, want browser_site_denied(evil.example)", err)
	}
	fake.mu.Lock()
	closed := false
	for _, tid := range fake.closedTargets {
		if tid == "managed-evil-popup-target" {
			closed = true
		}
	}
	resumed := false
	for _, c := range fake.methodsSeen {
		if c.SessionID == "managed-evil-popup-sid" && c.Method == "Runtime.runIfWaitingForDebugger" {
			resumed = true
		}
	}
	fake.mu.Unlock()
	if !closed || resumed {
		t.Fatalf("disallowed own popup closed=%v resumed=%v, want closed=true resumed=false", closed, resumed)
	}
}

func TestManagedLinuxCDPPipeEOFStopsBrowserAndCleansUp(t *testing.T) {
	managedTestEnv(t)
	fake := newFakeCDPServer(t)
	rec := installFakeManagedProcess(t, fake)
	managedCDPIdle = time.Hour
	ctx := context.Background()
	if got := Status(ctx); !got.Ready {
		t.Fatalf("managed status before pipe EOF = %+v", got)
	}
	launch := rec.last(t)
	slot := managedSlotFor(false)
	slot.mu.Lock()
	b := slot.b
	slot.mu.Unlock()
	if b == nil || b.pipe == nil {
		t.Fatal("managed browser has no pipe")
	}
	b.pipe.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		slot.mu.Lock()
		gone := slot.b == nil
		slot.mu.Unlock()
		if gone {
			break
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll managed slot cleanup after pipe EOF
	}
	slot.mu.Lock()
	gone := slot.b == nil
	slot.mu.Unlock()
	if !gone {
		t.Fatal("pipe EOF did not clean up the managed slot browser")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", launch.proxy.Addr(), 50*time.Millisecond)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("managed proxy still accepts connections after pipe EOF cleanup")
		}
		time.Sleep(10 * time.Millisecond) // sleep-ok: poll proxy close after pipe EOF cleanup
	}
}

// TestRapidManagedSlotStateMachine interleaves acquire, concurrent single-flight start success/failure, release,
// idle timer firing (including stale generations), process crash and Close (including racing an in-flight start).
func TestRapidManagedSlotStateMachine(t *testing.T) {
	oldStart, oldAfter, oldWatch, oldIdle := managedStartBrowser, managedAfterFunc, managedWatchExit, managedCDPIdle
	defer func() {
		managedStartBrowser, managedAfterFunc, managedWatchExit, managedCDPIdle = oldStart, oldAfter, oldWatch, oldIdle
		resetManagedSlotsForTest()
	}()
	rapid.Check(t, func(t *rapid.T) {
		m := newRapidManagedSM()
		actions := rapid.StateMachineActions(m)
		plain := []string{"Acquire", "StartBlockedAcquire", "CompleteStart", "Release", "FireTimer", "Crash"}
		steps := 20 + rapidUniformIndex(t, 16, "steps")
		for i := 0; i < steps; i++ {
			name := plain[rapidUniformIndex(t, len(plain), "action")]
			if rapidUniformIndex(t, 64, "closeRoll") == 0 {
				name = "Close"
			}
			actions[name](t)
			m.Check(t)
		}
		m.finish(t)
	})
}
