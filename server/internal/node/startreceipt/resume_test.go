package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

func TestResumeReceiptTakesOverPreparedWakeOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	// The first node exited immediately after persisting its reservation.
	_, first, err := (&Store{}).beginFor(ctx, dir, key, "placeholder")
	if err != nil || first == nil {
		t.Fatalf("reserve: %v", err)
	}
	request := func(target string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": target, "resume_automatic": true})
		return raw
	}
	wakes := 0
	dispatch := func(json.RawMessage) (any, error) {
		wakes++
		return map[string]any{"session": proto.Session{SessionID: "placeholder"}}, nil
	}
	if _, err := (&Store{}).Resume(ctx, dir, request("other"), dispatch); err == nil || wakes != 0 {
		t.Fatalf("mismatched takeover: wakes=%d, err=%v", wakes, err)
	}
	for range 2 {
		got, err := (&Store{}).Resume(ctx, dir, request("placeholder"), dispatch)
		if err != nil || got == nil || wakes != 1 {
			t.Fatalf("prepared replay: result=%v, wakes=%d, err=%v", got, wakes, err)
		}
	}
}

func TestResumeReceiptCompetingNodesConsumePreparedOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	// Force both nodes past the read of the same prepared receipt before
	// either makes its final claim. Each has a separate in-memory map.
	ready := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		_, claim, err := (&Store{}).beginFor(ctx, dir, key, "placeholder")
		if err != nil || claim == nil {
			t.Fatalf("prepare: %v", err)
		}
		go func() {
			defer claim.release()
			<-ready
			results <- claim.submitResume(ctx, key)
		}()
	}
	close(ready)
	var accepted int
	for range 2 {
		if err := <-results; err == nil {
			accepted++
		} else if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != proto.CodeStartOutcomeUnknown {
			t.Fatalf("contending resume: %v", err)
		}
	}
	if accepted != 1 {
		t.Fatalf("dispatch claims = %d, want one", accepted)
	}
}

func TestResumeReceiptLeavesInterruptedExecutionUnknown(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
	wakes := 0
	for range 2 {
		_, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
			wakes++
			return nil, context.Canceled // the wake ran but no result reached the node
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeStartOutcomeUnknown || wakes != 1 {
			t.Fatalf("interrupted dispatch: wakes=%d, err=%v", wakes, err)
		}
	}
}

func TestResumeReceiptNeverTakesOverUnprovenReservation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{"", "{}", `{"resume_target":"placeholder"}`,
		`{"resume_target":"placeholder","resume_phase":"unknown"}`,
		`{"resume_target":"placeholder","resume_phase":"prepared","result":{}}`} {
		key := proto.NewStartIdempotencyKey(time.Now())
		if err := os.WriteFile(filepath.Join(dir, DirName, resumePrefix+string(key)), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
		_, err := (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) {
			t.Fatalf("dispatched an ambiguous receipt %q", record)
			return nil, nil
		})
		if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != proto.CodeStartOutcomeUnknown {
			t.Fatalf("receipt %q: %v", record, err)
		}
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
