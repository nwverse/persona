//go:build linux

package linuxcontrol

// platform_linux.go is the real Linux runtime: AT-SPI2 over D-Bus for semantic trees and screen snapshots,
// org.freedesktop.ScreenSaver for lock detection, XDG Desktop Portal RemoteDesktop for Wayland input with consent,
// and bounded shell-free xdotool execution for X11 input.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	portalDest            = "org.freedesktop.portal.Desktop"
	portalPath            = "/org/freedesktop/portal/desktop"
	portalRemoteIface     = "org.freedesktop.portal.RemoteDesktop"
	portalScreenCastIface = "org.freedesktop.portal.ScreenCast"
	portalRequestIface    = "org.freedesktop.portal.Request"
	portalSessionIface    = "org.freedesktop.portal.Session"

	atspiRegistryDest        = "org.a11y.atspi.Registry"
	atspiRootPath            = "/org/a11y/atspi/accessible/root"
	atspiAccessibleInterface = "org.a11y.atspi.Accessible"
	atspiNameProperty        = atspiAccessibleInterface + ".Name"
	atspiDescriptionProperty = atspiAccessibleInterface + ".Description"

	xdotoolTimeout       = 2 * time.Second
	portalConsentTimeout = 60 * time.Second
	atspiMaxDepth        = 64
	atspiMaxVisits       = 1200

	atspiMaxScreenApps    = 64
	atspiMaxScreenWindows = 128
	atspiMaxAppChildren   = 512
	x11MaxWindows         = 64
)

func newDefaultPlatform() platform {
	backend, errMsg := detectLinuxBackend(os.Getenv)
	consent := "unavailable"
	switch backend {
	case "wayland-portal":
		consent = "required"
	case "x11":
		consent = "not_required"
	}
	return &linuxPlatform{backend: backend, backendErr: errMsg, consent: consent}
}

var statSessionBusPath = os.Stat

func hasSessionBus(getenv func(string) string) bool {
	if strings.TrimSpace(getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		return true
	}
	runtimeDir := strings.TrimSpace(getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return false
	}
	info, err := statSessionBusPath(filepath.Join(runtimeDir, "bus"))
	return err == nil && !info.IsDir()
}

func detectLinuxBackend(getenv func(string) string) (string, string) {
	wayland := strings.TrimSpace(getenv("WAYLAND_DISPLAY")) != "" ||
		strings.EqualFold(strings.TrimSpace(getenv("XDG_SESSION_TYPE")), "wayland")
	display := strings.TrimSpace(getenv("DISPLAY"))
	if wayland {
		if !hasSessionBus(getenv) {
			return "unavailable", "wayland session has no D-Bus session bus for the desktop portal"
		}
		return "wayland-portal", ""
	}
	if display != "" {
		if _, err := exec.LookPath("xdotool"); err != nil {
			return "x11", "xdotool is not installed"
		}
		return "x11", ""
	}
	return "unavailable", "no graphical session (DISPLAY and WAYLAND_DISPLAY are unset)"
}

type linuxPlatform struct {
	mu         sync.Mutex
	backend    string
	backendErr string
	consent    string
	portalErr  string
	tokenSeq   atomic.Uint64
}

func (p *linuxPlatform) setConsent(consent string) {
	p.mu.Lock()
	p.consent = consent
	p.mu.Unlock()
}

func (p *linuxPlatform) nextToken() string {
	n := p.tokenSeq.Add(1)
	return fmt.Sprintf("persona_%d_%d", os.Getpid(), n)
}

func (p *linuxPlatform) capabilities(ctx context.Context) capabilities {
	p.mu.Lock()
	backend, backendErr, consent, portalErr := p.backend, p.backendErr, p.consent, p.portalErr
	p.mu.Unlock()
	available := backend != "unavailable" && backendErr == ""
	if backend == "wayland-portal" && (consent == "denied" || consent == "unavailable") {
		available = false
	}
	accessibility := probeATSPIAccessibility(ctx)
	if accessibility == "" {
		accessibility = "unknown"
	}
	display := backend
	if display == "" {
		display = "unavailable"
	}
	lastErr := backendErr
	if backend == "wayland-portal" && consent == "denied" {
		lastErr = "desktop portal remote desktop consent was denied"
	} else if backend == "wayland-portal" && lastErr == "" && portalErr != "" {
		lastErr = portalErr
	}
	return capabilities{
		Available:      available,
		DisplayBackend: display,
		Accessibility:  accessibility,
		Consent:        consent,
		LastError:      lastErr,
	}
}

func dialSessionBus(ctx context.Context) (*dbus.Conn, error) {
	addr := strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if addr == "" {
		runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
		if runtimeDir == "" {
			return nil, errUnavailable
		}
		busPath := filepath.Join(runtimeDir, "bus")
		info, err := statSessionBusPath(busPath)
		if err != nil || info.IsDir() {
			return nil, errUnavailable
		}
		addr = "unix:path=" + dbus.EscapeBusAddressValue(busPath)
	}
	conn, err := dbus.Dial(addr, dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// dialTimeout bounds establishing, authenticating and greeting a persistent portal session-bus connection.
var dialTimeout = requestTimeout

type dbusBusAddress struct {
	network string
	address string
}

func parseDBusBusAddress(entry string) (dbusBusAddress, error) {
	transport, params, ok := strings.Cut(entry, ":")
	if !ok {
		return dbusBusAddress{}, errors.New("dbus address has no transport")
	}
	values := map[string]string{}
	for _, pair := range strings.Split(params, ",") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return dbusBusAddress{}, fmt.Errorf("invalid dbus address value for %s: %w", key, err)
		}
		values[key] = decoded
	}
	switch transport {
	case "unix":
		path, abstract := values["path"], values["abstract"]
		if path != "" && abstract != "" {
			return dbusBusAddress{}, errors.New("dbus unix address sets both path and abstract")
		}
		if path != "" {
			return dbusBusAddress{network: "unix", address: path}, nil
		}
		if abstract != "" {
			return dbusBusAddress{network: "unix", address: "@" + abstract}, nil
		}
		return dbusBusAddress{}, errors.New("dbus unix address has neither path nor abstract")
	case "tcp":
		host, port, family := values["host"], values["port"], values["family"]
		if host == "" || port == "" {
			return dbusBusAddress{}, errors.New("dbus tcp address must set host and port")
		}
		network := "tcp"
		switch family {
		case "":
		case "ipv4":
			network = "tcp4"
		case "ipv6":
			network = "tcp6"
		default:
			return dbusBusAddress{}, errors.New("dbus tcp family must be ipv4 or ipv6")
		}
		return dbusBusAddress{network: network, address: net.JoinHostPort(host, port)}, nil
	default:
		return dbusBusAddress{}, fmt.Errorf("unsupported dbus bus transport %q", transport)
	}
}

