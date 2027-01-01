package update

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestWriterPauseProtocolModel drives the real request/acknowledgement code with a model of the helper that can
// disappear, and a user who can cancel, at every point. Whatever the order:
//   - writers run at the end, and resume exactly once for each pause;
//   - the helper captures only while they are paused, and continues only after they resumed;
//   - a cancellation either stops the backup before the pause or does not reach it at all.
func TestWriterPauseProtocolModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// The helper's last act. Every prefix of the protocol is a possible crash.
		last := rapid.SampledFrom([]string{"exits at once", "sends noise", "asks to pause", "reads the pause", "asks to resume", "reads the resume"}).Draw(rt, "helper")
		pauseFails := rapid.Bool().Draw(rt, "pause fails")
		cancelAt := rapid.SampledFrom([]string{"never", "before", "with the request", "while paused", "after resume"}).Draw(rt, "cancel")
		spin := rapid.IntRange(0, 200).Draw(rt, "delay")

		var mu sync.Mutex
		paused, pauses, resumes := false, 0, 0
		state := func() bool { mu.Lock(); defer mu.Unlock(); return paused }
		attempt, cancel := context.WithCancel(context.Background())
		defer cancel()
		refused := errors.New("fixture pause failure")
		ctx, pause, stop := CancelUntilPause(context.Background(), attempt, func(context.Context) (func(), error) {
			mu.Lock()
			defer mu.Unlock()
			pauses++
			if pauseFails {
				return nil, refused
			}
			paused = true
			return func() { mu.Lock(); defer mu.Unlock(); paused, resumes = false, resumes+1 }, nil
		})
		defer stop()

		requests, requested, err := os.Pipe()
		if err != nil {
			rt.Fatal(err)
		}
		acked, acks, err := os.Pipe()
		if err != nil {
			rt.Fatal(err)
		}
		defer requests.Close()
		defer acks.Close()
		var background sync.WaitGroup
		captured, continued := false, false
		background.Go(func() { // the helper process: its pipe ends close when it exits
			defer acked.Close()
			defer requested.Close()
			ack := make([]byte, 1)
			ask := func(message byte) bool {
				if _, err := requested.Write([]byte{message}); err != nil {
					return false
				}
				_, err := io.ReadFull(acked, ack)
				return err == nil && ack[0] == message
			}
			if cancelAt == "before" {
				cancel()
			}
			switch last {
			case "exits at once":
				return
			case "sends noise":
				_, _ = requested.Write([]byte("R"))
				return
			case "asks to pause":
				_, _ = requested.Write([]byte("Q"))
				return
			}
			if cancelAt == "with the request" {
				background.Go(func() {
					for range spin {
						_ = ctx.Err()
					}
					cancel()
				})
			}
			if !ask('Q') {
				return
			}
			captured = true
			if !state() {
				rt.Error("the helper captured while writers were running")
			}
			if cancelAt == "while paused" {
				cancel()
			}
			if last == "reads the pause" {
				return
			}
			if last == "asks to resume" {
				_, _ = requested.Write([]byte("R"))
				return
			}
			if !ask('R') {
				rt.Error("the hub did not confirm the resume")
				return
			}
			continued = true
			if state() {
				rt.Error("the helper continued while writers were paused")
			}
			if cancelAt == "after resume" {
				cancel()
			}
		})

		done := make(chan error, 1)
		background.Go(func() { done <- coordinateWriters(ctx, pause, requests, acks); acks.Close() })
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			rt.Fatal("the hub never finished coordinating")
		}
		background.Wait()

		if paused || resumes > 1 || pauses > 1 || (pauses == 1 && !pauseFails) != (resumes == 1) {
			rt.Fatalf("paused %t, %d pauses, %d resumes", paused, pauses, resumes)
		}
		if captured && (pauseFails || pauses == 0) {
			rt.Fatal("the helper captured without a pause")
		}
		if continued && ctx.Err() != nil {
			rt.Fatal("a late cancellation reached a backup that had paused")
		}
		asked := last != "exits at once" && last != "sends noise"
		switch {
		case !asked:
			if err != nil || pauses != 0 {
				rt.Fatalf("no request, but %v and %d pauses", err, pauses)
			}
		case pauses == 0:
			if !errors.Is(err, context.Canceled) || cancelAt == "never" {
				rt.Fatalf("no pause without a cancellation: %v", err)
			}
			// The refusal can return just before the cancellation reaches the helper, which runs on its own goroutine.
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
				rt.Fatal("the cancellation never reached the helper")
			}
		case cancelAt == "before":
			rt.Fatal("paused after the cancellation")
		case pauseFails != errors.Is(err, refused):
			rt.Fatalf("pause failure %t reported as %v", pauseFails, err)
		}
	})
}
