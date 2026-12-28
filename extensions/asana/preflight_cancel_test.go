package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWriteStorePreflightLeaderCancelDoesNotPoisonLiveWaiter(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	joined := make(chan struct{}, 1)
	store.onWait = func(string) { joined <- struct{}{} }

	var preflightCalls atomic.Int32
	var mutateCalls atomic.Int32

	preflight := func(ctx context.Context) error {
		if preflightCalls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	mutate := func(context.Context) (string, error) {
		mutateCalls.Add(1)
		return "created-once", nil
	}

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := store.commit(leaderCtx, "req-pre-cancel", "k-same", "", preflight, mutate)
		leaderErr <- err
	}()
	<-entered

	type result struct {
		text     string
		executed bool
		err      error
	}
	waiterRes := make(chan result, 1)
	go func() {
		text, executed, err := store.commit(t.Context(), "req-pre-cancel", "k-same", "", preflight, mutate)
		waiterRes <- result{text: text, executed: executed, err: err}
	}()
	<-joined
	cancelLeader()

	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish")
	}

	select {
	case res := <-waiterRes:
		if res.err != nil {
			t.Fatalf("live waiter poisoned by canceled leader preflight: %v", res.err)
		}
		if res.text != "created-once" || !res.executed {
			t.Fatalf("waiter got (%q, executed=%v), want (\"created-once\", true)", res.text, res.executed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not finish")
	}
	if got := mutateCalls.Load(); got != 1 {
		t.Fatalf("mutate calls = %d, want 1", got)
	}
}

func TestWriteStoreMultipleWaitersSurvivePreflightLeaderCancel(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	const waiters = 4
	entered := make(chan struct{})
	joined := make(chan struct{}, waiters)
	store.onWait = func(string) { joined <- struct{}{} }

	var preflightCalls atomic.Int32
	var mutateCalls atomic.Int32

	preflight := func(ctx context.Context) error {
		if preflightCalls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	mutate := func(context.Context) (string, error) {
		mutateCalls.Add(1)
		return "shared-created", nil
	}

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := store.commit(leaderCtx, "req-multi-cancel", "k-multi", "", preflight, mutate)
		leaderErr <- err
	}()
	<-entered

	var executedCount atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, waiters)
	for range waiters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, executed, err := store.commit(t.Context(), "req-multi-cancel", "k-multi", "", preflight, mutate)
			if err != nil {
				errs <- err
				return
			}
			if text != "shared-created" {
				errs <- errors.New("unexpected receipt text: " + text)
				return
			}
			if executed {
				executedCount.Add(1)
			}
		}()
	}
	for range waiters {
		<-joined
	}
	cancelLeader()
	wg.Wait()
	close(errs)

	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	for err := range errs {
		t.Fatalf("waiter failed after leader preflight cancel: %v", err)
	}
	if got := mutateCalls.Load(); got != 1 {
		t.Fatalf("mutate calls = %d, want 1", got)
	}
	if got := executedCount.Load(); got != 1 {
		t.Fatalf("executed count = %d, want 1", got)
	}
}

func TestDoActionCreateTaskWaiterSurvivesLeaderPreflightCancel(t *testing.T) {
	var projectHits atomic.Int32
	var createHits atomic.Int32
	firstProjectEntered := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/projects/project-1":
			if projectHits.Add(1) == 1 {
				close(firstProjectEntered)
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"gid":       "project-1",
					"name":      "Roadmap",
					"archived":  false,
					"workspace": map[string]any{"gid": "workspace-1", "name": "Main"},
				},
			})
		case "/tasks":
			createHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"gid": "task-new", "name": "Ship fix"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := &stubHub{}
	a := &app{client: newClient(srv.URL, testToken), receipts: store, hub: hub}

	joined := make(chan struct{}, 1)
	store.onWait = func(string) { joined <- struct{}{} }

	raw := []byte(`{"workspace_gid":"workspace-1","project_gid":"project-1","name":"Ship fix"}`)
	ctx1, cancel1 := context.WithCancel(t.Context())
	res1 := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx1, "action-pre-cancel-1", "asana_create_task", raw)
		res1 <- err
	}()
	<-firstProjectEntered

	type actionOut struct {
		text string
		err  error
	}
	res2 := make(chan actionOut, 1)
	go func() {
		out, err := a.doAction(t.Context(), "action-pre-cancel-1", "asana_create_task", raw)
		res2 <- actionOut{text: out.Text, err: err}
	}()
	<-joined
	cancel1()

	if err := <-res1; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	out2 := <-res2
	if out2.err != nil {
		t.Fatalf("live waiter doAction failed after leader preflight cancel: %v", out2.err)
	}
	if !strings.Contains(out2.text, "Ship fix") {
		t.Fatalf("unexpected waiter text: %q", out2.text)
	}
	if got := createHits.Load(); got != 1 {
		t.Fatalf("POST /tasks hits = %d, want 1", got)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("hub invalidations = %d, want 1", got)
	}
}