func parseDBusBusAddresses(raw string) ([]dbusBusAddress, error) {
	var candidates []dbusBusAddress
	var lastErr error
	for _, entry := range strings.Split(raw, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		candidate, err := parseDBusBusAddress(entry)
		if err != nil {
			lastErr = err
			continue
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("empty dbus session bus address")
	}
	return candidates, nil
}

func sessionBusAddresses() ([]dbusBusAddress, error) {
	raw := strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if raw != "" {
		return parseDBusBusAddresses(raw)
	}
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return nil, errUnavailable
	}
	return []dbusBusAddress{{network: "unix", address: filepath.Join(runtimeDir, "bus")}}, nil
}

func persistentDialError(err error) error {
	var netErr net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return fmt.Errorf("dbus session bus handshake timed out: %w", context.DeadlineExceeded)
	}
	return err
}

// dialSessionBusPersistent opens a session-bus connection whose lifetime is the connection itself, not a request
// context. All candidate addresses share one overall dialTimeout deadline for connect, authentication and Hello; a
// stalled or unreachable candidate is closed before trying the next one, and the deadline is cleared before a live
// connection is returned so it is never closed by a watchdog after ownership passes to portalInput.
func dialSessionBusPersistent() (*dbus.Conn, error) {
	candidates, err := sessionBusAddresses()
	if err != nil {
		return nil, err
	}
	timeout := dialTimeout
	if timeout <= 0 {
		timeout = requestTimeout
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for _, candidate := range candidates {
		if !time.Now().Before(deadline) {
			lastErr = context.DeadlineExceeded
			break
		}
		dialer := &net.Dialer{Deadline: deadline}
		conn, err := dialer.Dial(candidate.network, candidate.address)
		if err != nil {
			lastErr = err
			continue
		}
		if err := conn.SetDeadline(deadline); err != nil {
			_ = conn.Close()
			lastErr = err
			continue
		}
		dbusConn, err := dbus.NewConn(conn, dbus.WithContext(context.Background()))
		if err != nil {
			_ = conn.Close()
			lastErr = err
			continue
		}
		if err := dbusConn.Auth(nil); err != nil {
			_ = dbusConn.Close()
			lastErr = err
			continue
		}
		if err := dbusConn.Hello(); err != nil {
			_ = dbusConn.Close()
			lastErr = err
			continue
		}
		if err := conn.SetDeadline(time.Time{}); err != nil {
			_ = dbusConn.Close()
			lastErr = err
			continue
		}
		return dbusConn, nil
	}
	if lastErr == nil {
		lastErr = context.DeadlineExceeded
	}
	return nil, persistentDialError(lastErr)
}

func probeATSPIAccessibility(ctx context.Context) string {
	if !hasSessionBus(os.Getenv) {
		return "missing"
	}
	probeCtx, cancel := context.WithTimeout(nonNilContext(ctx), 700*time.Millisecond)
	defer cancel()
	conn, err := dialSessionBus(probeCtx)
	if err != nil {
		return "unknown"
	}
	defer conn.Close()
	var addr string
	if err := conn.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(probeCtx, "org.a11y.Bus.GetAddress", 0).Store(&addr); err != nil {
		return "missing"
	}
	if strings.TrimSpace(addr) == "" {
		return "missing"
	}
	return "granted"
}

func (p *linuxPlatform) Lock(ctx context.Context) (lockState, error) {
	if !hasSessionBus(os.Getenv) {
		return lockState{}, nil
	}
	conn, err := dialSessionBus(ctx)
	if err != nil {
		return lockState{}, nil
	}
	defer conn.Close()
	services := []struct {
		dest string
		path string
	}{
		{"org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver"},
		{"org.gnome.ScreenSaver", "/org/gnome/ScreenSaver"},
	}
	for _, svc := range services {
		var active bool
		call := conn.Object(svc.dest, dbus.ObjectPath(svc.path)).CallWithContext(ctx, svc.dest+".GetActive", 0)
		if err := call.Store(&active); err == nil {
			return lockState{Locked: active, Known: true}, nil
		}
	}
	return lockState{}, nil
}

func (p *linuxPlatform) Input(ctx context.Context) (inputBackend, error) {
	p.mu.Lock()
	backend, backendErr := p.backend, p.backendErr
	p.mu.Unlock()
	switch backend {
	case "wayland-portal":
		return p.startPortalSession(ctx)
	case "x11":
		if backendErr != "" {
			return nil, fmt.Errorf("%w: %s", errUnavailable, backendErr)
		}
		display := strings.TrimSpace(os.Getenv("DISPLAY"))
		if display == "" {
			return nil, fmt.Errorf("%w: DISPLAY is unset", errUnavailable)
		}
		return &xdotoolBackend{display: display}, nil
	default:
		if backendErr == "" {
			backendErr = errUnavailable.Error()
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, backendErr)
	}
}

// WatchHumanInput observes physical keyboard and pointer events from readable evdev devices and calls onHuman for
// each press or motion. Portal and xdotool injected input does not appear on evdev, so the agent's own events never
// preempt its lease. Without a readable physical input device the watcher fails closed so a lease cannot bypass the
// human-preemption invariant.
func (p *linuxPlatform) WatchHumanInput(ctx context.Context, onHuman func()) error {
	devices, err := filepath.Glob("/dev/input/event*")
	if err != nil || len(devices) == 0 {
		return fmt.Errorf("%w: no physical input devices for human preemption", errUnavailable)
	}
	var files []*os.File
	for _, path := range devices {
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return fmt.Errorf("%w: no readable physical input devices for human preemption", errUnavailable)
	}
	go func() {
		<-ctx.Done()
		for _, file := range files {
			_ = file.Close()
		}
	}()
	for _, file := range files {
		go readEvdevHumanInput(file, onHuman)
	}
	return nil
}

func readEvdevHumanInput(file *os.File, onHuman func()) {
	defer file.Close()
	eventSize := 2*strconv.IntSize/8 + 8
	buffer := make([]byte, eventSize)
	for {
		if _, err := io.ReadFull(file, buffer); err != nil {
			return
		}
		if evdevHumanEvent(buffer) {
			onHuman()
		}
	}
}

func evdevHumanEvent(data []byte) bool {
	offset := 2 * strconv.IntSize / 8
	if len(data) < offset+8 {
		return false
	}
	eventType := binary.NativeEndian.Uint16(data[offset : offset+2])
	value := int32(binary.NativeEndian.Uint32(data[offset+4 : offset+8]))
	switch eventType {
	case 1, 2, 3: // EV_KEY, EV_REL, EV_ABS
		return value != 0
	default:
		return false
	}
}

func (p *linuxPlatform) Tree(ctx context.Context, target target) (treeSnapshot, error) {
	conn, err := connectATSPI(ctx)
	if err != nil {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility tree is unavailable: %v", errUnavailable, err)
	}
	defer conn.Close()
	return readATSPITree(ctx, atspiDBusOps{conn: conn}, target)
}

func (p *linuxPlatform) Screen(ctx context.Context) (screenSnapshot, error) {
	p.mu.Lock()
	backend := p.backend
	p.mu.Unlock()
	if backend == "x11" {
		display := strings.TrimSpace(os.Getenv("DISPLAY"))
		if display == "" {
			return screenSnapshot{}, fmt.Errorf("%w: DISPLAY is unset", errUnavailable)
		}
		return readX11Screen(ctx, display)
	}
	conn, err := connectATSPI(ctx)
	if err != nil {
		return screenSnapshot{}, fmt.Errorf("%w: screen snapshot is unavailable: %v", errUnavailable, err)
	}
	defer conn.Close()
	return readATSPIScreen(ctx, atspiDBusOps{conn: conn})
}

// ---- AT-SPI2 ----

type dbusAccessibleRef struct {
	Service string
	Path    dbus.ObjectPath
}

func connectATSPI(ctx context.Context) (*dbus.Conn, error) {
	session, err := dialSessionBus(ctx)
	if err != nil {
		return nil, err
	}
	var addr string
	if err := session.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&addr); err != nil {
		_ = session.Close()
		return nil, err
	}
	_ = session.Close()
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("no accessibility bus address")
	}
	a11y, err := dbus.Dial(addr, dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if err := a11y.Auth(nil); err != nil {
		_ = a11y.Close()
		return nil, err
	}
	if err := a11y.Hello(); err != nil {
		_ = a11y.Close()
		return nil, err
	}
	return a11y, nil
}

