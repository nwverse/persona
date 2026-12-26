package desktop

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// This file sinks the Claude Desktop *send through the app* open-and-wait
// state machine that used to live in internal/node/claudedesktop_open.go. The
// node adapter owns the process/peer probes and the send/refusal effects; the
// orchestrator owns the deadline, the inbox-grace anchor and the readiness
// decision, all driven through an injectable clock.

// DesktopOpenProbe is the set of facts about the claude the app started for a
// session that the readiness decision needs. Unexported fields keep the type
// off the exported-record baseline.
type DesktopOpenProbe struct {
	live          bool
	pluginInput   bool
	peerKnown     bool
	peerReachable bool
	inboxExists   bool
}

// desktopOpenWait bounds the wait for the app to start the session's claude and
// its input route; desktopInboxGrace is how long a claude seen without an inbox
// is given to name one before it is taken for one that has none.
var (
	desktopOpenWait   = 30 * time.Second
	desktopInboxGrace = 3 * time.Second
)

// DefaultOpenWait returns the active wait bound for the desktop app to open a session.
func DefaultOpenWait() time.Duration { return desktopOpenWait }

// DefaultInboxGrace returns how long a started claude without an inbox is given before refusal.
func DefaultInboxGrace() time.Duration { return desktopInboxGrace }

// OverrideOpenWaitsForTest overrides the desktop open wait and inbox grace durations for tests.
func OverrideOpenWaitsForTest(open, grace time.Duration) func() {
	oldOpen, oldGrace := desktopOpenWait, desktopInboxGrace
	desktopOpenWait, desktopInboxGrace = open, grace
	return func() { desktopOpenWait, desktopInboxGrace = oldOpen, oldGrace }
}

// NewDesktopOpenProbe builds a probe from the node adapter's peer/process view.
func NewDesktopOpenProbe(live, pluginInput, peerKnown, peerReachable, inboxExists bool) DesktopOpenProbe {
	return DesktopOpenProbe{
		live: live, pluginInput: pluginInput, peerKnown: peerKnown,
		peerReachable: peerReachable, inboxExists: inboxExists,
	}
}

// DesktopOpenPort is the node capability surface the open flow depends on.
type DesktopOpenPort interface {
	// Routing gate and index/state.
	Scoped() bool
	OpensEnabled() bool
	Index() ClaudeDesktopIndex
	StateAvailable() bool
	StateLoaded(ctx context.Context) error
	StateGet(id string) (DesktopNewState, bool)

	// Clock and timing knobs (read live).
	Clock() DesktopClock
	OpenTimeout() time.Duration
	InboxGrace() time.Duration

	// Ownership/safety and native import/open.
	OwnerDelivery(ctx context.Context) bool
	SafeSlash(text string) bool
	EnsureImport(ctx context.Context, id string) error
	OpenLink(ctx context.Context, link string) error

	// Process/peer probe and delivery.
	ProbeOutside(cur string) DesktopOpenProbe
	TransferSettings(oldID, newID string)
	SendOutside(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error)
	OutsideExists(id string) bool

	// Refusals stay node-built (rpc codes/messages).
	OpenElsewhereRefusal(id string) error
	PeerCommandRefusal() error
	OpenTimeoutRefusal() error
	PeerUnreachableRefusal() error
	PeerUnsupportedRefusal() error

	// Logging.
	Logf(format string, args ...any)
}

// DesktopOpenFlow runs the send-through-desktop-app state machine.
type DesktopOpenFlow struct {
	port  DesktopOpenPort
	clock DesktopClock
}

// NewDesktopOpenFlow builds the flow for a node adapter.
func NewDesktopOpenFlow(port DesktopOpenPort) *DesktopOpenFlow {
	return &DesktopOpenFlow{port: port, clock: port.Clock()}
}

// setClock overrides the clock (tests only).
func (f *DesktopOpenFlow) setClock(c DesktopClock) { f.clock = c }

// desktopOpenTranscript resolves the transcript the app's session local runs
// now by its entry; id when no entry names it.
func desktopOpenTranscript(index ClaudeDesktopIndex, local, id string) string {
	for t, a := range index.About {
		if a.Local == local {
			return t
		}
	}
	return id
}

