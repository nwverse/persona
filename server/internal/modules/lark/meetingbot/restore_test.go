package meetingbot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A start that cannot read the joins kept before a restart says it cannot tell (Binding and Holds unknown) for as long
// as it cannot, and never that a wait it could not read is gone: the meetings layer would let a booking go for it. It
// reads them again by itself, at once when a join waits for it (WaitRestored), and the wait is back.
func TestAStartThatCannotReadTheKeptJoinsCannotTellUntilItDoes(t *testing.T) {
	now := time.Now().UTC()
	feishu := newJoinFeishu(t)
	feishu.joinErrCode = 121014 // not started: a wait stays a wait
	host := newJoinHost(t, feishu.fakeFeishuServer, newFakeCapturePort(true), t.Context())
	host.keep(t, []keptJoin{{Recording: "r-mine", MeetingNo: "111222333", Owner: "ou_owner", Since: now, GiveUpAt: now.Add(time.Hour)}})
	host.mu.Lock()
	host.readFails = 1 << 20 // until the test lets it read
	host.mu.Unlock()
	svc := joinService(t, host)
	p := svc.MeetingProvider()

	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding while the kept joins cannot be read = %+v", b)
	}
	if h := p.Holds(t.Context(), "r-mine"); h != meetingwire.HoldUnknown {
		t.Fatalf("Holds of the wait that could not be read = %s, want unknown", h)
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	if svc.WaitRestored(short) {
		t.Fatal("WaitRestored said restored while the kept joins cannot be read")
	}
	cancel()

	host.mu.Lock()
	host.readFails = 0
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !svc.WaitRestored(ctx) {
		t.Fatal("the kept joins were never read again")
	}
	if b := p.Binding(); b.State != meetingwire.BindingReady {
		t.Fatalf("Binding once read = %+v", b)
	}
	if h := p.Holds(t.Context(), "r-mine"); h != meetingwire.HoldWaiting {
		t.Fatalf("Holds of the wait once read = %s, want waiting", h)
	}
	if got := host.kept(t); len(got) != 1 || got[0].Recording != "r-mine" {
		t.Fatalf("kept after the read = %+v", got)
	}
}

// A start that cannot list the recordings going on (to resume the meetings the bot was in) cannot tell either until
// it lists them.
func TestAStartThatCannotListTheRecordingsGoingOnCannotTellUntilItDoes(t *testing.T) {
	feishu := newJoinFeishu(t)
	capPort := &activesFail{fakeCapturePort: newFakeCapturePort(true)}
	capPort.fail.Store(true)
	host := &captureOf{joinHost: newJoinHost(t, feishu.fakeFeishuServer, capPort.fakeCapturePort, t.Context()), capture: capPort}
	svc := NewService(host)
	svc.Start(host.runCtx)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Wait(ctx)
	})
	p := svc.MeetingProvider()
	if b := p.Binding(); b.State != meetingwire.BindingUnknown {
		t.Fatalf("Binding while the recordings going on cannot be listed = %+v", b)
	}
	capPort.fail.Store(false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if !svc.WaitRestored(ctx) || p.Binding().State != meetingwire.BindingReady {
		t.Fatalf("not restored once the recordings could be listed: %+v", p.Binding())
	}
}

// activesFail is a capture whose recordings going on cannot be listed while fail is set.
type activesFail struct {
	*fakeCapturePort
	fail atomic.Bool
}

func (c *activesFail) ActiveCaptures(ctx context.Context, kind recordingwire.CaptureKind) ([]recordingwire.ActiveCapture, error) {
	if c.fail.Load() {
		return nil, errors.New("the recordings cannot be listed now")
	}
	return c.fakeCapturePort.ActiveCaptures(ctx, kind)
}

// captureOf is a join host whose capture is capture.
type captureOf struct {
	*joinHost
	capture recordingwire.Capture
}

func (h *captureOf) Capture() recordingwire.Capture { return h.capture }