func atspiObject(conn *dbus.Conn, ref dbusAccessibleRef) dbus.BusObject {
	return conn.Object(ref.Service, ref.Path)
}

func atspiChildren(ctx context.Context, conn *dbus.Conn, ref dbusAccessibleRef) ([]dbusAccessibleRef, error) {
	var children []dbusAccessibleRef
	if err := atspiObject(conn, ref).CallWithContext(ctx, "org.a11y.atspi.Accessible.GetChildren", 0).Store(&children); err != nil {
		return nil, err
	}
	return children, nil
}

func atspiStringProperty(obj dbus.BusObject, name string) (string, error) {
	variant, err := obj.GetProperty(name)
	if err != nil {
		return "", err
	}
	var value string
	if err := variant.Store(&value); err != nil {
		return "", err
	}
	return value, nil
}

func atspiRole(ctx context.Context, conn *dbus.Conn, ref dbusAccessibleRef) (string, error) {
	obj := atspiObject(conn, ref)
	var role string
	roleErr := obj.CallWithContext(ctx, atspiAccessibleInterface+".GetRoleName", 0).Store(&role)
	if roleErr == nil && strings.TrimSpace(role) != "" {
		return role, nil
	}
	var number uint32
	if err := obj.CallWithContext(ctx, atspiAccessibleInterface+".GetRole", 0).Store(&number); err != nil {
		if roleErr != nil {
			return "", roleErr
		}
		return "", err
	}
	if name := atspiRoleName(number); name != "" {
		return name, nil
	}
	return "", nil
}

func atspiRoleName(number uint32) string {
	switch number {
	case 2:
		return "alert"
	case 7:
		return "check box"
	case 8:
		return "check menu item"
	case 11:
		return "combo box"
	case 16:
		return "dialog"
	case 19:
		return "file chooser"
	case 23:
		return "frame"
	case 29:
		return "label"
	case 32:
		return "list item"
	case 33:
		return "menu"
	case 35:
		return "menu item"
	case 37:
		return "page tab"
	case 39:
		return "panel"
	case 40:
		return "password text"
	case 43:
		return "button"
	case 44:
		return "radio button"
	case 45:
		return "radio menu item"
	case 48:
		return "scroll bar"
	case 51:
		return "slider"
	case 52:
		return "spin button"
	case 56:
		return "table cell"
	case 61:
		return "text"
	case 62:
		return "toggle button"
	case 69:
		return "window"
	case 75:
		return "application"
	case 79:
		return "entry"
	case 83:
		return "heading"
	case 88:
		return "link"
	case 91:
		return "tree item"
	default:
		return ""
	}
}

func atspiState(ctx context.Context, conn *dbus.Conn, ref dbusAccessibleRef) ([]uint32, error) {
	var state []uint32
	if err := atspiObject(conn, ref).CallWithContext(ctx, "org.a11y.atspi.Accessible.GetState", 0).Store(&state); err != nil {
		return nil, err
	}
	return state, nil
}

// AtspiStateType values from at-spi2-core atspi/atspi-constants.h (0..30). The enum starts at INVALID=0, so ACTIVE
// is bit 1 and ARMED is bit 2.
const (
	atspiStateInvalid  = iota // 0: ATSPI_STATE_INVALID
	atspiStateActive          // 1: ATSPI_STATE_ACTIVE
	atspiStateArmed           // 2: ATSPI_STATE_ARMED
	_                         // 3: ATSPI_STATE_BUSY
	_                         // 4: ATSPI_STATE_CHECKED
	_                         // 5: ATSPI_STATE_COLLAPSED
	_                         // 6: ATSPI_STATE_DEFUNCT
	_                         // 7: ATSPI_STATE_EDITABLE
	atspiStateEnabled         // 8: ATSPI_STATE_ENABLED
	_                         // 9: ATSPI_STATE_EXPANDABLE
	_                         // 10: ATSPI_STATE_EXPANDED
	_                         // 11: ATSPI_STATE_FOCUSABLE
	atspiStateFocused         // 12: ATSPI_STATE_FOCUSED
	_                         // 13: ATSPI_STATE_HAS_TOOLTIP
	_                         // 14: ATSPI_STATE_HORIZONTAL
	_                         // 15: ATSPI_STATE_ICONIFIED
	_                         // 16: ATSPI_STATE_MODAL
	_                         // 17: ATSPI_STATE_MULTI_LINE
	_                         // 18: ATSPI_STATE_MULTISELECTABLE
	_                         // 19: ATSPI_STATE_OPAQUE
	_                         // 20: ATSPI_STATE_PRESSED
	_                         // 21: ATSPI_STATE_RESIZABLE
	_                         // 22: ATSPI_STATE_SELECTABLE
	atspiStateSelected        // 23: ATSPI_STATE_SELECTED
	_                         // 24: ATSPI_STATE_SENSITIVE
	atspiStateShowing         // 25: ATSPI_STATE_SHOWING
	_                         // 26: ATSPI_STATE_SINGLE_LINE
	_                         // 27: ATSPI_STATE_STALE
	_                         // 28: ATSPI_STATE_TRANSIENT
	_                         // 29: ATSPI_STATE_VERTICAL
	atspiStateVisible         // 30: ATSPI_STATE_VISIBLE
)

func atspiStateBit(state []uint32, bit int) bool {
	if bit < 0 || bit/32 >= len(state) {
		return false
	}
	return state[bit/32]&(1<<uint(bit%32)) != 0
}

func atspiExtents(ctx context.Context, obj dbus.BusObject) (x, y, width, height int, err error) {
	var extents struct {
		X      int32
		Y      int32
		Width  int32
		Height int32
	}
	if err := obj.CallWithContext(ctx, "org.a11y.atspi.Component.GetExtents", 0, uint32(0)).Store(&extents); err != nil {
		return 0, 0, 0, 0, err
	}
	return int(extents.X), int(extents.Y), int(extents.Width), int(extents.Height), nil
}