// desktopOpenReadiness is the pure readiness/grace decision. It returns whether
// the opened claude is ready to send and the (possibly updated) no-inbox anchor.
//
// The app-started claude is ready when the owner's plugin input works; without
// that, a known peer with a reachable inbox is ready. A running claude with no
// peer at all is given InboxGrace once to name an inbox, after which it is
// treated as an older Claude Code and the message is sent (and refused below).
func desktopOpenReadiness(probe DesktopOpenProbe, owner, slash bool, anchor time.Time, now time.Time, grace time.Duration) (ready bool, nextAnchor time.Time) {
	if !probe.live {
		return false, anchor
	}
	ready = owner && probe.pluginInput
	if slash || ready {
		return ready, anchor
	}
	switch {
	case probe.peerKnown:
		return probe.peerReachable && probe.inboxExists, anchor
	case anchor.IsZero():
		return false, now
	case now.Sub(anchor) >= grace:
		return true, anchor
	default:
		return false, anchor
	}
}

// SendThrough sends text to session id through the desktop app when its index
// or persisted launcher owns it and nothing runs it. Desktop failures are
// handled refusals, so a retry never starts a terminal claude against the
// app's transcript.
func (f *DesktopOpenFlow) SendThrough(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	// A scoped node's home may still be the user's real home. Its own offline
	// sessions continue through the regular route; never inspect or open the
	// user's desktop sessions while deciding that route.
	if f.port.Scoped() || !f.port.OpensEnabled() {
		return false, nil
	}
	local := f.port.Index().About[id].Local
	if local == "" {
		if !f.port.StateAvailable() {
			return false, nil
		}
		if err := f.port.StateLoaded(ctx); err != nil {
			return true, err
		}
		state, ok := f.port.StateGet(id)
		if !ok || state.Launcher() != DesktopLauncherName {
			return false, nil
		}
	}
	if r := f.port.OpenElsewhereRefusal(id); r != nil {
		return true, r
	}
	slash := strings.HasPrefix(strings.TrimSpace(text), "/")
	owner := f.port.OwnerDelivery(ctx)
	if slash && (!f.port.SafeSlash(text) || !owner || len(images) > 0) {
		// Only safe commands from the owner may try the app's native plugin input after opening.
		return true, f.port.PeerCommandRefusal()
	}
	if local == "" {
		if err := f.port.EnsureImport(ctx, id); err != nil {
			return true, err
		}
		local = f.port.Index().About[id].Local
		if local == "" {
			return true, f.port.OpenTimeoutRefusal()
		}
	}
	if err := f.port.OpenLink(ctx, sessionLink(local)); err != nil {
		f.port.Logf("send %s: could not ask the desktop app to open it: %v", id, err)
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, f.port.OpenTimeoutRefusal()
	}
	deadline := f.clock.Now().Add(f.port.OpenTimeout())
	var noInbox time.Time
	var ready bool
	lastLive := false
	for {
		// The app may go on in a new transcript as it opens the session: the one its entry names now.
		cur := desktopOpenTranscript(f.port.Index(), local, id)
		probe := f.port.ProbeOutside(cur)
		lastLive = probe.live
		if probe.live {
			ready, noInbox = desktopOpenReadiness(probe, owner, slash, noInbox, f.clock.Now(), f.port.InboxGrace())
			if ready {
				if cur != id {
					f.port.Logf("send %s: the desktop app went on in %s", id, cur)
					f.port.TransferSettings(id, cur)
				}
				return f.sendOpened(ctx, cur, text, images)
			}
		}
		if f.clock.Now().After(deadline) {
			if slash && lastLive {
				return true, f.port.PeerCommandRefusal()
			}
			f.port.Logf("send %s: the desktop app did not start it within %s", id, f.port.OpenTimeout())
			return true, f.port.OpenTimeoutRefusal()
		}
		if err := f.clock.Sleep(ctx, desktopOpenPoll); err != nil {
			return true, err
		}
	}
}

// sendOpened sends to the claude the app started for session id; the refusal
// says why when there is none to send to.
func (f *DesktopOpenFlow) sendOpened(ctx context.Context, id, text string, images []proto.Image) (bool, error) {
	f.port.Logf("send %s: opened in the desktop app", id)
	if handled, err := f.port.SendOutside(ctx, id, text, images); handled {
		return true, err
	}
	if !f.port.OutsideExists(id) {
		return true, f.port.PeerUnreachableRefusal() // it was there, and is gone
	}
	return true, f.port.PeerUnsupportedRefusal()
}

// WentOnTranscript is the pure core of desktopWentOn: the transcript the
// desktop app's session runs now when that session went on from id and is
// unarchived. openElsewhere reports whether a claude already has id open.
func DesktopOpenWentOnTranscript(index ClaudeDesktopIndex, id string, alreadyWentOn bool, openElsewhere func(id string) bool) string {
	if alreadyWentOn {
		return ""
	}
	for _, s := range index.Earlier[id] {
		if !s.Archived {
			if openElsewhere(id) {
				return ""
			}
			return s.Transcript
		}
	}
	return ""
}
