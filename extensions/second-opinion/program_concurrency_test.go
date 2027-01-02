package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCoordinateRunPreservesConcurrentRPCError(t *testing.T) {
	errHTTP := errors.New("http failed")
	errRPC := errors.New("rpc failed")
	const iterations = 128
	preserved := 0
	var firstErr error
	for i := 0; i < iterations; i++ {
		runCtx, cancel := context.WithCancel(t.Context())
		serveHTTP := func() error { return errHTTP }
		serveRPC := func(ctx context.Context) error {
			<-ctx.Done()
			return errRPC
		}
		err := coordinateRun(runCtx, cancel, serveHTTP, serveRPC)
		if !errors.Is(err, errHTTP) || !errors.Is(err, errRPC) {
			if firstErr == nil {
				firstErr = fmt.Errorf("iteration %d: coordinateRun = %v, want both %v and %v", i, err, errHTTP, errRPC)
			}
			continue
		}
		preserved++
	}
	if preserved != iterations {
		t.Fatalf("concurrent error test preserved %d/%d iterations: %v", preserved, iterations, firstErr)
	}
}

func TestCoordinateRunBoundsGraceWhenRPCBlocked(t *testing.T) {
	runCtx, cancel := context.WithCancel(t.Context())
	errHTTP := errors.New("http failed")
	block := make(chan struct{})
	released := make(chan struct{})
	defer func() {
		close(block)
		<-released
	}()
	serveHTTP := func() error { return errHTTP }
	serveRPC := func(context.Context) error {
		defer close(released)
		<-block
		return errors.New("late rpc failure")
	}
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- coordinateRun(runCtx, cancel, serveHTTP, serveRPC) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("coordinateRun waited indefinitely for a blocked RPC reader")
	}
	elapsed := time.Since(start)
	if !errors.Is(err, errHTTP) {
		t.Fatalf("coordinateRun = %v, want %v", err, errHTTP)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("coordinateRun took %v, want bounded grace", elapsed)
	}
}

func TestCoordinateRunSeededInterleavings(t *testing.T) {
	var bothErrors, httpOnly, rpcOnly, cleanEOF, parentCancelRPCError int
	for seed := uint64(1); seed <= 16; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x517cc1b7))
		for step := 0; step < 8; step++ {
			parent, parentCancel := context.WithCancel(t.Context())
			runCtx, cancel := context.WithCancel(parent)
			errHTTP := fmt.Errorf("http failure %d-%d", seed, step)
			errRPC := fmt.Errorf("rpc failure %d-%d", seed, step)
			mode := rng.IntN(5)
			httpStarted := make(chan struct{})
			rpcStarted := make(chan struct{})
			var httpResult, rpcResult error
			switch mode {
			case 0:
				httpResult, rpcResult = errHTTP, errRPC
			case 1:
				httpResult, rpcResult = errHTTP, io.EOF
			case 2:
				rpcResult = errRPC
			case 3:
				rpcResult = io.EOF
			case 4:
				rpcResult = errRPC
			}
			serveHTTP := func() error {
				close(httpStarted)
				if httpResult != nil {
					return httpResult
				}
				<-runCtx.Done()
				return nil
			}
			serveRPC := func(ctx context.Context) error {
				close(rpcStarted)
				if mode == 4 {
					return rpcResult
				}
				<-ctx.Done()
				return rpcResult
			}
			done := make(chan error, 1)
			go func() {
				done <- coordinateRun(runCtx, cancel, serveHTTP, serveRPC)
			}()
			<-httpStarted
			<-rpcStarted
			if mode >= 2 {
				parentCancel()
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("seed %d step %d mode %d: coordinateRun did not return", seed, step, mode)
			}
			switch mode {
			case 0:
				bothErrors++
				if !errors.Is(err, errHTTP) || !errors.Is(err, errRPC) {
					t.Fatalf("seed %d step %d: err = %v, want both errors", seed, step, err)
				}
			case 1:
				httpOnly++
				if !errors.Is(err, errHTTP) || errors.Is(err, errRPC) {
					t.Fatalf("seed %d step %d: err = %v, want only HTTP error", seed, step, err)
				}
			case 2:
				parentCancelRPCError++
				if !errors.Is(err, errRPC) {
					t.Fatalf("seed %d step %d: err = %v, want RPC error after parent cancel", seed, step, err)
				}
			case 3:
				cleanEOF++
				if err != nil {
					t.Fatalf("seed %d step %d: err = %v, want nil", seed, step, err)
				}
			case 4:
				rpcOnly++
				if !errors.Is(err, errRPC) || errors.Is(err, errHTTP) {
					t.Fatalf("seed %d step %d: err = %v, want only RPC error", seed, step, err)
				}
			}
			parentCancel()
			cancel()
		}
	}
	if bothErrors == 0 || httpOnly == 0 || rpcOnly == 0 || cleanEOF == 0 || parentCancelRPCError == 0 {
		t.Fatalf("vacuous seeded shutdown run: both=%d httpOnly=%d rpcOnly=%d cleanEOF=%d parentCancelRPCError=%d",
			bothErrors, httpOnly, rpcOnly, cleanEOF, parentCancelRPCError)
	}
}

func TestConcurrentHTTPReviewRequests(t *testing.T) {
	handler := routes()
	goodBody := `{"kind":"plan","plan_id":"plan-1","lang":"en"}`
	var filesBody strings.Builder
	filesBody.WriteString(`{"kind":"plan","plan_id":"plan-1","lang":"en","result":{"snapshot":{"kind":"plan","content_hash":"sha256:` + strings.Repeat("a", 64) + `","files":[`)
	for i := 0; i < maxContextFiles+1; i++ {
		if i > 0 {
			filesBody.WriteByte(',')
		}
		filesBody.WriteString("{}")
	}
	filesBody.WriteString(`]},"text":"{\\"outcome\\":\\"no_blocking_found\\",\\"summary\\":\\"ok\\",\\"findings\\":[],\\"uncovered_scope\\":[\\"runtime\\"]}"}}`)
	findingsBody, err := jsonMarshalCardForTest(emptyFindingsReview(largeReviewCollection))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		body string
		want int
	}{
		{goodBody, http.StatusOK},
		{filesBody.String(), http.StatusBadRequest},
		{findingsBody, http.StatusUnprocessableEntity},
	}
	const workers, iterations = 8, 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations)
	var okCount, badRequestCount, unprocessableCount atomic.Int64
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				tc := cases[(w+i)%len(cases)]
				req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(tc.body))
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, req)
				if out.Code != tc.want {
					errCh <- fmt.Errorf("worker %d iter %d: status = %d, want %d", w, i, out.Code, tc.want)
					continue
				}
				switch out.Code {
				case http.StatusOK:
					okCount.Add(1)
				case http.StatusBadRequest:
					badRequestCount.Add(1)
				case http.StatusUnprocessableEntity:
					unprocessableCount.Add(1)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if okCount.Load() == 0 || badRequestCount.Load() == 0 || unprocessableCount.Load() == 0 {
		t.Fatalf("vacuous concurrent HTTP run: ok=%d badRequest=%d unprocessable=%d",
			okCount.Load(), badRequestCount.Load(), unprocessableCount.Load())
	}
}

func jsonMarshalCardForTest(text string) (string, error) {
	result := wire.ReviewRunResult{Snapshot: testSnapshot(), Text: text}
	raw, err := json.Marshal(card{Kind: "plan", PlanID: "plan-1", Lang: "en", Result: &result})
	return string(raw), err
}