type atspiScreenOps interface {
	children(ctx context.Context, ref dbusAccessibleRef) ([]dbusAccessibleRef, error)
	role(ctx context.Context, ref dbusAccessibleRef) (string, error)
	state(ctx context.Context, ref dbusAccessibleRef) ([]uint32, error)
	name(ctx context.Context, ref dbusAccessibleRef) (string, error)
	extents(ctx context.Context, ref dbusAccessibleRef) (int, int, int, int, error)
}

type atspiTreeOps interface {
	atspiScreenOps
	description(ctx context.Context, ref dbusAccessibleRef) (string, error)
	attributes(ctx context.Context, ref dbusAccessibleRef) (map[string]string, error)
}

type atspiDBusOps struct {
	conn *dbus.Conn
}

func (o atspiDBusOps) children(ctx context.Context, ref dbusAccessibleRef) ([]dbusAccessibleRef, error) {
	return atspiChildren(ctx, o.conn, ref)
}

func (o atspiDBusOps) role(ctx context.Context, ref dbusAccessibleRef) (string, error) {
	return atspiRole(ctx, o.conn, ref)
}

func (o atspiDBusOps) state(ctx context.Context, ref dbusAccessibleRef) ([]uint32, error) {
	return atspiState(ctx, o.conn, ref)
}

func (o atspiDBusOps) name(_ context.Context, ref dbusAccessibleRef) (string, error) {
	return atspiStringProperty(atspiObject(o.conn, ref), atspiNameProperty)
}

func (o atspiDBusOps) extents(ctx context.Context, ref dbusAccessibleRef) (int, int, int, int, error) {
	return atspiExtents(ctx, atspiObject(o.conn, ref))
}

func (o atspiDBusOps) description(_ context.Context, ref dbusAccessibleRef) (string, error) {
	return atspiStringProperty(atspiObject(o.conn, ref), atspiDescriptionProperty)
}

func (o atspiDBusOps) attributes(ctx context.Context, ref dbusAccessibleRef) (map[string]string, error) {
	var attrs map[string]string
	if err := atspiObject(o.conn, ref).CallWithContext(ctx, atspiAccessibleInterface+".GetAttributes", 0).Store(&attrs); err != nil {
		return nil, err
	}
	return attrs, nil
}

var atspiInteractiveRoles = map[string]bool{
	// Canonical AT-SPI role names and the aliases current GTK4 and ATK bridges return from GetRoleName.
	"push button":        true,
	"button":             true,
	"toggle button":      true,
	"check box":          true,
	"checkbox":           true,
	"radio button":       true,
	"radio":              true,
	"switch":             true,
	"text":               true,
	"text box":           true,
	"entry":              true,
	"input":              true,
	"search box":         true,
	"password text":      true,
	"password":           true,
	"combo box":          true,
	"menu item":          true,
	"menu item checkbox": true,
	"menu item radio":    true,
	"check menu item":    true,
	"radio menu item":    true,
	"page tab":           true,
	"tab":                true,
	"link":               true,
	"list item":          true,
	"tree item":          true,
	"slider":             true,
	"spin button":        true,
	"scroll bar":         true,
	"table cell":         true,
	"cell":               true,
	"grid cell":          true,
	"option":             true,
	"heading":            true,
}

func atspiRoleInteractive(role string) bool {
	return atspiInteractiveRoles[strings.ToLower(strings.TrimSpace(role))]
}

func atspiWindowRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "frame", "window", "dialog", "alert", "alert dialog", "file chooser":
		return true
	default:
		return false
	}
}

type atspiFrameCandidate struct {
	window  *proto.PersonaControlWindow
	active  bool
	showing bool
}

// resolveATSPIWindow resolves the target window/frame geometry for a tree snapshot. The application accessible is
// never used while frame children exist: it usually has no extent and, when it does, its bounds cover every window.
// A specific target.WindowID is matched through accessible window-id attributes or the app's 1-based frame order and
// fails closed when unmatched; an empty target.WindowID selects the active/focused/selected frame, then a showing
// frame, then the first frame.
func resolveATSPIWindow(ctx context.Context, ops atspiTreeOps, appRef dbusAccessibleRef, appChildren []dbusAccessibleRef, targetWindowID int) *proto.PersonaControlWindow {
	var frames []atspiFrameCandidate
	hadFrameChild := false
	for _, child := range appChildren {
		role, err := ops.role(ctx, child)
		if err != nil {
			continue
		}
		if !atspiWindowRole(role) {
			continue
		}
		hadFrameChild = true
		var window *proto.PersonaControlWindow
		if x, y, width, height, err := ops.extents(ctx, child); err == nil && width > 0 && height > 0 {
			window = &proto.PersonaControlWindow{
				X:      float64(x),
				Y:      float64(y),
				Width:  float64(width),
				Height: float64(height),
				Scale:  1,
			}
		}
		if targetWindowID > 0 {
			if attrs, err := ops.attributes(ctx, child); err == nil {
				for _, key := range []string{"window-id", "x11-window-id", "window_id"} {
					raw, ok := attrs[key]
					if !ok {
						continue
					}
					if id, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && id == targetWindowID {
						return window
					}
				}
			}
		}
		state, _ := ops.state(ctx, child)
		frames = append(frames, atspiFrameCandidate{
			window:  window,
			active:  atspiStateBit(state, atspiStateActive) || atspiStateBit(state, atspiStateFocused) || atspiStateBit(state, atspiStateSelected),
			showing: atspiStateBit(state, atspiStateShowing) || atspiStateBit(state, atspiStateVisible),
		})
	}
	if len(frames) == 0 {
		if hadFrameChild {
			return nil
		}
		x, y, width, height, err := ops.extents(ctx, appRef)
		if err != nil || width <= 0 || height <= 0 {
			return nil
		}
		return &proto.PersonaControlWindow{
			X:      float64(x),
			Y:      float64(y),
			Width:  float64(width),
			Height: float64(height),
			Scale:  1,
		}
	}
	if targetWindowID > 0 {
		if targetWindowID <= len(frames) {
			return frames[targetWindowID-1].window
		}
		return nil
	}
	for _, frame := range frames {
		if frame.active {
			return frame.window
		}
	}
	for _, frame := range frames {
		if frame.showing && frame.window != nil {
			return frame.window
		}
	}
	return frames[0].window
}

func readATSPITree(ctx context.Context, ops atspiTreeOps, target target) (treeSnapshot, error) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	apps, err := ops.children(ctx, root)
	if err != nil {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility applications: %v", errUnavailable, err)
	}
	if len(apps) == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility tree has no applications", errUnavailable)
	}
	want := strings.ToLower(strings.TrimSpace(target.App))
	chosen := -1
	chosenName := ""
	for i, app := range apps {
		name, err := ops.name(ctx, app)
		if err != nil {
			return treeSnapshot{}, fmt.Errorf("%w: accessibility application name: %v", errUnavailable, err)
		}
		lower := strings.ToLower(strings.TrimSpace(name))
		if want == "" || lower == want || (lower != "" && (strings.Contains(lower, want) || strings.Contains(want, lower))) {
			chosen = i
			chosenName = name
			break
		}
	}
	if chosen < 0 {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility tree has no application for the target", errUnavailable)
	}
	appRef := apps[chosen]
	appChildren, err := ops.children(ctx, appRef)
	if err != nil {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility application children: %v", errUnavailable, err)
	}
	budget := atspiMaxVisits
	visited := make(map[string]bool)
	var roots []rawNode
	for _, child := range appChildren {
		if budget <= 0 {
			break
		}
		nodes, err := readATSPINode(ctx, ops, child, 1, false, &budget, visited)
		if err != nil {
			return treeSnapshot{}, fmt.Errorf("%w: accessibility tree: %v", errUnavailable, err)
		}
		roots = append(roots, nodes...)
	}
	if len(roots) == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: accessibility tree has no interactive elements for the target", errUnavailable)
	}
	snapshot := treeSnapshot{App: chosenName, PID: target.PID, WindowID: target.WindowID, Roots: roots}
	snapshot.Window = resolveATSPIWindow(ctx, ops, appRef, appChildren, target.WindowID)
	return snapshot, nil
}

