package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type countingHub struct {
	invalidations atomic.Int32
}

func (h *countingHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestDoActionCreateReplaySkipsLivePreflightAndPreservesHealth(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	hub := &countingHub{}
	a.hub = hub

	args := []byte(`{"list_id":"list-1","name":"Keep reading context","description":"Preserve source context."}`)
	first, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", args)
	if err != nil {
		t.Fatalf("first create failed: %v", err)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("invalidations after first create = %d, want 1", hub.invalidations.Load())
	}

	// Simulate an offline/unreachable API and an existing auth error in connector health.
	f.srv.Close()
	a.recordFor(a.api(), errToken)
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("precondition status = %v, want not_signed_in", got)
	}

	replayed, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", args)
	if err != nil {
		t.Fatalf("replaying completed create hit live network instead of returning stored receipt: %v", err)
	}
	if replayed["text"] != first["text"] {
		t.Fatalf("replayed text = %v, want %v", replayed["text"], first["text"])
	}
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("replayed receipt cleared connector auth error: state = %v", got)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("replayed receipt triggered redundant hub invalidation: %d", hub.invalidations.Load())
	}

	// Reusing the request_id with different parameters must reject locally without touching the API.
	different := []byte(`{"list_id":"list-1","name":"Different task title"}`)
	if _, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", different); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("mismatched replay err = %v, want errReceiptMismatch", err)
	}
}

func TestDoActionRecordsAuthAndRateLimitErrorsToStatus(t *testing.T) {
	t.Run("create preflight 401 updates status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "auth-fail-1", "clickup_create_task", []byte(`{"list_id":"list-1","name":"Task"}`))
		if !errors.Is(err, errToken) {
			t.Fatalf("err = %v, want errToken", err)
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status state = %v, want not_signed_in", got)
		}
	})

	t.Run("update 429 updates status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "rate-fail-1", "clickup_update_status", []byte(`{"task_id":"task-1","status":"done"}`))
		if !errors.Is(err, errRateLimited) {
			t.Fatalf("err = %v, want errRateLimited", err)
		}
		if got := a.status()["state"]; got != "rate_limited" {
			t.Fatalf("status state = %v, want rate_limited", got)
		}
	})

	t.Run("archived list rejection keeps status ok and allows retry with another list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/user":
				_ = json.NewEncoder(w).Encode(map[string]any{"user": user{ID: 42, Username: "reader"}})
			case "/list/list-archived":
				_ = json.NewEncoder(w).Encode(taskList{ID: "list-archived", Name: "Old", Archived: true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "archived-1", "clickup_create_task", []byte(`{"list_id":"list-archived","name":"Task"}`))
		if err == nil {
			t.Fatal("expected archived list error")
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("archived list error polluted connector health: %v", got)
		}
		if _, exists := a.receipts.entries["archived-1"]; exists {
			t.Fatalf("archived preflight failure should not persist a pending receipt")
		}
	})
}

func TestDoActionStatusReplayPreservesHealthAndSkipsInvalidation(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	hub := &countingHub{}
	a.hub = hub

	args := []byte(`{"task_id":"task-1","status":"in progress"}`)
	if _, err := a.doAction(t.Context(), "status-replay-1", "clickup_update_status", args); err != nil {
		t.Fatalf("first update failed: %v", err)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("invalidations = %d, want 1", hub.invalidations.Load())
	}

	a.recordFor(a.api(), errRateLimited)
	if _, err := a.doAction(t.Context(), "status-replay-1", "clickup_update_status", args); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if got := a.status()["state"]; got != "rate_limited" {
		t.Fatalf("replayed status receipt cleared rate_limited state: %v", got)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("replayed status receipt triggered extra invalidation: %d", hub.invalidations.Load())
	}
}

func TestDoActionPreflightLeaderCancellationLetsWaiterSucceed(t *testing.T) {
	var userHits atomic.Int32
	var createHits atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			if userHits.Add(1) == 1 {
				close(firstEntered)
				select {
				case <-releaseFirst:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"user": user{ID: 42, Username: "reader"}})
		case "/list/list-1":
			_ = json.NewEncoder(w).Encode(taskList{ID: "list-1", Name: "Reading"})
		case "/list/list-1/task":
			createHits.Add(1)
			item := sampleTask()
			item.ID, item.Name = "created-task", "Task"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	joined := make(chan struct{}, 1)
	a.receipts.onWait = func(string) { joined <- struct{}{} }

	args := []byte(`{"list_id":"list-1","name":"Task"}`)
	ctx1, cancel1 := context.WithCancel(t.Context())
	res1 := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx1, "preflight-cancel-1", "clickup_create_task", args)
		res1 <- err
	}()
	<-firstEntered

	res2 := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "preflight-cancel-1", "clickup_create_task", args)
		res2 <- err
	}()
	select {
	case <-joined:
		cancel1()
		close(releaseFirst)
	case err := <-res2:
		cancel1()
		close(releaseFirst)
		<-res1
		t.Fatalf("second caller bypassed singleflight during preflight (userHits=%d, err=%v)", userHits.Load(), err)
	}

	if err := <-res1; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
	}
	if err := <-res2; err != nil {
		t.Fatalf("live waiter failed after leader preflight cancellation: %v", err)
	}
	if got := createHits.Load(); got != 1 {
		t.Fatalf("create hits = %d, want 1", got)
	}
}
