package startreceipt

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResumeReceiptReplaysWithoutAnotherWake(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	request := func(session string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": session, "resume_automatic": true})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var wakes atomic.Int32
	dispatch := func(json.RawMessage) (any, error) {
		wakes.Add(1)
		return map[string]any{"session": proto.Session{SessionID: "uuid"}}, nil
	}
	first := &Store{}
	if _, err := first.Resume(ctx, dir, request("placeholder"), dispatch); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the first RPC ran and saved its result, but its reply was lost
		got, err := (&Store{}).Resume(ctx, dir, request("placeholder"), dispatch)
		raw, _ := json.Marshal(got)
		var result struct{ Session proto.Session }
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Session.SessionID != "uuid" || wakes.Load() != 1 {
			t.Fatalf("wake replay: %s, calls=%d, error=%v", raw, wakes.Load(), err)
		}
	}
	if _, err := (&Store{}).Resume(ctx, dir, request("other-session"), dispatch); err == nil || wakes.Load() != 1 {
		t.Fatalf("replayed the same key on another target: calls=%d, error=%v", wakes.Load(), err)
	}
	// An ordinary start with the same raw key has its own independent receipt.
	replay, complete, err := (&Store{}).Begin(ctx, dir, key)
	if err != nil || replay != nil || complete == nil {
		t.Fatalf("resume polluted ordinary start receipts: %s, %v", replay, err)
	}
}

func TestResumeReceiptLeavesInterruptedExecutionUnknown(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	_, finish, err := (&Store{}).beginFor(ctx, dir, key, "placeholder")
	if err != nil || finish == nil {
		t.Fatalf("reserve: %v", err)
	}
	raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
	_, err = (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
		t.Fatal("a node-side interrupted wake was dispatched again")
		return nil, nil
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeStartOutcomeUnknown {
		t.Fatalf("unresolved reservation = %v", err)
	}
}

func TestResumeReceiptReleasesOnlyConfirmedPreflightRefusals(t *testing.T) {
	for _, refusal := range []*rpc.Error{
		{Code: proto.CodeStaleRoute, Data: json.RawMessage(`{"delivered":"none"}`)},
		{Code: "runtime_busy", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
		{Code: "resume_not_allowed", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
		{Code: "resume_not_allowed", Data: json.RawMessage(`{"delivered":"none"}`)},
	} {
		t.Run(refusal.Code+"/"+string(refusal.Data), func(t *testing.T) {
			dir := t.TempDir()
			key := proto.NewStartIdempotencyKey(time.Now())
			raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
			_, err := (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) { return nil, refusal })
			if received, ok := errors.AsType[*rpc.Error](err); !ok || received.Code != refusal.Code {
				t.Fatalf("initial refusal = %v", err)
			}
			wakes := 0
			_, err = (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) {
				wakes++
				return map[string]any{"session": proto.Session{SessionID: "placeholder"}}, nil
			})
			permanent := refusal.Code == "resume_not_allowed" && string(refusal.Data) == `{"delivered":"none"}`
			if permanent && (wakes != 0 || err == nil) || !permanent && (wakes != 1 || err != nil) {
				t.Fatalf("preflight replay: wakes=%d, err=%v", wakes, err)
			}
		})
	}
}