func readATSPINode(ctx context.Context, ops atspiTreeOps, ref dbusAccessibleRef, depth int, secureAncestor bool, budget *int, visited map[string]bool) ([]rawNode, error) {
	if *budget <= 0 || depth > atspiMaxDepth {
		return nil, nil
	}
	key := ref.Service + "\x1f" + string(ref.Path)
	if visited[key] {
		return nil, nil
	}
	visited[key] = true
	*budget--

	roleRaw, err := ops.role(ctx, ref)
	if err != nil {
		return nil, err
	}
	role := normalizeRole(roleRaw)
	secureSelf := roleHasPassword(roleRaw)
	secure := secureAncestor || secureSelf

	state, err := ops.state(ctx, ref)
	if err != nil {
		return nil, err
	}
	x, y, width, height, _ := ops.extents(ctx, ref)

	var name, description string
	if !secure {
		name, err = ops.name(ctx, ref)
		if err != nil {
			return nil, err
		}
		description, err = ops.description(ctx, ref)
		if err != nil {
			return nil, err
		}
	}

	childRefs, err := ops.children(ctx, ref)
	if err != nil {
		return nil, err
	}
	var children []rawNode
	for _, child := range childRefs {
		if *budget <= 0 {
			break
		}
		nodes, err := readATSPINode(ctx, ops, child, depth+1, secure, budget, visited)
		if err != nil {
			return nil, err
		}
		children = append(children, nodes...)
	}
	if role == "" || !atspiRoleInteractive(role) {
		return children, nil
	}
	enabled := len(state) == 0 || atspiStateBit(state, atspiStateEnabled)
	node := rawNode{
		Role:        roleRaw,
		Name:        name,
		Description: description,
		Enabled:     enabled,
		Focused:     atspiStateBit(state, atspiStateFocused),
		Secure:      secure,
		X:           x,
		Y:           y,
		Width:       width,
		Height:      height,
		Children:    children,
	}
	return []rawNode{node}, nil
}

func readATSPIScreen(ctx context.Context, ops atspiScreenOps) (screenSnapshot, error) {
	root := dbusAccessibleRef{Service: atspiRegistryDest, Path: dbus.ObjectPath(atspiRootPath)}
	apps, err := ops.children(ctx, root)
	if err != nil {
		return screenSnapshot{}, fmt.Errorf("accessibility screen enumeration failed: %w", err)
	}
	if len(apps) == 0 {
		return screenSnapshot{}, errors.New("accessibility screen snapshot has no applications")
	}
	if len(apps) > atspiMaxScreenApps {
		return screenSnapshot{}, fmt.Errorf("accessibility screen snapshot truncated: %d applications", len(apps))
	}
	snapshot := screenSnapshot{}
	windowID := 0
	z := 0
	for _, appRef := range apps {
		appName, err := ops.name(ctx, appRef)
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("accessibility application name failed: %w", err)
		}
		if strings.TrimSpace(appName) == "" {
			return screenSnapshot{}, errors.New("accessibility application has no name")
		}
		appState, err := ops.state(ctx, appRef)
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("accessibility application state failed: %w", err)
		}
		active := atspiStateBit(appState, atspiStateActive) || atspiStateBit(appState, atspiStateFocused)
		appIndex := len(snapshot.Apps)
		snapshot.Apps = append(snapshot.Apps, proto.PersonaControlScreenApp{
			Name:    appName,
			Bundle:  appName,
			Running: true,
			Active:  active,
		})
		frames, err := ops.children(ctx, appRef)
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("accessibility application children failed: %w", err)
		}
		if len(frames) > atspiMaxAppChildren {
			return screenSnapshot{}, fmt.Errorf("accessibility application children truncated: %d", len(frames))
		}
		for _, frame := range frames {
			frameRole, err := ops.role(ctx, frame)
			if err != nil {
				return screenSnapshot{}, fmt.Errorf("accessibility window role failed: %w", err)
			}
			frameRole = strings.ToLower(strings.TrimSpace(frameRole))
			if frameRole == "" {
				return screenSnapshot{}, errors.New("accessibility window has no role")
			}
			switch frameRole {
			case "frame", "window", "dialog", "alert", "alert dialog", "file chooser":
			default:
				continue
			}
			if len(snapshot.Windows) >= atspiMaxScreenWindows {
				return screenSnapshot{}, fmt.Errorf("accessibility screen snapshot truncated: more than %d windows", atspiMaxScreenWindows)
			}
			frameState, err := ops.state(ctx, frame)
			if err != nil {
				return screenSnapshot{}, fmt.Errorf("accessibility window state failed: %w", err)
			}
			title, err := ops.name(ctx, frame)
			if err != nil {
				return screenSnapshot{}, fmt.Errorf("accessibility window name failed: %w", err)
			}
			x, y, width, height, err := ops.extents(ctx, frame)
			if err != nil {
				return screenSnapshot{}, fmt.Errorf("accessibility window extents failed: %w", err)
			}
			onScreen := len(frameState) == 0 || atspiStateBit(frameState, atspiStateShowing) || atspiStateBit(frameState, atspiStateVisible)
			windowID++
			zIndex := z
			z++
			var bounds *proto.PersonaControlScreenRect
			if width > 0 && height > 0 {
				bounds = &proto.PersonaControlScreenRect{
					X:      float64(x),
					Y:      float64(y),
					Width:  float64(width),
					Height: float64(height),
				}
			}
			snapshot.Windows = append(snapshot.Windows, proto.PersonaControlScreenWindow{
				WindowID: windowID,
				AppName:  appName,
				Title:    title,
				OnScreen: onScreen,
				Bounds:   bounds,
				Layer:    0,
				ZIndex:   &zIndex,
			})
			if atspiStateBit(frameState, atspiStateActive) || atspiStateBit(frameState, atspiStateFocused) {
				snapshot.Apps[appIndex].Active = true
			}
		}
	}
	if len(snapshot.Apps) == 0 {
		return screenSnapshot{}, errors.New("accessibility screen snapshot is empty")
	}
	return snapshot, nil
}

// ---- XDG Desktop Portal RemoteDesktop ----

