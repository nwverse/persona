package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// fakeHelperSource is a devices list with a release site behind it (devices.Devices.HelperDownload), counting the
// lookups the hub makes.
type fakeHelperSource struct {
	Devices
	file  update.File
	err   error
	asked atomic.Int32
}

func (f *fakeHelperSource) HelperDownload(context.Context, string, string, string) ([]string, update.File, error) {
	f.asked.Add(1)
	if f.err != nil {
		return nil, update.File{}, f.err
	}
	return []string{"https://dl.example/persona-screen-windows-amd64.exe.gz"}, f.file, nil
}

// fakeHelperViews is the same with the computers it lists (machinesNow reads them).
type fakeHelperViews struct {
	*fakeHelperSource
	mu    sync.Mutex
	views []devices.View
}

func (f *fakeHelperViews) Views() []devices.View {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]devices.View(nil), f.views...)
}

func (f *fakeHelperViews) set(id string, online bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views = []devices.View{{
		Summary: devices.Summary{ID: id, Name: id, Online: online, Reachable: online},
		Info:    proto.NodeInfo{OS: "windows", Arch: "amd64"},
	}}
}

// helperNode is a computer whose node answers desktop.status with *answer (an unknown method while it is nil, as a
// node from before desktop.status) and screen.helper_install with installErr (or a version), counting the installs.
func helperNode(t *testing.T, h *Manager, id, goos string, answer *proto.Desktop, installErr error) (*Machine, func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	var mu sync.Mutex
	installs := 0
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "desktop.status":
			if answer == nil {
				return nil, &rpc.Error{Message: "unknown method " + method}
			}
			return *answer, nil
		case "screen.helper_install":
			installs++
			if installErr != nil {
				return nil, installErr
			}
			return map[string]any{"version": "0.1.0", "sha256": "abc"}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online, m.info = hubSide, true, proto.NodeInfo{OS: goos, Arch: "amd64"}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	return m, func() int { mu.Lock(); defer mu.Unlock(); return installs }
}

// helperDesktop is a desktop.status answer that advertises the video channel with helper installed (nil: none).
func helperDesktop(helper *proto.ScreenVideoHelper) *proto.Desktop {
	return &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1, Helper: helper}}
}

func currentHelperFile() update.File {
	return update.File{Name: "persona-screen-windows-amd64.exe.gz", Size: 10, SHA256: "gz-sha", BinarySHA256: "abc"}
}

func waitHelperState(t *testing.T, m *Machine, want string) screenHelperView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if v := m.screenHelperView(); v.State == want {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("state = %+v, want %s", m.screenHelperView(), want)
	return screenHelperView{}
}

func TestHubInstallsTheHelperWhenTheNodeHasNone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w1", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 1 {
		t.Fatalf("installs = %d, want 1", installs())
	}
}

func TestHubSkipsACurrentHelper(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
	m, installs := helperNode(t, h, "w2", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// A reported hub helper whose hash is not the release's is upgraded: one install.
func TestHubUpgradesAHelperWithAnotherHash(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "an-older-build", Managed: "hub"})
	m, installs := helperNode(t, h, "w2b", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "installed")
	if installs() != 1 {
		t.Fatalf("installs = %d, want 1", installs())
	}
}

func TestHubLeavesAnExternalHelperAlone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "9.9.9", SHA256: "zzz", Managed: "external"})
	m, installs := helperNode(t, h, "w3", "windows", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "external"); v.Version != "9.9.9" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubRecordsNoBuildAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{err: devices.ErrNoHelper}
	m, installs := helperNode(t, h, "w4", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "unavailable"); v.Error == "" {
		t.Fatalf("view = %+v, want the reason", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// "Unavailable" is backed off like a failure: the release is not looked up again on the next refresh.
func TestHubBacksOffAfterNoBuild(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{err: devices.ErrNoHelper}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w4b", "windows", helperDesktop(nil), nil)

	for i := 0; i < 4; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "unavailable")
	}
	if src.asked.Load() != 1 {
		t.Fatalf("release lookups = %d, want 1 (the backoff must hold them)", src.asked.Load())
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

// A hub with no release source says so, and never stays at "installing".
func TestHubRecordsNoReleaseSourceAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	m, installs := helperNode(t, h, "w4c", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "unavailable"); v.Error == "" {
		t.Fatalf("view = %+v, want the reason", v)
	}
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubBacksOffAfterAFailure(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w5", "windows", helperDesktop(nil), &rpc.Error{Code: "download_failed", Message: "boom"})

	for i := 0; i < 5; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "failed")
	}
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (the backoff must hold the retries)", got)
	}
}

// A node that does not know screen.helper_install is unavailable, not a failure: the hub must not retry it three times.
func TestHubRecordsAnOldNodeAsUnavailable(t *testing.T) {
	for _, installErr := range []*rpc.Error{
		{Code: "unknown_method", Message: "unknown method screen.helper_install"},
		{Message: "unknown method screen.helper_install"},
	} {
		h := newTestManager(t)
		h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
		m, installs := helperNode(t, h, "w5b", "windows", helperDesktop(nil), installErr)

		for i := 0; i < 3; i++ {
			h.refreshDesktop(context.Background(), m)
			waitHelperState(t, m, "unavailable")
		}
		if v := m.screenHelperView(); v.Error == "" {
			t.Fatalf("%+v: view = %+v, want the reason", installErr, v)
		}
		if got := installs(); got != 1 {
			t.Fatalf("%+v: installs = %d, want 1", installErr, got)
		}
	}
}

