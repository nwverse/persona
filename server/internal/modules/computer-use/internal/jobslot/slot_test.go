package jobslot

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestSlotConcurrentStartHasOneOwner proves the running check and the publish
// happen in one critical section: when many starts race for an idle slot,
// exactly one wins, the run function executes once, and the others are
// refused with the same in-progress message.
func TestSlotConcurrentStartHasOneOwner(t *testing.T) {
	t.Parallel()

	var slot Slot
	var started atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	finished := make(chan struct{})
	run := func(ctx context.Context, _ func(string)) error {
		started.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	then := func() { close(finished) }

	const contenders = 16
	gate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			errs <- slot.Start("install", run, then)
		}()
	}
	close(gate)
	wg.Wait()
	close(errs)

	won := 0
	rejected := 0
	for err := range errs {
		if err == nil {
			won++
			continue
		}
		if want := "正在安装，等它做完"; err.Error() != want {
			t.Fatalf("refusal = %q, want %q", err.Error(), want)
		}
		rejected++
	}
	if won != 1 {
		t.Fatalf("won %d starts, want exactly 1", won)
	}
	if rejected != contenders-1 {
		t.Fatalf("refused %d starts, want %d", rejected, contenders-1)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("winning job did not start")
	}
	if got := started.Load(); got != 1 {
		t.Fatalf("run started %d times, want exactly 1", got)
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("winning job did not finish after release")
	}
	if job := slot.Current(); job == nil || job.State != "done" {
		t.Fatalf("current job = %+v, want done", job)
	}
	slot.Reset()
}

func TestSlotCancelRapidStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"install", "grant", "open"}).Draw(rt, "kind")
		action := rapid.SampledFrom([]string{"done", "fail", "cancel", "cancel_install", "reset"}).Draw(rt, "action")
		var slot Slot
		defer slot.Reset()
		started := make(chan struct{})
		release := make(chan error, 1)
		runExited := make(chan struct{})
		var thenCalls atomic.Int32
		thenRan := make(chan struct{}, 1)
		err := slot.Start(kind, func(ctx context.Context, step func(string)) error {
			defer close(runExited)
			step("staged")
			close(started)
			select {
			case err := <-release:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}, func() {
			thenCalls.Add(1)
			select {
			case thenRan <- struct{}{}:
			default:
			}
		})
		if err != nil {
			rt.Fatalf("Start(%q) = %v, want nil", kind, err)
		}
		waitState := func(want string) {
			deadline := time.Now().Add(5 * time.Second)
			for {
				if job := slot.Current(); job != nil && job.State == want {
					return
				}
				if time.Now().After(deadline) {
					rt.Fatalf("slot state = %+v, want %q", slot.Current(), want)
				}
				<-time.After(time.Millisecond)
			}
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			rt.Fatal("job did not start")
		}
		job := slot.Current()
		if job == nil || job.State != "running" || job.Kind != kind || job.Step != "staged" {
			rt.Fatalf("running job = %+v, want kind %q step staged", job, kind)
		}
		if err := slot.Start(kind, func(context.Context, func(string)) error { return nil }, nil); err == nil ||
			!strings.Contains(err.Error(), jobVerb(kind)) {
			rt.Fatalf("second Start(%q) = %v, want in-progress refusal", kind, err)
		}

		switch action {
		case "done":
			release <- nil
			waitState("done")
			job = slot.Current()
			if job.Step != "" || job.Error != "" {
				rt.Fatalf("done job = %+v, want empty step/error", job)
			}
			select {
			case <-thenRan:
			case <-time.After(5 * time.Second):
				rt.Fatal("then callback did not run after done")
			}
			if thenCalls.Load() != 1 {
				rt.Fatalf("then calls = %d, want 1", thenCalls.Load())
			}
		case "fail":
			release <- errors.New("boom")
			waitState("failed")
			job = slot.Current()
			if job.Error != "boom" || thenCalls.Load() != 0 {
				rt.Fatalf("failed job = %+v thenCalls=%d", job, thenCalls.Load())
			}
		case "cancel":
			if !slot.Cancel() {
				rt.Fatal("Cancel on running job = false, want true")
			}
			waitState("cancelled")
			job = slot.Current()
			if job.Step != "" || job.Error != "" || thenCalls.Load() != 0 {
				rt.Fatalf("cancelled job = %+v thenCalls=%d", job, thenCalls.Load())
			}
			if slot.Cancel() || slot.CancelInstall() {
				rt.Fatal("Cancel/CancelInstall on terminal job = true, want false")
			}
		case "cancel_install":
			cancelled := slot.CancelInstall()
			if kind == "install" {
				if !cancelled {
					rt.Fatal("CancelInstall on running install = false, want true")
				}
				waitState("cancelled")
				if slot.Cancel() {
					rt.Fatal("Cancel after CancelInstall = true, want false")
				}
			} else {
				if cancelled {
					rt.Fatalf("CancelInstall on running %q = true, want false", kind)
				}
				if job := slot.Current(); job == nil || job.State != "running" {
					rt.Fatalf("CancelInstall changed %q job to %+v", kind, job)
				}
				if !slot.Cancel() {
					rt.Fatal("Cancel on running job = false, want true")
				}
				waitState("cancelled")
			}
			if thenCalls.Load() != 0 {
				rt.Fatalf("cancelled job ran then %d times", thenCalls.Load())
			}
		case "reset":
			slot.Reset()
			if slot.Current() != nil || slot.Cancel() || slot.CancelInstall() {
				rt.Fatal("Reset left current job or allowed Cancel")
			}
			select {
			case <-runExited:
			case <-time.After(5 * time.Second):
				rt.Fatal("Reset did not cancel running job")
			}
		}
	})
}
