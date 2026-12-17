package classic

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdr"
)

// PIDNSState is the closed set of how a peer process's PID namespace relates
// to this node's own. It is a struct value rather than a named integer so no
// caller can convert another integer into a state or do arithmetic on one; the
// three values below are the only valid states. The zero value is no relation
// and classify never returns it.
type PIDNSState struct{ kind uint8 }

var (
	// PIDNSSame is the peer confirmed in this node's own PID namespace.
	PIDNSSame = PIDNSState{kind: 1}
	// PIDNSForeign is the peer confirmed in a different, inspectable namespace.
	PIDNSForeign = PIDNSState{kind: 2}
	// PIDNSUnknown means the namespace could not be determined.
	PIDNSUnknown = PIDNSState{kind: 3}
)

// Deps are the Node/platform capabilities the classic driver needs but cannot
// own: the platform process scan, PID-namespace translation and the Windows
// PowerShell guard. Every field is optional; a nil port gets the portable
// default (same namespace, identity translation, no Windows guard), which is
// what the non-Linux node and the package tests use.
type Deps struct {
	// ProcLister scans the host process table as typed projections.
	ProcLister hostproc.Lister
	// ClassifyPIDNS reports the namespace relation of a peer host PID.
	ClassifyPIDNS func(peerPID int) (PIDNSState, string)
	// TranslatePIDs maps herdr-reported container PIDs to host PIDs.
	TranslatePIDs func(c *herdr.Client, pids []int) []int
	// TranslatePID maps one PID, returning ok=false when unavailable.
	TranslatePID func(c *herdr.Client, pid int) (int, bool)
	// WindowsGuard applies/verifies the PowerShell 7 configuration before a
	// pane is created; nil is a no-op (also on non-Windows).
	WindowsGuard func(ctx context.Context, c *herdr.Client) error
}

// Option configures a Host.
type Option func(*Host)

// WithProcLister injects the platform process scan.
func WithProcLister(l hostproc.Lister) Option {
	return func(h *Host) { h.ListProcs = l }
}

func (d Deps) classifyPIDNS(peerPID int) (PIDNSState, string) {
	if d.ClassifyPIDNS != nil {
		return d.ClassifyPIDNS(peerPID)
	}
	return PIDNSSame, ""
}

func (d Deps) translatePIDs(c *herdr.Client, pids []int) []int {
	if d.TranslatePIDs != nil {
		return d.TranslatePIDs(c, pids)
	}
	return append([]int(nil), pids...)
}

func (d Deps) translatePID(c *herdr.Client, pid int) (int, bool) {
	if d.TranslatePID != nil {
		return d.TranslatePID(c, pid)
	}
	if pid <= 0 {
		return 0, false
	}
	return pid, true
}

func (d Deps) windowsGuard(ctx context.Context, c *herdr.Client) error {
	if d.WindowsGuard != nil {
		return d.WindowsGuard(ctx, c)
	}
	return nil
}