// After the retries were given up, a refresh does nothing until the node reconnects or the user asks again.
func TestHubRetriesAfterAReconnect(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w5c", "windows", helperDesktop(nil), &rpc.Error{Code: "download_failed", Message: "boom"})

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "failed")
	m.mu.Lock()
	m.screenHelper.Attempts, m.screenHelper.NextTry = screenHelperGiveUp, time.Now().Add(time.Hour)
	m.mu.Unlock()
	h.refreshDesktop(context.Background(), m)
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (the give-up must hold)", got)
	}

	m.screenHelperReconnected()
	if v := m.screenHelperView(); v.State != "" || v.Error != "" {
		t.Fatalf("after the reconnect: view = %+v, want it cleared", v)
	}
	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "failed")
	if got := installs(); got != 2 {
		t.Fatalf("installs = %d, want 2 (the reconnect must retry)", got)
	}
}

// machinesNow clears the retry state when a computer comes back online, and only that.
func TestMachinesNowClearsTheHelperBackoffOnReconnect(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperViews{fakeHelperSource: &fakeHelperSource{file: currentHelperFile()}}
	src.set("w", true)
	h.opts.Devices = src
	machines := h.machinesNow()
	if len(machines) != 1 {
		t.Fatalf("machines = %d, want 1", len(machines))
	}
	m := machines[0]
	h.finishScreenHelper(m, screenHelperInstall{State: "failed", Err: "boom"})

	src.set("w", false)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "failed" {
		t.Fatalf("offline: view = %+v, want the failure kept", v)
	}
	src.set("w", true)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "" {
		t.Fatalf("back online: view = %+v, want the backoff cleared", v)
	}

	h.finishScreenHelper(m, screenHelperInstall{State: "installed", Version: "0.1.0"})
	src.set("w", false)
	h.machinesNow()
	src.set("w", true)
	h.machinesNow()
	if v := m.screenHelperView(); v.State != "installed" || v.Version != "0.1.0" {
		t.Fatalf("an installed helper survives a reconnect: view = %+v", v)
	}
}

// The manual action clears the backoff and the give-up, and reinstalls even a helper that is already current.
func TestHubPostForcesTheInstallAndClearsTheBackoff(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	answer := helperDesktop(&proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"})
	m, installs := helperNode(t, h, "w6", "windows", answer, nil)
	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "installed")
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0 (the helper is current)", installs())
	}

	// The hub has given up: a refresh does nothing.
	m.mu.Lock()
	m.screenHelper.State, m.screenHelper.Err = "failed", "boom"
	m.screenHelper.Attempts, m.screenHelper.NextTry = screenHelperGiveUp, time.Now().Add(time.Hour)
	m.mu.Unlock()
	h.refreshDesktop(context.Background(), m)
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0 (the give-up must hold)", installs())
	}

	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w6/desktop/helper", h.cfg.Token, ""); code != 200 {
		t.Fatalf("POST = %d, want 200", code)
	}
	waitHelperState(t, m, "installed")
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (POST forces the install)", got)
	}
	if code, out := call(t, mux, "GET", "/api/v1/machines/w6/desktop/helper", h.cfg.Token, ""); code != 200 || out["state"] != "installed" {
		t.Fatalf("GET = %d %v, want 200 and the installed state", code, out)
	}
}

func TestHubSkipsTheHelperWhenTheModuleIsOff(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Off("screen-share"))
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w7", "windows", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// The endpoints are part of the desktop: 404 with the module off, and POST must not install either.
func TestHubHelperRoutesHonourTheModuleGate(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Off("screen-share"))
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w8", "windows", helperDesktop(nil), nil)
	mux := h.routes()

	if code, _ := call(t, mux, "GET", "/api/v1/machines/w8/desktop/helper", h.cfg.Token, ""); code != 404 {
		t.Fatalf("GET with the module off = %d, want 404", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w8/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST with the module off = %d, want 409", code)
	}
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// The helper is a Windows program: a Linux computer is never asked, and never gets a state.
func TestHubSkipsTheHelperOnALinuxComputer(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "l1", "linux", helperDesktop(nil), nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" || src.asked.Load() != 0 {
		t.Fatalf("installs = %d, view = %+v, release lookups = %d", installs(), m.screenHelperView(), src.asked.Load())
	}
	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/l1/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST for a Linux computer = %d, want 409", code)
	}
	if installs() != 0 || src.asked.Load() != 0 {
		t.Fatalf("POST installed on Linux: installs = %d, lookups = %d", installs(), src.asked.Load())
	}
}

// An offline computer cannot be installed on.
func TestHubPostRefusesAnOfflineComputer(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = &fakeHelperSource{file: currentHelperFile()}
	m, installs := helperNode(t, h, "w9", "windows", helperDesktop(nil), nil)
	m.mu.Lock()
	m.online = false
	m.mu.Unlock()

	mux := h.routes()
	if code, _ := call(t, mux, "POST", "/api/v1/machines/w9/desktop/helper", h.cfg.Token, ""); code != 409 {
		t.Fatalf("POST for an offline computer = %d, want 409", code)
	}
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}

// A node from before desktop.status predates the helper too: it is not asked for one.
func TestHubSkipsTheHelperOnANodeWithoutDesktopStatus(t *testing.T) {
	h := newTestManager(t)
	src := &fakeHelperSource{file: currentHelperFile()}
	h.opts.Devices = src
	m, installs := helperNode(t, h, "w10", "windows", nil, nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" || src.asked.Load() != 0 {
		t.Fatalf("installs = %d, view = %+v, release lookups = %d", installs(), m.screenHelperView(), src.asked.Load())
	}
}
