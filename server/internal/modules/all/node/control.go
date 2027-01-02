//go:build !persona_without_computer_use && !persona_core_only

package node

// control.go wires the first-party persona_native control dialer to the Persona Input helper (PR1). It lives in the
// composition root rather than internal/node so the node root package keeps its size ratchet, and it reuses the
// shared screenport helper mechanics (private 0600 socket, one-time token, LaunchServices launch). The legacy scroll
// and Phone Screen protocols are untouched: the helper gets the additive --control mode on a separate connection.

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/modules/computer-use/nodecua/linuxcontrol"
	"github.com/nwverse/persona/server/internal/modules/computer-use/nodecua/wincontrol"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/proto"
)

const controlHelperName = "Persona Input.app"

var (
	linuxControlHost   = linuxcontrol.NewHost()
	windowsControlHost = wincontrol.NewHost()
)

func init() {
	computerport.ProvideControlHost(controlHost{})
}

type controlHost struct{}

// ControlAvailable reports whether this node can currently serve persona_native: macOS with the Persona Input helper
// bundle installed, Linux with a graphical session and an input backend (wayland-portal or x11), or Windows with an
// interactive desktop and UI Automation. It is the static gate behind proto.PersonaControlStatus.Available;
// per-call handshake and permission readiness stay enforced on the helper connection.
func (controlHost) ControlAvailable(ctx context.Context) bool {
	switch runtime.GOOS {
	case "linux":
		return linuxControlHost.ControlAvailable(ctx)
	case "windows":
		return windowsControlHost.ControlAvailable(ctx)
	}
	return runtime.GOOS == "darwin" && controlHelperPath() != ""
}

// ControlStatus reports the Linux or Windows adapter's capability, consent and accessibility state without side
// effects. On macOS the helper handshake owns capability reporting, so the zero status leaves the existing path
// unchanged.
func (controlHost) ControlStatus(ctx context.Context) proto.PersonaControlStatus {
	switch runtime.GOOS {
	case "linux":
		return linuxControlHost.ControlStatus(ctx)
	case "windows":
		return windowsControlHost.ControlStatus(ctx)
	}
	return proto.PersonaControlStatus{}
}

// DialControl opens one authenticated connection to Persona Input in --control mode on macOS, or the in-process
// Linux or Windows control adapter.
func (controlHost) DialControl(ctx context.Context) (net.Conn, error) {
	switch runtime.GOOS {
	case "linux":
		return linuxControlHost.DialControl(ctx)
	case "windows":
		return windowsControlHost.DialControl(ctx)
	}
	if runtime.GOOS != "darwin" {
		return nil, errors.New("persona native control is only available on macOS, Linux and Windows")
	}
	helper := controlHelperPath()
	if helper == "" {
		return nil, errors.New("Persona Input helper is not installed")
	}
	return screenport.DialHelper(ctx, helper, "--control")
}

// controlHelperPath resolves the helper bundle without duplicating the node root's signing lifecycle: the managed
// signed copy under the Persona data bin directory first, then the installed Persona Link bundle, then an explicit
// PERSONA_INPUT_HELPER override for tests and unusual installs.
func controlHelperPath() string {
	if p := os.Getenv("PERSONA_INPUT_HELPER"); p != "" {
		if isHelperBundle(p) {
			return p
		}
	}
	candidates := []string{
		filepath.Join(screenport.HelperCopyDir(), controlHelperName),
		"/Applications/Persona Link.app/Contents/Helpers/" + controlHelperName,
		filepath.Join(homeDir(), "Applications/Persona Link.app/Contents/Helpers/"+controlHelperName),
	}
	for _, p := range candidates {
		if isHelperBundle(p) {
			return p
		}
	}
	return ""
}

func isHelperBundle(p string) bool {
	st, err := os.Stat(filepath.Join(p, "Contents", "MacOS", "PersonaInput"))
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

var _ computerport.ControlHostBridge = controlHost{}
