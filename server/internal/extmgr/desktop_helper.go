package extmgr

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub installs the Windows live-screen video helper on a node that has none or an older one. It reads the
// release's build for the node's platform with the same HelperDownload the iPhone bridge uses, hands the node the
// addresses and hashes (screen.helper_install), and the node downloads, verifies and installs it. Only Windows runs
// this helper: a Linux computer's desktop is reported the same way, but it is never asked for one.

const screenHelperProgram = "persona-screen"

// screenHelperRetry and screenHelperGiveUp bound the retries: after a failure the hub waits, and after three
// consecutive failures it stops until the user retries or the node reconnects.
const (
	screenHelperRetry  = 10 * time.Minute
	screenHelperGiveUp = 3
)

// screenHelperInstall is one machine's install state, guarded by Machine.mu.
type screenHelperInstall struct {
	State    string // "", "installing", "installed", "failed", "unavailable", "external"
	Err      string
	Version  string
	Attempts int
	NextTry  time.Time
}

// screenHelperView is what the machine's helper endpoint returns.
type screenHelperView struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *Machine) screenHelperView() screenHelperView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		return screenHelperView{}
	}
	return screenHelperView{State: m.screenHelper.State, Version: m.screenHelper.Version, Error: m.screenHelper.Err}
}

// screenHelperHost reports whether m is a Windows computer: the only system the hub installs the helper on.
func (m *Machine) screenHelperHost() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.OS == "windows"
}

func (h *Manager) finishScreenHelper(m *Machine, next screenHelperInstall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	cur := m.screenHelper
	switch next.State {
	case "failed":
		cur.Attempts++
		cur.NextTry = time.Now().Add(screenHelperRetry)
	case "unavailable":
		// Nothing to give up on, but the release must not be looked up on every refresh.
		cur.NextTry = time.Now().Add(screenHelperRetry)
	case "installed", "external":
		cur.Attempts, cur.NextTry = 0, time.Time{}
	}
	cur.State, cur.Err = next.State, next.Err
	if next.Version != "" {
		cur.Version = next.Version
	}
}

// maybeInstallScreenHelper decides, after a desktop.status answer, whether m needs the release's helper. It returns at
// once for anything but a Windows computer, while an install runs, inside the retry window, or after the retries were
// given up. The install runs on a context of its own: the status call's ends here, long before a download does.
func (h *Manager) maybeInstallScreenHelper(_ context.Context, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.isOnline() || !m.screenHelperHost() {
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	if reported != nil && reported.Managed == "external" {
		h.finishScreenHelper(m, screenHelperInstall{State: "external", Version: reported.Version})
		return
	}
	m.mu.Lock()
	st := m.screenHelper
	busy := st != nil && st.State == "installing"
	gaveUp := st != nil && st.State == "failed" && st.Attempts >= screenHelperGiveUp
	waiting := st != nil && time.Now().Before(st.NextTry)
	start := !busy && !gaveUp && !waiting
	if start {
		if m.screenHelper == nil {
			m.screenHelper = &screenHelperInstall{}
		}
		m.screenHelper.State, m.screenHelper.Err = "installing", ""
	}
	m.mu.Unlock()
	if !start {
		return
	}
	go h.installScreenHelper(m, reported, false)
}

// installScreenHelper resolves the release's helper for m and asks its node to install it. Every way out leaves the
// state something other than "installing".
func (h *Manager) installScreenHelper(m *Machine, reported *proto.ScreenVideoHelper, force bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	src, ok := h.opts.Devices.(helperSource)
	if !ok {
		h.finishScreenHelper(m, screenHelperInstall{State: "unavailable", Err: "this hub has no release source for helpers"})
		return
	}
	m.mu.Lock()
	goos, arch := m.info.OS, m.info.Arch
	m.mu.Unlock()
	urls, f, err := src.HelperDownload(ctx, goos, arch, screenHelperProgram)
	if errors.Is(err, devices.ErrNoHelper) || errors.Is(err, devices.ErrNoHelperSource) {
		h.finishScreenHelper(m, screenHelperInstall{State: "unavailable", Err: "the release has no persona-screen for this computer"})
		return
	}
	if err != nil {
		h.finishScreenHelper(m, screenHelperInstall{State: "failed", Err: err.Error()})
		return
	}
	if !force && reported != nil && reported.Managed == "hub" && reported.SHA256 == f.BinarySHA256 {
		h.finishScreenHelper(m, screenHelperInstall{State: "installed", Version: reported.Version})
		return
	}
	var out struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	}
	err = m.call(ctx, "screen.helper_install", map[string]any{
		"urls": urls, "size": f.Size, "sha256": f.SHA256, "binary_sha256": f.BinarySHA256,
	}, &out)
	if err != nil {
		var re *rpc.Error
		switch {
		case errors.As(err, &re) && re.Code == "externally_managed":
			h.finishScreenHelper(m, screenHelperInstall{State: "external", Err: err.Error()})
		case screenHelperUnknownMethod(err):
			h.finishScreenHelper(m, screenHelperInstall{
				State: "unavailable",
				Err:   "this computer's node is too old to install " + screenHelperProgram + ": " + err.Error(),
			})
		default:
			h.finishScreenHelper(m, screenHelperInstall{State: "failed", Err: err.Error()})
		}
		return
	}
	h.finishScreenHelper(m, screenHelperInstall{State: "installed", Version: out.Version})
}

// screenHelperUnknownMethod reports an error that says the node has no such method: a node from before
// screen.helper_install, which the hub must not retry as a failure. The code is the node's own word where it sends
// one; an older node only says it in the message, as it does for desktop.status.
func screenHelperUnknownMethod(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == "unknown_method" {
		return true
	}
	return strings.Contains(err.Error(), "unknown method")
}

// getDesktopHelper: GET /api/v1/machines/{mid}/desktop/helper, the Persona Screen install state for this machine.
// 404 while the module is off or it is not a Linux or Windows computer, as the desktop itself is.
func (h *Manager) getDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	if h.desktopOf(m) == nil {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-desktop.err_off"))
		return
	}
	writeJSON(w, m.screenHelperView())
}

// postDesktopHelper: POST /api/v1/machines/{mid}/desktop/helper, install or reinstall the release's helper now
// (clears the backoff and the give-up). 409 for a computer that cannot take one: the module is off, it is not
// Windows, or it is offline.
func (h *Manager) postDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.isOnline() || !m.screenHelperHost() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-desktop.err_off"))
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	m.mu.Lock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	m.screenHelper.Attempts, m.screenHelper.NextTry = 0, time.Time{}
	m.screenHelper.State, m.screenHelper.Err = "installing", ""
	m.mu.Unlock()
	go h.installScreenHelper(m, reported, true)
	writeJSON(w, m.screenHelperView())
}
