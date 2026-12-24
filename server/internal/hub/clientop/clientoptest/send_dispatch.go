package clientoptest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func rpcCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// LimitedRPCPair configures server.Limits before Serve starts so -race stays clean.
func LimitedRPCPair(t *testing.T, limits rpc.Limits, handler rpc.Handler) (*rpc.Peer, *rpc.Peer) {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	client := rpc.New("h", c2sW)
	server := rpc.New("n", s2cW)
	server.Limits = limits
	server.OnRequest = handler
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() { _ = client.Serve(ctx, s2cR) })
	wg.Go(func() { _ = server.Serve(ctx, c2sR) })
	t.Cleanup(func() {
		cancel()
		client.Close(rpc.ErrClosed)
		server.Close(rpc.ErrClosed)
		_ = c2sR.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		_ = s2cW.Close()
		wg.Wait()
	})
	return client, server
}

// CheckSendOnceNodeRestarting verifies bare node_restarting releases the Hub claim while
// written or unknown evidence retains priority and blocks duplicate retries.
func CheckSendOnceNodeRestarting(t *testing.T, makeSend func(*testing.T, rpc.Handler) func(map[string]any) error) {
	t.Helper()
	t.Run("bare node_restarting releases key for same-key retry", func(t *testing.T) {
		var calls atomic.Int32
		send := makeSend(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			if calls.Add(1) == 1 {
				return nil, &rpc.Error{Code: "node_restarting", Message: "node_restarting"}
			}
			return map[string]any{"ok": true}, nil
		})
		params := map[string]any{"session_id": "s1", "client_msg_id": "restart-bare-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != "node_restarting" {
			t.Fatalf("first send = %v, want node_restarting", err)
		}
		if err := send(params); err != nil {
			t.Fatalf("same-key retry after bare node_restarting failed: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("node calls = %d, want 2", calls.Load())
		}
	})
	for _, tc := range []struct{ name, data string }{
		{"unknown", `{"delivered":"unknown"}`},
		{"written_ok", `{"ok":true}`},
	} {
		t.Run("node_restarting with "+tc.name+" stays unknown", func(t *testing.T) {
			var calls atomic.Int32
			send := makeSend(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				calls.Add(1)
				return nil, &rpc.Error{Code: "node_restarting", Message: "node_restarting", Data: json.RawMessage(tc.data)}
			})
			params := map[string]any{"session_id": "s1", "client_msg_id": "restart-" + tc.name, "text": "nudge"}
			if err := send(params); rpcCode(err) != "node_restarting" {
				t.Fatalf("first send = %v, want node_restarting", err)
			}
			if err := send(params); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
				t.Fatalf("retry = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
			}
			if calls.Load() != 1 {
				t.Fatalf("node calls = %d, want 1", calls.Load())
			}
		})
	}
}

// CheckSendOnceRPCLimitsEnforce verifies inbound concurrency rejection releases the Hub key
// while post-execution oversized replies remain unknown and refuse retries.
func CheckSendOnceRPCLimitsEnforce(t *testing.T, makeSend func(*testing.T, rpc.Limits, rpc.Handler) (*rpc.Peer, func(map[string]any) error)) {
	t.Helper()
	t.Run("inbound concurrency limit releases key for retry", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var sends atomic.Int32
		client, send := makeSend(t, rpc.Limits{ConcurrentRequests: 1, ControlReserve: 1, Mode: rpc.LimitsEnforce},
			func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "hold" {
					entered <- struct{}{}
					<-release
					return map[string]bool{"ok": true}, nil
				}
				sends.Add(1)
				return map[string]bool{"ok": true}, nil
			})
		holdDone := make(chan error, 1)
		go func() { holdDone <- client.Call(t.Context(), "hold", nil, nil) }()
		<-entered

		params := map[string]any{"session_id": "s1", "client_msg_id": "rpc-conc-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != rpc.CodeLimitExceeded || !errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("inbound limit reject = %v, want %s + ErrNotSent", err, rpc.CodeLimitExceeded)
		}
		if sends.Load() != 0 {
			t.Fatalf("handler ran %d times on inbound reject, want 0", sends.Load())
		}
		close(release)
		if err := <-holdDone; err != nil {
			t.Fatalf("hold call failed: %v", err)
		}
		if err := send(params); err != nil {
			t.Fatalf("same-key retry after inbound concurrency reject failed: %v", err)
		}
		if sends.Load() != 1 {
			t.Fatalf("handler ran %d times after retry, want 1", sends.Load())
		}
	})
	t.Run("post-execution oversized reply stays unknown", func(t *testing.T) {
		var sends atomic.Int32
		_, send := makeSend(t, rpc.Limits{FrameBytes: 256, Mode: rpc.LimitsEnforce},
			func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
				sends.Add(1)
				return map[string]string{"pad": strings.Repeat("z", 512)}, nil
			})
		params := map[string]any{"session_id": "s1", "client_msg_id": "rpc-reply-1", "text": "nudge"}
		if err := send(params); rpcCode(err) != rpc.CodeLimitExceeded || errors.Is(err, rpc.ErrNotSent) {
			t.Fatalf("oversized reply = %v, want %s without ErrNotSent", err, rpc.CodeLimitExceeded)
		}
		if err := send(params); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
			t.Fatalf("retry after oversized reply = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
		}
		if sends.Load() != 1 {
			t.Fatalf("handler ran %d times, want 1", sends.Load())
		}
	})
}

// CheckSendOnceManagerDeletionFault verifies a real Manager's pre-device deletion lookup error
// releases the Hub key for same-key recovery, while a post-device recheck error stays unknown.
func CheckSendOnceManagerDeletionFault(t *testing.T, send func(map[string]any) error,
	failPre, failPost, dispatched *atomic.Bool, calls *atomic.Int32) {
	t.Helper()
	failPre.Store(true)
	params1 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-pre-err-1", "text": "nudge"}
	if err := send(params1); err == nil || !errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("pre-device manager DB error = %v, want ErrNotSent", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("device calls on pre-device DB error = %d, want 0", calls.Load())
	}
	if err := send(params1); err != nil {
		t.Fatalf("same-key retry after manager DB recovery failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("device calls after recovery = %d, want 1", calls.Load())
	}

	dispatched.Store(false)
	failPost.Store(true)
	params2 := map[string]any{"session_id": "s1", "client_msg_id": "mgr-post-err-1", "text": "nudge"}
	if err := send(params2); err == nil || errors.Is(err, rpc.ErrNotSent) {
		t.Fatalf("post-device manager DB error = %v, want non-NotSent error", err)
	}
	if err := send(params2); rpcCode(err) != assistantwire.CodeChannelSendInDoubt {
		t.Fatalf("same-key retry after post-device error = %v, want %s", err, assistantwire.CodeChannelSendInDoubt)
	}
	if calls.Load() != 2 {
		t.Fatalf("device calls after post-device error = %d, want 2", calls.Load())
	}
}

// DeletionFault injects one pre-dispatch and one post-dispatch conversation deletion read error.
type DeletionFault struct {
	FailPre, FailPost, Dispatched atomic.Bool
}

func (f *DeletionFault) Check() error {
	if f.FailPre.CompareAndSwap(true, false) {
		return errors.New("transient manager deletion lookup error")
	}
	if f.Dispatched.Load() && f.FailPost.CompareAndSwap(true, false) {
		return errors.New("post-dispatch manager deletion recheck error")
	}
	return nil
}