func (p *linuxPlatform) startPortalSession(ctx context.Context) (inputBackend, error) {
	conn, err := dialSessionBusPersistent()
	if err != nil {
		p.setPortalFailure(err)
		return nil, fmt.Errorf("%w: desktop portal session bus is unavailable: %v", errUnavailable, err)
	}
	consentCtx, cancel := context.WithTimeout(context.WithoutCancel(nonNilContext(ctx)), portalConsentTimeout)
	defer cancel()
	session, err := portalCreateSession(consentCtx, conn, p.nextToken)
	if err != nil {
		_ = conn.Close()
		p.setPortalFailure(err)
		return nil, err
	}
	if err := portalSelectDevices(consentCtx, conn, session, p.nextToken); err != nil {
		_ = conn.Close()
		p.setPortalFailure(err)
		return nil, err
	}
	if err := portalSelectSources(consentCtx, conn, session, p.nextToken); err != nil {
		_ = conn.Close()
		p.setPortalFailure(err)
		return nil, err
	}
	results, err := portalStart(consentCtx, conn, session, p.nextToken)
	if err != nil {
		_ = conn.Close()
		p.setPortalFailure(err)
		return nil, err
	}
	stream, ok := portalStreamID(results)
	if !ok {
		_ = conn.Close()
		err := errors.New("desktop portal did not return a screen cast stream")
		p.setPortalFailure(err)
		return nil, err
	}
	p.setPortalSuccess()
	return &portalInput{platform: p, conn: conn, session: session, stream: stream}, nil
}

func portalConsentForError(err error) string {
	if errors.Is(err, errConsentDenied) {
		return "denied"
	}
	return "required"
}

func portalFailureReason(err error) string {
	switch {
	case errors.Is(err, errConsentDenied):
		return "desktop portal remote desktop consent was denied"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "desktop portal consent timed out"
	default:
		return "desktop portal remote desktop is unavailable"
	}
}

func (p *linuxPlatform) setPortalSuccess() {
	p.mu.Lock()
	p.consent = "granted"
	p.portalErr = ""
	p.mu.Unlock()
}

func (p *linuxPlatform) setPortalFailure(err error) {
	p.mu.Lock()
	p.consent = portalConsentForError(err)
	p.portalErr = portalFailureReason(err)
	p.mu.Unlock()
}

func portalCall(ctx context.Context, conn *dbus.Conn, method string, buildArgs func() []any) (map[string]dbus.Variant, error) {
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	matchOptions := []dbus.MatchOption{
		dbus.WithMatchInterface(portalRequestIface),
		dbus.WithMatchMember("Response"),
	}
	if err := conn.AddMatchSignal(matchOptions...); err != nil {
		return nil, err
	}
	defer func() { _ = conn.RemoveMatchSignal(matchOptions...) }()

	args := buildArgs()
	call := conn.Object(portalDest, dbus.ObjectPath(portalPath)).CallWithContext(ctx, method, 0, args...)
	if call.Err != nil {
		return nil, call.Err
	}
	var requestPath dbus.ObjectPath
	if len(call.Body) > 0 {
		_ = dbus.Store(call.Body[:1], &requestPath)
	}
	for {
		select {
		case signal, ok := <-signals:
			if !ok {
				return nil, errors.New("portal signal channel closed")
			}
			if signal == nil || signal.Name != portalRequestIface+".Response" {
				continue
			}
			if requestPath != "" && signal.Path != requestPath {
				continue
			}
			if len(signal.Body) < 1 {
				continue
			}
			var code uint32
			if err := dbus.Store(signal.Body[:1], &code); err != nil {
				continue
			}
			results := map[string]dbus.Variant{}
			if len(signal.Body) >= 2 {
				_ = dbus.Store(signal.Body[1:2], &results)
			}
			switch code {
			case 0:
				return results, nil
			case 1:
				return nil, fmt.Errorf("%w: portal request was cancelled", errConsentDenied)
			default:
				return nil, fmt.Errorf("%w: portal request was rejected", errConsentDenied)
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func portalCreateSession(ctx context.Context, conn *dbus.Conn, nextToken func() string) (dbus.ObjectPath, error) {
	handleToken := nextToken()
	sessionToken := nextToken()
	options := map[string]dbus.Variant{
		"handle_token":         dbus.MakeVariant(handleToken),
		"session_handle_token": dbus.MakeVariant(sessionToken),
	}
	results, err := portalCall(ctx, conn, portalRemoteIface+".CreateSession", func() []any {
		return []any{options}
	})
	if err != nil {
		return "", err
	}
	session := ""
	if variant, ok := results["session_handle"]; ok {
		session = variantString(variant)
	}
	if session == "" {
		return "", errors.New("portal did not return a session handle")
	}
	return dbus.ObjectPath(session), nil
}

func portalSelectDevices(ctx context.Context, conn *dbus.Conn, session dbus.ObjectPath, nextToken func() string) error {
	options := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(nextToken()),
		"types":        dbus.MakeVariant(uint32(3)), // keyboard (1) and pointer (2)
	}
	_, err := portalCall(ctx, conn, portalRemoteIface+".SelectDevices", func() []any {
		return []any{session, options}
	})
	return err
}

func portalSelectSources(ctx context.Context, conn *dbus.Conn, session dbus.ObjectPath, nextToken func() string) error {
	options := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(nextToken()),
		"types":        dbus.MakeVariant(uint32(1)), // monitor
	}
	_, err := portalCall(ctx, conn, portalScreenCastIface+".SelectSources", func() []any {
		return []any{session, options}
	})
	return err
}

func portalStart(ctx context.Context, conn *dbus.Conn, session dbus.ObjectPath, nextToken func() string) (map[string]dbus.Variant, error) {
	options := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(nextToken()),
	}
	return portalCall(ctx, conn, portalRemoteIface+".Start", func() []any {
		return []any{session, "", options}
	})
}

func streamIDFromValue(value any) (uint32, bool) {
	list, ok := value.([]interface{})
	if !ok {
		return 0, false
	}
	for _, item := range list {
		tuple, ok := item.([]interface{})
		if !ok || len(tuple) == 0 {
			continue
		}
		switch id := tuple[0].(type) {
		case uint32:
			if id != 0 {
				return id, true
			}
		case int32:
			if id > 0 {
				return uint32(id), true
			}
		}
	}
	return 0, false
}

func portalStreamID(results map[string]dbus.Variant) (uint32, bool) {
	variant, ok := results["streams"]
	if !ok {
		return 0, false
	}
	return streamIDFromValue(variant.Value())
}

func variantString(variant dbus.Variant) string {
	switch value := variant.Value().(type) {
	case string:
		return value
	case dbus.ObjectPath:
		return string(value)
	default:
		return ""
	}
}

type portalInput struct {
	platform *linuxPlatform
	mu       sync.Mutex
	conn     *dbus.Conn
	session  dbus.ObjectPath
	stream   uint32
	closed   bool
}

func (b *portalInput) call(ctx context.Context, method string, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.conn == nil {
		return errUnavailable
	}
	call := b.conn.Object(portalDest, dbus.ObjectPath(portalPath)).CallWithContext(ctx, portalRemoteIface+"."+method, 0, args...)
	if call.Err != nil {
		return call.Err
	}
	return nil
}

func (b *portalInput) Key(ctx context.Context, key string, down bool) error {
	keysym, ok := keyToKeysym(key)
	if !ok {
		return fmt.Errorf("unknown key %q", key)
	}
	state := uint32(0)
	if down {
		state = 1
	} else {
		relCtx, cancel := releaseContext(ctx)
		defer cancel()
		ctx = relCtx
	}
	return b.call(ctx, "NotifyKeyboardKeysym", b.session, map[string]dbus.Variant{}, keysym, state)
}

func (b *portalInput) TypeText(ctx context.Context, text string) error {
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		var keysym int32
		switch r {
		case '\r':
			continue
		case '\n':
			keysym = 0xff0d
		case '\t':
			keysym = 0xff09
		default:
			if r >= 0x20 && r <= 0x7e {
				keysym = int32(r)
			} else {
				keysym = int32(0x01000000 | uint32(r))
			}
		}
		if err := b.call(ctx, "NotifyKeyboardKeysym", b.session, map[string]dbus.Variant{}, keysym, uint32(1)); err != nil {
			return err
		}
		if err := b.call(ctx, "NotifyKeyboardKeysym", b.session, map[string]dbus.Variant{}, keysym, uint32(0)); err != nil {
			return err
		}
	}
	return nil
}

