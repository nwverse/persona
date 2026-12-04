package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartIdempotencyDeduplicatesLiveAndRestartedRPCs(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	rt := dialRuntime(t, n, dshHello())
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		if method != "session.start" {
			return map[string]any{"ok": true}, nil
		}
		call := calls.Add(1)
		if call == 1 {
			close(entered)
			<-release
		}
		return map[string]any{"session": proto.Session{SessionID: fmt.Sprintf("runtime-%d", call),
			Cwd: n.home, Launcher: "dsh", Status: proto.StatusIdle}}, nil
	}
	start := func(n *Node, key proto.StartIdempotencyKey) (string, error) {
		out, err := nodeCall(t, n, "session.start", map[string]any{
			"idempotency_key": key, "cwd": n.home, "launcher": "dsh", "prompt": "hello",
		})
		if err != nil {
			return "", err
		}
		var res struct{ Session proto.Session }
		err = json.Unmarshal(out, &res)
		return res.Session.SessionID, err
	}
	type reply struct {
		sid string
		err error
	}
	key := proto.NewStartIdempotencyKey(time.Now())
	replies := make(chan reply, 2)
	call := func() {
		sid, err := start(n, key)
		replies <- reply{sid, err}
	}
	go call()
	select {
	case <-entered:
	case got := <-replies:
		t.Fatalf("first start did not reach the runtime: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not receive start")
	}
	go call()
	close(release)
	for range 2 {
		if r := <-replies; r.sid != "runtime-1" || r.err != nil {
			t.Fatalf("same key returned %+v", r)
		}
	}
	if got, err := start(n, proto.NewStartIdempotencyKey(time.Now())); err != nil || got != "runtime-2" {
		t.Fatalf("new key: session=%q, err=%v", got, err)
	}
	// A fresh Node does not need visibility of the original runtime or the
	// session state to return the committed receipt.
	restarted, restartedHub := runtimeNode(t)
	assistantHub(restartedHub)
	restarted.dir = n.dir
	if got, err := start(restarted, key); err != nil || got != "runtime-1" {
		t.Fatalf("key after restart: session=%q, err=%v", got, err)
	}
	status, err := nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(key)})
	var result proto.StartStatus
	if err != nil || json.Unmarshal(status, &result) != nil || result.State != proto.StartStatusStarted || result.SessionID != "runtime-1" {
		t.Fatalf("legacy status after restart: %s, %v", status, err)
	}
	legacy, err := nodeCall(t, restarted, "session.start", map[string]any{"op_id": key, "cwd": n.home, "launcher": "dsh"})
	if err != nil || !json.Valid(legacy) {
		t.Fatalf("legacy replay after restart: %s, %v", legacy, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("runtime starts = %d, want two distinct keys", calls.Load())
	}
}

func TestStartIdempotencyUnconfirmedReservationAndExpiry(t *testing.T) {
	dir := t.TempDir()
	first := &Node{dir: dir}
	key := proto.NewStartIdempotencyKey(time.Now())
	if receipt, finish, err := first.beginStartRequest(t.Context(), key); receipt != nil || finish == nil || err != nil {
		t.Fatalf("reserve: receipt=%v finish=%v err=%v", receipt, finish != nil, err)
	}
	// The first process crashed after it could have launched and before it
	// could commit a receipt. A different process must not take its place.
	restarted := &Node{dir: dir}
	for _, tc := range []struct {
		key  proto.StartIdempotencyKey
		code string
	}{
		{key, proto.CodeStartOutcomeUnknown},
		{proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep)), proto.CodeStartIdempotencyExpired},
		{"../../invalid", "invalid_params"},
	} {
		_, finish, err := restarted.beginStartRequest(t.Context(), tc.key)
		var coded *rpc.Error
		if finish != nil || !errors.As(err, &coded) || coded.Code != tc.code {
			t.Errorf("key %q: finish=%v err=%v, want %q", tc.key, finish != nil, err, tc.code)
		}
	}
}
