package node

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// The pty session host, its cursor bookkeeping and its pane stream live in termhost/herdr. These aliases and the
// constructor keep the node's handover wiring and the package's white-box tests on the same names; herdrPanes below is
// the narrow PaneSource adapter over the node's herdr host.
type herdrSessionHost = termherdr.SessionHost

type herdrPaneSource = termherdr.PaneSource

type herdrPaneBlob = termherdr.PaneBlob

func newHerdrSessionHost(src herdrPaneSource) *herdrSessionHost {
	return termherdr.NewSessionHost(src)
}

// herdrPanes is herdrPaneSource over the node's herdr host and the named sessions it drives.
type herdrPanes struct{ h *herdrHost }

func (p herdrPanes) AgentPanes(ctx context.Context) ([]host.Agent, error) { return p.h.Agents(ctx) }

func (p herdrPanes) OwnSession() string { return p.h.OwnSession() }

// PaneShell takes a pane of a named session that stopped for a pane herdr no longer has.
func (p herdrPanes) PaneShell(ctx context.Context, pane string) (int, string, bool, error) {
	t, err := p.h.Target(ctx, pane)
	if errors.Is(err, errNoSuchSession) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	pid, _, err := t.Client().PaneShellProcesses(ctx, t.PaneID())
	if herdr.IsErrorCode(err, "pane_not_found") {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return pid, t.Client().ServerID(), true, nil
}

func (p herdrPanes) Observe(ctx context.Context, pane string, fn func(host.Frame)) error {
	ref := host.PaneRef{Kind: host.Herdr, ID: pane}
	cols, rows, err := p.h.PaneSize(ctx, ref)
	if err != nil {
		return err
	}
	return p.h.Observe(ctx, ref, cols, rows, fn)
}

func (p herdrPanes) SendText(ctx context.Context, pane, text string) error {
	return p.h.SendText(ctx, host.PaneRef{Kind: host.Herdr, ID: pane}, text)
}

func (p herdrPanes) ClosePane(ctx context.Context, pane string) error {
	t, err := p.h.Target(ctx, pane)
	if err != nil {
		return err
	}
	return t.Client().PaneClose(ctx, t.PaneID())
}

// PTYHandoverSupported: this image lists herdr panes in its handover snapshots and takes them over from one
// (node-update-check's pty_handover).
const PTYHandoverSupported = true

// handoverTargetPTY: the image the next hot exit hands over to said pty_handover, so the snapshot it writes may list
// herdr panes. An image that did not say (an older one, a downgrade) would find no host for them and fail to take the
// headless sessions over with them.
var handoverTargetPTY atomic.Bool

// SetHandoverTargetPTY records whether the image the next hot exit hands over to takes herdr panes over (its
// node-update-check's pty_handover). The resident's reload sets it from the replacement's check before it arms the exit.
func SetHandoverTargetPTY(ok bool) { handoverTargetPTY.Store(ok) }

// Only the terminal host must survive until a resident hot exit.
var handoverHerdr atomic.Pointer[herdrHost]

// handoverHerdr is n's herdr host, nil when n drives no herdr.
func (n *Node) handoverHerdr() *herdrHost {
	if n == nil || n.hosts == nil {
		return nil
	}
	h, _ := n.hosts.Get(host.Herdr).(*herdrHost)
	return h
}

func exitHerdr(procs []*assistantProc) *herdrHost {
	for _, p := range procs {
		if owner := p.owner.Load(); owner != nil {
			return owner.handoverHerdr()
		}
	}
	return handoverHerdr.Load()
}

// handoverSessionHosts is the one registration point of the session hosts a handover coordinator lists: the stdio
// host first, then the pty host when there is one (nil: the node drives no herdr).
func handoverSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost) []sessionhost.Host {
	if pty == nil {
		return []sessionhost.Host{stdio}
	}
	return []sessionhost.Host{stdio, pty}
}

// ptyHostOver is the pty host over herdrs, nil when there is no herdr host. optional is the writing side's: a herdr
// that does not answer holds no panes.
func ptyHostOver(herdrs *herdrHost, optional bool) *herdrSessionHost {
	if herdrs == nil {
		return nil
	}
	pty := newHerdrSessionHost(herdrPanes{h: herdrs})
	pty.SetOptional(optional)
	return pty
}

// handoverWriteHosts are the hosts of a coordinator that writes a snapshot (a hot exit's Run): the pty host only
// when the image it hands over to takes herdr panes over (handoverTargetPTY), so it never writes an entry that image
// has no host for.
func handoverWriteHosts(stdio sessionhost.Host, herdr *herdrHost) []sessionhost.Host {
	target := handoverTargetPTY.Load()
	if !target {
		return writeSessionHosts(stdio, nil, false)
	}
	return writeSessionHosts(stdio, ptyHostOver(herdr, true), target)
}

// handoverReadHosts are the hosts of a coordinator that takes a written snapshot over (Resume, TakeBack):
// readSessionHosts over n's herdr.
func handoverReadHosts(stdio sessionhost.Host, snap sessionhost.Snapshot, herdr *herdrHost) []sessionhost.Host {
	if !snapshotListsHerdr(snap) {
		return handoverSessionHosts(stdio, nil)
	}
	return readSessionHosts(stdio, ptyHostOver(herdr, false), snap)
}

// readSessionHosts lists pty only when snap lists herdr panes. A snapshot an image without the pty host wrote lists
// none, and the panes herdr holds are then not this handover's: verifying them would find them unexpected.
func readSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost, snap sessionhost.Snapshot) []sessionhost.Host {
	if !snapshotListsHerdr(snap) {
		pty = nil
	}
	return handoverSessionHosts(stdio, pty)
}

// writeSessionHosts lists pty only when targetPTY: the image the snapshot is for takes herdr panes over.
func writeSessionHosts(stdio sessionhost.Host, pty *herdrSessionHost, targetPTY bool) []sessionhost.Host {
	if !targetPTY {
		pty = nil
	}
	return handoverSessionHosts(stdio, pty)
}

// snapshotListsHerdr: snap has an entry the pty host holds.
func snapshotListsHerdr(snap sessionhost.Snapshot) bool {
	return slices.ContainsFunc(append(slices.Clone(snap.Entries), snap.Companions...), isPTYEntry)
}

// isPTYEntry: e is held by the pty host (a herdr pane). Taking it over only checks the pane and closes the stream;
// it is never rebuilt as a headless runtime nor released by the stdio host.
func isPTYEntry(e sessionhost.Hosted) bool { return e.HostImpl.Kind() == sessionhost.KindPTY }