func (b *portalInput) Move(ctx context.Context, x, y int) error {
	return b.call(ctx, "NotifyPointerMotionAbsolute", b.session, map[string]dbus.Variant{}, b.stream, float64(x), float64(y))
}

func (b *portalInput) Button(ctx context.Context, button string, down bool) error {
	code, ok := portalButtonCode(button)
	if !ok {
		return fmt.Errorf("unknown button %q", button)
	}
	state := uint32(0)
	if down {
		state = 1
	} else {
		relCtx, cancel := releaseContext(ctx)
		defer cancel()
		ctx = relCtx
	}
	return b.call(ctx, "NotifyPointerButton", b.session, map[string]dbus.Variant{}, int32(code), state)
}

func (b *portalInput) Scroll(ctx context.Context, direction string, amount int) error {
	axis := uint32(0)
	steps := int32(amount)
	switch direction {
	case "up":
		steps = -int32(amount)
	case "down":
	case "left":
		axis = 1
		steps = -int32(amount)
	case "right":
		axis = 1
	default:
		return fmt.Errorf("unknown scroll direction %q", direction)
	}
	return b.call(ctx, "NotifyPointerAxisDiscrete", b.session, map[string]dbus.Variant{}, axis, steps)
}

func (b *portalInput) Close(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	if b.conn != nil {
		relCtx, cancel := releaseContext(ctx)
		_ = b.conn.Object(portalDest, b.session).CallWithContext(relCtx, portalSessionIface+".Close", 0).Err
		cancel()
		_ = b.conn.Close()
		b.conn = nil
	}
	if b.platform != nil {
		b.platform.mu.Lock()
		b.platform.consent = "required"
		b.platform.portalErr = ""
		b.platform.mu.Unlock()
	}
	return nil
}

func portalButtonCode(button string) (uint32, bool) {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return 0x110, true
	case "right":
		return 0x111, true
	case "middle":
		return 0x112, true
	default:
		return 0, false
	}
}

func keyToKeysym(name string) (int32, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	switch key {
	case "ctrl", "control":
		return 0xffe3, true
	case "shift":
		return 0xffe1, true
	case "alt", "option":
		return 0xffe9, true
	case "super", "meta", "cmd", "command", "win":
		return 0xffeb, true
	case "return", "enter":
		return 0xff0d, true
	case "tab":
		return 0xff09, true
	case "escape", "esc":
		return 0xff1b, true
	case "space":
		return 0x20, true
	case "backspace":
		return 0xff08, true
	case "delete", "del":
		return 0xffff, true
	case "left":
		return 0xff51, true
	case "up":
		return 0xff52, true
	case "right":
		return 0xff53, true
	case "down":
		return 0xff54, true
	case "home":
		return 0xff50, true
	case "end":
		return 0xff57, true
	case "pageup", "page_up":
		return 0xff55, true
	case "pagedown", "page_down":
		return 0xff56, true
	case "insert":
		return 0xff63, true
	case "capslock", "caps_lock":
		return 0xffe5, true
	}
	if len(key) >= 2 && key[0] == 'f' {
		if n, err := strconv.Atoi(key[1:]); err == nil && n >= 1 && n <= 12 {
			return int32(0xffbe + n - 1), true
		}
	}
	runes := []rune(strings.TrimSpace(name))
	if len(runes) == 1 {
		r := runes[0]
		if r < 0x80 {
			return int32(r), true
		}
		return int32(0x01000000 | uint32(r)), true
	}
	return 0, false
}

// ---- X11 xdotool ----

type xdotoolBackend struct {
	display string
}

func runXdotool(ctx context.Context, display string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(nonNilContext(ctx), xdotoolTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "xdotool", args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+display)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if len(out) > 64<<10 {
		out = out[:64<<10]
	}
	return string(out), nil
}

func (b *xdotoolBackend) Key(ctx context.Context, key string, down bool) error {
	name, ok := xdotoolKeyName(key)
	if !ok {
		return fmt.Errorf("unknown key %q", key)
	}
	action := "keyup"
	if down {
		action = "keydown"
	} else {
		relCtx, cancel := releaseContext(ctx)
		defer cancel()
		ctx = relCtx
	}
	_, err := runXdotool(ctx, b.display, action, name)
	return err
}

func (b *xdotoolBackend) TypeText(ctx context.Context, text string) error {
	runes := []rune(text)
	for start := 0; start < len(runes); start += 512 {
		end := start + 512
		if end > len(runes) {
			end = len(runes)
		}
		if _, err := runXdotool(ctx, b.display, "type", "--delay", "0", "--", string(runes[start:end])); err != nil {
			return err
		}
	}
	return nil
}

func (b *xdotoolBackend) Move(ctx context.Context, x, y int) error {
	_, err := runXdotool(ctx, b.display, "mousemove", strconv.Itoa(x), strconv.Itoa(y))
	return err
}

func (b *xdotoolBackend) Button(ctx context.Context, button string, down bool) error {
	number, ok := xdotoolButtonNumber(button)
	if !ok {
		return fmt.Errorf("unknown button %q", button)
	}
	action := "mouseup"
	if down {
		action = "mousedown"
	} else {
		relCtx, cancel := releaseContext(ctx)
		defer cancel()
		ctx = relCtx
	}
	_, err := runXdotool(ctx, b.display, action, number)
	return err
}

func (b *xdotoolBackend) Scroll(ctx context.Context, direction string, amount int) error {
	button := ""
	switch direction {
	case "up":
		button = "4"
	case "down":
		button = "5"
	case "left":
		button = "6"
	case "right":
		button = "7"
	default:
		return fmt.Errorf("unknown scroll direction %q", direction)
	}
	_, err := runXdotool(ctx, b.display, "click", "--repeat", strconv.Itoa(amount), "--delay", "0", button)
	return err
}

func (b *xdotoolBackend) Close(context.Context) error { return nil }

