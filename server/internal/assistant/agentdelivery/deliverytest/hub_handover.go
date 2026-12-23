package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ManagedHub connects the reminder's send-once guard to a real manager bus.
type ManagedHub struct {
	Call    func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error)
	Hold    *bus.HandoverHold
	Peer    *rpc.Peer
	Replace func(bool)
}

func CheckManagedHandover(t *testing.T, connect func(*testing.T, rpc.Handler) ManagedHub) {
	t.Helper()
	for _, cut := range []string{"full", "expired", "deadline", "replaced"} {
		for _, kind := range []string{"automatic", "manual"} {
			t.Run(cut+"/"+kind, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					checkRefusedReminder(t, kind, func(t *testing.T, send func(context.Context, string, json.RawMessage) (any, error)) (
						func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(context.Context) error, func()) {
						h := connect(t, forwardManagerSend(t, send))
						return h.beforeDispatch(t, cut)
					})
				})
			})
		}
	}
}

func (h ManagedHub) beforeDispatch(t *testing.T, cut string) (
	func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(context.Context) error, func()) {
	t.Cleanup(h.Hold.Close)
	pause := func(ctx context.Context) error {
		if cut == "replaced" {
			malformed := h.Peer.Call(ctx, assistantwire.MethodDevice, json.RawMessage(`[]`), nil)
			if re, ok := errors.AsType[*rpc.Error](malformed); !ok || re.Code != bus.CodeInvalidParams || !buswire.NotDispatched(malformed) {
				t.Fatalf("device request decode error: %v", malformed)
			}
			h.Replace(true)
			return nil
		}
		maxWaiters := 64 // Manager reconciliation can also use the hold while the test waits for a deadline.
		if cut == "full" {
			maxWaiters = 1
		}
		h.Hold.SetLimits(time.Second, maxWaiters)
		if err := h.Hold.Begin(assistantwire.AssistantID, 0, 0, time.Second, nil); err != nil {
			return err
		}
		if cut == "full" {
			go func() {
				_, release, _ := h.Hold.WaitTurn(ctx, assistantwire.AssistantID)
				release()
			}()
			synctest.Wait()
			if h.Hold.Stats(assistantwire.AssistantID).Waiters() != 1 {
				t.Fatal("handover queue is not full")
			}
		}
		return nil
	}
	resume := func() {
		h.Replace(false)
		if err := h.Hold.Abort(assistantwire.AssistantID, 0); err != nil {
			t.Fatal(err)
		}
	}
	call := func(ctx context.Context, p assistantwire.DeviceCall) (json.RawMessage, error) {
		if cut == "deadline" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
		}
		out, err := h.Call(ctx, p)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("unclassified preflight: %v", err)
		}
		want := map[string]error{"full": bus.ErrHandoverHoldOverflow, "expired": bus.ErrHandoverHoldTimeout, "deadline": context.DeadlineExceeded}
		if cause := want[cut]; cause != nil && !errors.Is(err, cause) {
			t.Fatalf("wrong handover failure: %v", err)
		}
		if cut == "replaced" {
			// A second request from the old connection is refused before
			// routing. Check the actual RPC reply separately from h.Call.
			stale := h.Peer.Call(ctx, assistantwire.MethodDevice, p, nil)
			if re, ok := errors.AsType[*rpc.Error](stale); !ok || re.Code != bus.CodeStaleConnection || !buswire.NotDispatched(stale) {
				t.Fatalf("old manager's bus reply: %v", stale)
			}
		}
		return out, err
	}
	return call, pause, resume
}

func forwardManagerSend(t *testing.T, send rpc.Handler) rpc.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != devicewire.MethodCall {
			return map[string]any{}, nil
		}
		var p devicewire.NodeCall
		if err := json.Unmarshal(params, &p); err != nil || p.MachineID != "m1" || p.Method != assistantwire.DeviceSessionSend {
			t.Errorf("unexpected manager write: %s", params)
			return nil, errors.New("unexpected manager write")
		}
		return send(ctx, p.Method, p.Params)
	}
}

// Ordinary device calls run on after the caller has stopped waiting.
// Neither a cancellation nor a deadline proves the write was refused.
func CheckManagedDispatchTimeout(t *testing.T, connect func(*testing.T, rpc.Handler) ManagedHub) {
	t.Helper()
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, ended := make(chan struct{}), make(chan string, 1)
				var writes atomic.Int32
				h := connect(t, forwardManagerSend(t, func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
					if writes.Add(1) == 1 {
						close(started)
					}
					select {
					case <-ctx.Done():
						ended <- "cancelled"
					case <-time.After(300 * time.Millisecond):
						ended <- "ran on"
					}
					return map[string]any{"ok": true}, nil
				}))
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				req := assistantwire.DeviceCall{Device: "m1", Method: assistantwire.DeviceSessionSendOnce, Params: json.RawMessage(`{"client_msg_id":"in-flight","session_id":"worker","text":"continue"}`)}
				done := make(chan error, 1)
				go func() { _, err := h.Call(ctx, req); done <- err }()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("manager did not receive session.send")
				}
				if cause == context.Canceled {
					cancel()
				}
				if err := <-done; !errors.Is(err, cause) || errors.Is(err, rpc.ErrNotSent) || buswire.NotDispatched(err) {
					t.Fatalf("post-dispatch failure: %v", err)
				}
				select {
				case got := <-ended:
					if got != "ran on" {
						t.Fatalf("ordinary devices.call was %q; the manager must run on", got)
					}
				case <-time.After(time.Second):
					t.Fatal("manager's ordinary call did not finish")
				}
				_, err := h.Call(t.Context(), req)
				if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != assistantwire.CodeChannelSendInDoubt || errors.Is(err, rpc.ErrNotSent) || writes.Load() != 1 {
					t.Fatalf("uncertain write retried or marked unsent: %v, writes=%d", err, writes.Load())
				}
			})
		})
	}
}
