package desktop

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type stubOpenPort struct {
	scoped       bool
	opensEnabled bool
	t            *testing.T
}

func (p stubOpenPort) Scoped() bool       { return p.scoped }
func (p stubOpenPort) OpensEnabled() bool { return p.opensEnabled }
func (p stubOpenPort) Index() ClaudeDesktopIndex {
	p.t.Fatal("scoped or disabled open flow must never inspect desktop index")
	return ClaudeDesktopIndex{}
}
func (p stubOpenPort) StateAvailable() bool {
	p.t.Fatal("scoped or disabled open flow must never inspect node state")
	return false
}
func (p stubOpenPort) StateLoaded(context.Context) error          { return nil }
func (p stubOpenPort) StateGet(string) (DesktopNewState, bool)    { return DesktopNewState{}, false }
func (p stubOpenPort) Clock() DesktopClock                        { return DesktopRealClock{} }
func (p stubOpenPort) OpenTimeout() time.Duration                 { return time.Second }
func (p stubOpenPort) InboxGrace() time.Duration                  { return time.Second }
func (p stubOpenPort) OwnerDelivery(context.Context) bool         { return false }
func (p stubOpenPort) SafeSlash(string) bool                      { return false }
func (p stubOpenPort) EnsureImport(context.Context, string) error { return nil }
func (p stubOpenPort) OpenLink(context.Context, string) error {
	p.t.Fatal("scoped or disabled open flow must never open desktop link")
	return nil
}
func (p stubOpenPort) ProbeOutside(string) DesktopOpenProbe { return DesktopOpenProbe{} }
func (p stubOpenPort) TransferSettings(string, string)      {}
func (p stubOpenPort) SendOutside(context.Context, string, string, []proto.Image) (bool, error) {
	return false, nil
}
func (p stubOpenPort) OutsideExists(string) bool         { return false }
func (p stubOpenPort) OpenElsewhereRefusal(string) error { return nil }
func (p stubOpenPort) PeerCommandRefusal() error         { return nil }
func (p stubOpenPort) OpenTimeoutRefusal() error         { return nil }
func (p stubOpenPort) PeerUnreachableRefusal() error     { return nil }
func (p stubOpenPort) PeerUnsupportedRefusal() error     { return nil }
func (p stubOpenPort) Logf(string, ...any)               {}

func TestDesktopOpenFlowScopedOrDisabledNeverInspectsOrOpens(t *testing.T) {
	for _, tc := range []struct {
		name         string
		scoped       bool
		opensEnabled bool
	}{
		{name: "scoped", scoped: true, opensEnabled: true},
		{name: "opens disabled", scoped: false, opensEnabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := NewDesktopOpenFlow(stubOpenPort{scoped: tc.scoped, opensEnabled: tc.opensEnabled, t: t})
			handled, err := flow.SendThrough(context.Background(), "aaaaaaaa-0000-4000-8000-000000000001", "continue", nil)
			if handled || err != nil {
				t.Fatalf("SendThrough = (%v, %v), want (false, nil)", handled, err)
			}
		})
	}
}

