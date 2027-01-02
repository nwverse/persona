// Package linuxcontrol implements the Linux side of the first-party persona_native control backend: an in-process
// control_protocol_version 1 helper speaking AT-SPI2 semantic trees and XDG Desktop Portal RemoteDesktop or X11
// input. The package exposes a Host that nodecua dials through the existing ControlHostBridge seam, so the node's
// single-writer arbiter, lease and epoch enforcement, protected-app checks, secret-fill guard and batch executor are
// reused unchanged. The protocol, tree, input and protection logic is pure Go and testable without a desktop session;
// real D-Bus, portal and X11 probing lives behind the linux build tag.
//
//persona:layer application
package linuxcontrol

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// protocolVersion is the control_protocol_version the helper hello advertises.
	protocolVersion = 1
	// backendName is always persona_native for this backend.
	backendName = "persona_native"
	// statusProbeTimeout bounds capability probes so status never stalls on a missing bus or portal.
	statusProbeTimeout = 800 * time.Millisecond
	// requestTimeout bounds one helper request so a stalled platform call cannot hold the connection forever.
	requestTimeout = 5 * time.Second
)

// Control refusal codes shared with nodecua's control client and arbiter.
const (
	codeUnavailable     = "control_unavailable"
	codeProtected       = "protected_app"
	codeStaleEpoch      = "stale_lease_epoch"
	codeLeaseBusy       = "lease_busy"
	codeApprovalStale   = "approval_revision_mismatch"
	codeTreeStale       = "tree_revision_mismatch"
	codeTargetMismatch  = "target_mismatch"
	codeInvalidRequest  = "invalid_request"
	codeElementNotFound = "element_not_found"
	codeHumanPreempted  = "human_preempted"
)

// errUnavailable means the Linux backend cannot serve control on this host: no graphical session, no input tool,
// no accessibility bus, or an unapproved portal session. Callers map it to a typed control_unavailable refusal.
var errUnavailable = errors.New("linux native control is unavailable")

// errConsentDenied means the XDG Desktop Portal RemoteDesktop session was denied or cancelled by the user.
var errConsentDenied = errors.New("desktop portal remote desktop consent was denied")

// errProtected means the target or screen is protected and must never receive input.
var errProtected = errors.New("protected screen or window")

// target identifies the application, process and window a control request acts on.
type target struct {
	App      string
	PID      int
	WindowID int
}

// capabilities is the side-effect-free Linux control capability report used by ControlStatus.
type capabilities struct {
	Available      bool
	DisplayBackend string // wayland-portal | x11 | unavailable
	Accessibility  string // granted | missing | unknown
	Consent        string // required | granted | denied | unavailable | not_required
	LastError      string
}

// platform is the testable seam to the Linux runtime: accessibility tree, screen snapshot, lock state and input.
// Implementations must not mutate the desktop from capabilities. The real implementation lives in platform_linux.go;
// unit tests inject a deterministic fake.
type platform interface {
	capabilities(ctx context.Context) capabilities
	Tree(ctx context.Context, target target) (treeSnapshot, error)
	Screen(ctx context.Context) (screenSnapshot, error)
	Lock(ctx context.Context) (lockState, error)
	Input(ctx context.Context) (inputBackend, error)
	WatchHumanInput(ctx context.Context, onHuman func()) error
}

// unavailablePlatform is the non-Linux and nil-platform fallback: every operation fails closed with a typed error.
type unavailablePlatform struct{}

func (unavailablePlatform) capabilities(context.Context) capabilities {
	return capabilities{
		Available:      false,
		DisplayBackend: "unavailable",
		Accessibility:  "unknown",
		Consent:        "unavailable",
		LastError:      "linux native control is unavailable on this platform",
	}
}

func (unavailablePlatform) Tree(context.Context, target) (treeSnapshot, error) {
	return treeSnapshot{}, errUnavailable
}

func (unavailablePlatform) Screen(context.Context) (screenSnapshot, error) {
	return screenSnapshot{}, errUnavailable
}

func (unavailablePlatform) Lock(context.Context) (lockState, error) {
	return lockState{}, errUnavailable
}

func (unavailablePlatform) Input(context.Context) (inputBackend, error) {
	return nil, errUnavailable
}

func (unavailablePlatform) WatchHumanInput(context.Context, func()) error {
	return errUnavailable
}

// Host is the Linux persona_native control host. It implements the node's DialControl and ControlAvailable seams and
// shares one protocol server across reconnects, matching a long-lived helper process.
type Host struct {
	platform platform
	mu       sync.Mutex
	server   *server
}

// NewHost builds the default host backed by the platform's real Linux runtime (or the unavailable fallback on other
// operating systems).
func NewHost() *Host { return newHostWithPlatform(newDefaultPlatform()) }

// newHostWithPlatform builds a host over an explicit platform seam; nil selects the fail-closed unavailable platform.
func newHostWithPlatform(p platform) *Host {
	if p == nil {
		p = unavailablePlatform{}
	}
	return &Host{platform: p}
}

// ControlAvailable reports whether the host can currently serve persona_native control without acting on the desktop.
func (h *Host) ControlAvailable(ctx context.Context) bool {
	return h.ControlStatus(ctx).Available
}

// ControlStatus reports Linux capabilities and consent state without side effects. It never starts a portal session
// or injects input; it only inspects environment readiness and read-only accessibility availability.
func (h *Host) ControlStatus(ctx context.Context) proto.PersonaControlStatus {
	probeCtx, cancel := context.WithTimeout(nonNilContext(ctx), statusProbeTimeout)
	defer cancel()
	caps := h.platform.capabilities(probeCtx)
	return proto.PersonaControlStatus{
		Available:       caps.Available,
		Backend:         backendName,
		ProtocolVersion: protocolVersion,
		Accessibility:   caps.Accessibility,
		Arbiter:         "idle",
		DisplayBackend:  proto.PersonaDisplayBackend(caps.DisplayBackend),
		Consent:         proto.PersonaConsentState(caps.Consent),
		LastError:       proto.PersonaControlError(caps.LastError),
	}
}

// DialControl opens one in-process control_protocol_version 1 connection to the shared server. When the host cannot
// serve control (headless, missing input tool, or denied/unavailable portal), it returns a typed errUnavailable so the
// node maps the call to control_unavailable instead of acting.
func (h *Host) DialControl(ctx context.Context) (net.Conn, error) {
	probeCtx, cancel := context.WithTimeout(nonNilContext(ctx), statusProbeTimeout)
	caps := h.platform.capabilities(probeCtx)
	cancel()
	if !caps.Available {
		reason := caps.LastError
		if reason == "" {
			reason = errUnavailable.Error()
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, reason)
	}
	h.mu.Lock()
	if h.server == nil {
		h.server = newServer(h.platform)
	}
	srv := h.server
	h.mu.Unlock()
	serverConn, clientConn := net.Pipe()
	go srv.serveConn(serverConn)
	return clientConn, nil
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