func xdotoolKeyName(key string) (string, bool) {
	trimmed := strings.TrimSpace(key)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "ctrl", "control":
		return "ctrl", true
	case "shift":
		return "shift", true
	case "alt", "option":
		return "alt", true
	case "super", "meta", "cmd", "command", "win":
		return "super", true
	case "return", "enter":
		return "Return", true
	case "tab":
		return "Tab", true
	case "escape", "esc":
		return "Escape", true
	case "space":
		return "space", true
	case "backspace":
		return "BackSpace", true
	case "delete", "del":
		return "Delete", true
	case "left":
		return "Left", true
	case "up":
		return "Up", true
	case "right":
		return "Right", true
	case "down":
		return "Down", true
	case "home":
		return "Home", true
	case "end":
		return "End", true
	case "pageup", "page_up":
		return "Prior", true
	case "pagedown", "page_down":
		return "Next", true
	case "insert":
		return "Insert", true
	case "capslock", "caps_lock":
		return "Caps_Lock", true
	}
	if len(lower) >= 2 && len(lower) <= 3 && lower[0] == 'f' {
		if n, err := strconv.Atoi(lower[1:]); err == nil && n >= 1 && n <= 12 {
			return "F" + strconv.Itoa(n), true
		}
	}
	runes := []rune(trimmed)
	if len(runes) == 1 && runes[0] >= 0x20 && runes[0] <= 0x7e {
		return string(runes[0]), true
	}
	return "", false
}

func xdotoolButtonNumber(button string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return "1", true
	case "middle":
		return "2", true
	case "right":
		return "3", true
	default:
		return "", false
	}
}

func readX11Screen(ctx context.Context, display string) (screenSnapshot, error) {
	out, err := runXdotool(ctx, display, "search", "--onlyvisible", "--name", ".*")
	if err != nil {
		return screenSnapshot{}, fmt.Errorf("x11 window enumeration failed: %w", err)
	}
	ids, err := parseWindowIDs(out, x11MaxWindows)
	if err != nil {
		return screenSnapshot{}, err
	}
	if len(ids) == 0 {
		return screenSnapshot{}, nil
	}
	activeOut, err := runXdotool(ctx, display, "getactivewindow")
	if err != nil {
		return screenSnapshot{}, fmt.Errorf("x11 active window query failed: %w", err)
	}
	activeID, err := strconv.Atoi(strings.TrimSpace(activeOut))
	if err != nil || activeID <= 0 {
		return screenSnapshot{}, errors.New("x11 active window id is invalid")
	}
	snapshot := screenSnapshot{}
	activeSeen := false
	for i, id := range ids {
		titleOut, err := runXdotool(ctx, display, "getwindowname", strconv.Itoa(id))
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("x11 window title query failed for window %d: %w", id, err)
		}
		title := strings.TrimSpace(titleOut)
		pidOut, err := runXdotool(ctx, display, "getwindowpid", strconv.Itoa(id))
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("x11 window pid query failed for window %d: %w", id, err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(pidOut))
		if err != nil || pid <= 0 {
			return screenSnapshot{}, fmt.Errorf("x11 window %d has no valid pid", id)
		}
		geomOut, err := runXdotool(ctx, display, "getwindowgeometry", "--shell", strconv.Itoa(id))
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("x11 window geometry query failed for window %d: %w", id, err)
		}
		x, y, width, height, err := parseShellGeometry(geomOut)
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("x11 window %d geometry invalid: %w", id, err)
		}
		appName, err := processName(pid)
		if err != nil {
			return screenSnapshot{}, fmt.Errorf("x11 window %d process name failed: %w", id, err)
		}
		if id == activeID {
			activeSeen = true
		}
		zIndex := len(ids) - i
		bounds := &proto.PersonaControlScreenRect{
			X:      float64(x),
			Y:      float64(y),
			Width:  float64(width),
			Height: float64(height),
		}
		snapshot.Windows = append(snapshot.Windows, proto.PersonaControlScreenWindow{
			WindowID: id,
			AppName:  appName,
			Title:    title,
			PID:      pid,
			OnScreen: true,
			Bounds:   bounds,
			Layer:    0,
			ZIndex:   &zIndex,
		})
	}
	if !activeSeen {
		return screenSnapshot{}, errors.New("x11 active window is not in the visible window list")
	}
	seen := make(map[int]int, len(snapshot.Windows))
	for _, window := range snapshot.Windows {
		if index, ok := seen[window.PID]; ok {
			if window.WindowID == activeID {
				snapshot.Apps[index].Active = true
			}
			continue
		}
		name := strings.TrimSpace(window.AppName)
		if name == "" {
			name = strings.TrimSpace(window.Title)
		}
		if name == "" {
			return screenSnapshot{}, fmt.Errorf("x11 window %d has no identifiable application", window.WindowID)
		}
		seen[window.PID] = len(snapshot.Apps)
		snapshot.Apps = append(snapshot.Apps, proto.PersonaControlScreenApp{
			Name:    name,
			Bundle:  name,
			PID:     window.PID,
			Running: true,
			Active:  window.WindowID == activeID,
		})
	}
	return snapshot, nil
}

func parseWindowIDs(out string, limit int) ([]int, error) {
	fields := strings.Fields(out)
	if len(fields) > limit {
		return nil, fmt.Errorf("x11 window list truncated: %d windows exceed limit %d", len(fields), limit)
	}
	ids := make([]int, 0, len(fields))
	for _, field := range fields {
		id, err := strconv.Atoi(field)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("x11 window id %q is invalid", field)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func parseShellGeometry(out string) (x, y, width, height int, err error) {
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return 0, 0, 0, 0, fmt.Errorf("invalid geometry line %q", line)
		}
		key = strings.TrimSpace(key)
		switch key {
		case "X", "Y", "WIDTH", "HEIGHT":
			n, convErr := strconv.Atoi(strings.TrimSpace(value))
			if convErr != nil {
				return 0, 0, 0, 0, fmt.Errorf("invalid geometry %s", key)
			}
			switch key {
			case "X":
				x = n
			case "Y":
				y = n
			case "WIDTH":
				width = n
			case "HEIGHT":
				height = n
			}
			seen[key] = true
		}
	}
	for _, key := range []string{"X", "Y", "WIDTH", "HEIGHT"} {
		if !seen[key] {
			return 0, 0, 0, 0, fmt.Errorf("geometry is missing %s", key)
		}
	}
	return x, y, width, height, nil
}

func processNameFromCmdline(raw []byte) string {
	arg := string(raw)
	if idx := strings.IndexByte(arg, 0); idx >= 0 {
		arg = arg[:idx]
	}
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return ""
	}
	base := filepath.Base(arg)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func processName(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("pid is invalid")
	}
	if file, err := os.Open(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		raw, readErr := io.ReadAll(io.LimitReader(file, 4096))
		_ = file.Close()
		if readErr == nil {
			if name := processNameFromCmdline(raw); name != "" {
				return name, nil
			}
		}
	}
	file, err := os.Open(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "", err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 256))
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(raw))
	if name == "" {
		return "", errors.New("process name is empty")
	}
	return name, nil
}