func TestDesktopOpenTranscript(t *testing.T) {
	const (
		local   = "local_aaaaaaaa-0000-4000-8000-000000000001"
		initial = "aaaaaaaa-0000-4000-8000-000000000001"
		moved   = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	idx := ClaudeDesktopIndex{
		About: map[string]ClaudeDesktopAbout{
			moved: {Local: local},
		},
	}
	if got := desktopOpenTranscript(idx, local, initial); got != moved {
		t.Fatalf("desktopOpenTranscript = %q, want %q", got, moved)
	}
	if got := desktopOpenTranscript(ClaudeDesktopIndex{}, local, initial); got != initial {
		t.Fatalf("desktopOpenTranscript fallback = %q, want %q", got, initial)
	}
}

func TestDesktopOpenWentOnTranscript(t *testing.T) {
	const (
		oldID = "aaaaaaaa-0000-4000-8000-000000000001"
		curID = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	idx := ClaudeDesktopIndex{
		Earlier: map[string][]ClaudeDesktopNow{
			oldID: {
				{Transcript: "aaaaaaaa-0000-4000-8000-000000000099", Archived: true},
				{Transcript: curID, Archived: false},
			},
		},
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, false, func(string) bool { return false }); got != curID {
		t.Fatalf("went on = %q, want %q", got, curID)
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, true, func(string) bool { return false }); got != "" {
		t.Fatalf("already went on = %q, want empty", got)
	}
	if got := DesktopOpenWentOnTranscript(idx, oldID, false, func(string) bool { return true }); got != "" {
		t.Fatalf("open elsewhere = %q, want empty", got)
	}
	archivedOnly := ClaudeDesktopIndex{
		Earlier: map[string][]ClaudeDesktopNow{
			oldID: {{Transcript: curID, Archived: true}},
		},
	}
	if got := DesktopOpenWentOnTranscript(archivedOnly, oldID, false, func(string) bool { return false }); got != "" {
		t.Fatalf("archived successor = %q, want empty", got)
	}
}

func TestOverrideOpenWaitsForTest(t *testing.T) {
	origOpen, origGrace := DefaultOpenWait(), DefaultInboxGrace()
	restore := OverrideOpenWaitsForTest(2*time.Second, 250*time.Millisecond)
	if DefaultOpenWait() != 2*time.Second || DefaultInboxGrace() != 250*time.Millisecond {
		t.Fatalf("overridden waits = (%v, %v)", DefaultOpenWait(), DefaultInboxGrace())
	}
	restore()
	if DefaultOpenWait() != origOpen || DefaultInboxGrace() != origGrace {
		t.Fatalf("restored waits = (%v, %v), want (%v, %v)", DefaultOpenWait(), DefaultInboxGrace(), origOpen, origGrace)
	}
}

type scriptOpenPort struct {
	stubOpenPort
	clock          *scriptClock
	openTimeout    time.Duration
	inboxGrace     time.Duration
	indexFn        func() ClaudeDesktopIndex
	probeFn        func(cur string) DesktopOpenProbe
	openLinkErr    error
	openedLinks    []string
	transferred    [][2]string
	sentID         string
	sentHandled    bool
	sentErr        error
	outsideExists  bool
	ownerDelivery  bool
	safeSlash      bool
	errCommand     error
	errTimeout     error
	errUnreachable error
	errUnsupported error
}

func (p *scriptOpenPort) Index() ClaudeDesktopIndex          { return p.indexFn() }
func (p *scriptOpenPort) Clock() DesktopClock                { return p.clock }
func (p *scriptOpenPort) OpenTimeout() time.Duration         { return p.openTimeout }
func (p *scriptOpenPort) InboxGrace() time.Duration          { return p.inboxGrace }
func (p *scriptOpenPort) OwnerDelivery(context.Context) bool { return p.ownerDelivery }
func (p *scriptOpenPort) SafeSlash(string) bool              { return p.safeSlash }
func (p *scriptOpenPort) OpenLink(_ context.Context, l string) error {
	p.openedLinks = append(p.openedLinks, l)
	return p.openLinkErr
}
func (p *scriptOpenPort) ProbeOutside(cur string) DesktopOpenProbe { return p.probeFn(cur) }
func (p *scriptOpenPort) TransferSettings(oldID, newID string) {
	p.transferred = append(p.transferred, [2]string{oldID, newID})
}
func (p *scriptOpenPort) SendOutside(_ context.Context, id, _ string, _ []proto.Image) (bool, error) {
	p.sentID = id
	return p.sentHandled, p.sentErr
}
func (p *scriptOpenPort) OutsideExists(string) bool     { return p.outsideExists }
func (p *scriptOpenPort) PeerCommandRefusal() error     { return p.errCommand }
func (p *scriptOpenPort) OpenTimeoutRefusal() error     { return p.errTimeout }
func (p *scriptOpenPort) PeerUnreachableRefusal() error { return p.errUnreachable }
func (p *scriptOpenPort) PeerUnsupportedRefusal() error { return p.errUnsupported }

// TestDesktopOpenFlowScriptedTransitions exercises SendThrough's deadline loop,
// transcript move + settings transfer, no-inbox grace, and slash refusal without
// sleeping on wall time.
func TestDesktopOpenFlowScriptedTransitions(t *testing.T) {
	const (
		local = "local_aaaaaaaa-0000-4000-8000-000000000001"
		sidA  = "aaaaaaaa-0000-4000-8000-000000000001"
		sidB  = "aaaaaaaa-0000-4000-8000-000000000002"
	)
	errCmd := errors.New("peer_command")
	errTO := errors.New("desktop_open_failed")
	errUnreach := errors.New("peer_unreachable")
	errUnsup := errors.New("peer_unsupported")

	t.Run("follows moved transcript and transfers settings", func(t *testing.T) {
		clk := &scriptClock{now: time.Unix(1_700_000_000, 0).UTC()}
		polls := 0
		port := &scriptOpenPort{
			stubOpenPort:   stubOpenPort{opensEnabled: true, t: t},
			clock:          clk,
			openTimeout:    5 * time.Second,
			inboxGrace:     time.Second,
			sentHandled:    true,
			errCommand:     errCmd,
			errTimeout:     errTO,
			errUnreachable: errUnreach,
			errUnsupported: errUnsup,
		}
		port.indexFn = func() ClaudeDesktopIndex {
			if polls == 0 {
				return ClaudeDesktopIndex{About: map[string]ClaudeDesktopAbout{sidA: {Local: local}}}
			}
			return ClaudeDesktopIndex{About: map[string]ClaudeDesktopAbout{sidB: {Local: local}}}
		}
		port.probeFn = func(cur string) DesktopOpenProbe {
			polls++
			if cur == sidB && polls >= 2 {
				return NewDesktopOpenProbe(true, false, true, true, true)
			}
			return NewDesktopOpenProbe(false, false, false, false, false)
		}
		handled, err := NewDesktopOpenFlow(port).SendThrough(context.Background(), sidA, "go on", nil)
		if !handled || err != nil {
			t.Fatalf("SendThrough = (%v, %v), want (true, nil)", handled, err)
		}
		if len(port.openedLinks) != 1 || port.openedLinks[0] != sessionLink(local) {
			t.Fatalf("openedLinks = %v", port.openedLinks)
		}
		if port.sentID != sidB || len(port.transferred) != 1 || port.transferred[0] != [2]string{sidA, sidB} {
			t.Fatalf("sentID=%q transferred=%v, want %q and [%s->%s]", port.sentID, port.transferred, sidB, sidA, sidB)
		}
	})

	t.Run("no inbox refuses after grace as unsupported when still running", func(t *testing.T) {
		clk := &scriptClock{now: time.Unix(1_700_000_000, 0).UTC()}
		port := &scriptOpenPort{
			stubOpenPort:   stubOpenPort{opensEnabled: true, t: t},
			clock:          clk,
			openTimeout:    5 * time.Second,
			inboxGrace:     time.Second,
			outsideExists:  true,
			errCommand:     errCmd,
			errTimeout:     errTO,
			errUnreachable: errUnreach,
			errUnsupported: errUnsup,
		}
		port.indexFn = func() ClaudeDesktopIndex {
			return ClaudeDesktopIndex{About: map[string]ClaudeDesktopAbout{sidA: {Local: local}}}
		}
		port.probeFn = func(string) DesktopOpenProbe {
			return NewDesktopOpenProbe(true, false, false, false, false)
		}
		handled, err := NewDesktopOpenFlow(port).SendThrough(context.Background(), sidA, "hello", nil)
		if !handled || !errors.Is(err, errUnsup) {
			t.Fatalf("SendThrough = (%v, %v), want (true, peer_unsupported)", handled, err)
		}
	})

	t.Run("unsafe slash command refuses without opening link", func(t *testing.T) {
		clk := &scriptClock{now: time.Unix(1_700_000_000, 0).UTC()}
		port := &scriptOpenPort{
			stubOpenPort:   stubOpenPort{opensEnabled: true, t: t},
			clock:          clk,
			openTimeout:    5 * time.Second,
			inboxGrace:     time.Second,
			ownerDelivery:  true,
			safeSlash:      false,
			errCommand:     errCmd,
			errTimeout:     errTO,
			errUnreachable: errUnreach,
			errUnsupported: errUnsup,
		}
		port.indexFn = func() ClaudeDesktopIndex {
			return ClaudeDesktopIndex{About: map[string]ClaudeDesktopAbout{sidA: {Local: local}}}
		}
		handled, err := NewDesktopOpenFlow(port).SendThrough(context.Background(), sidA, "/exit", nil)
		if !handled || !errors.Is(err, errCmd) || len(port.openedLinks) != 0 {
			t.Fatalf("SendThrough = (%v, %v) links=%v, want (true, peer_command, 0)", handled, err, port.openedLinks)
		}
	})
}
