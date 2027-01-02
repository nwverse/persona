package companions

import (
	"context"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
)

func helloFixture(t *testing.T) (*fixture, <-chan struct{}) {
	f := newFixture(t, "runtime.sock")
	wake := make(chan struct{}, 1)
	f.run.check = wake
	return f, wake
}

func wantCompanionSocketWake(t *testing.T, wake <-chan struct{}, want bool) {
	t.Helper()
	var woke bool
	select {
	case <-wake:
		woke = true
	default:
	}
	if woke != want {
		t.Fatalf("socket worker wake = %t, want %t", woke, want)
	}
}

func TestCompanionHelloTimeoutsShareSocketCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("early checks are for the Unix runtime socket")
	}
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		rh, wake := helloFixture(t)
		var agy, opencode companionHello
		defer agy.watch(ctx, rh.run, &rh.agy.checks, nil)()
		gap := companionCheckWindow / 2
		synctest.Sleep(gap)
		defer opencode.watch(ctx, rh.run, &rh.opencode.checks, nil)()
		synctest.Sleep(companionHelloGrace - gap - time.Nanosecond)
		wantCompanionSocketWake(t, wake, false)
		synctest.Sleep(time.Nanosecond)
		wantCompanionSocketWake(t, wake, true)
		// A worker could have drained the first wake before this second timeout.
		synctest.Sleep(gap)
		wantCompanionSocketWake(t, wake, false)
		synctest.Sleep(2 * companionHelloGrace)
		wantCompanionSocketWake(t, wake, false)
	})
}

func TestCompanionHelloWaitEndsWithLaunch(t *testing.T) {
	for _, reason := range []string{"registered before start returned", "registered after start", "runner exited", "yielded", "context canceled", "named pipe"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				rh, wake := helloFixture(t)
				rh.opencode.begin("builtin-test")
				register := func() {
					conn, hello := startOpencodeHello(t, ctx, rh, "opencode", "builtin-test")
					if err := <-hello; err != nil {
						conn.Close()
						t.Fatal(err)
					}
					_ = conn.Close()
				}
				if reason == "registered before start returned" {
					register()
				}
				if reason == "named pipe" {
					rh.run.pipe = true
				}
				exited := make(chan struct{})
				stop := rh.opencode.watchHello(ctx, rh.run, &rh.opencode.checks, exited)
				defer stop()
				switch reason {
				case "registered after start":
					register()
				case "runner exited":
					close(exited)
				case "yielded":
					stop()
				case "context canceled":
					cancel()
				}
				synctest.Sleep(companionHelloGrace)
				wantCompanionSocketWake(t, wake, false)
			})
		})
	}
}

func TestCompanionHelloIgnoresExternalAndPreviousInstances(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("early checks are for the Unix runtime socket")
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rh, wake := helloFixture(t)
		var previous companionHello
		stopPrevious := previous.watch(ctx, rh.run, &rh.opencode.checks, nil)
		stopPrevious()
		rh.opencode.begin("previous")
		pending, err := rh.Prepare(ctx, runtimeowner.Incoming(rh.reg.Add(nil), runtimewire.Hello{Runtime: "opencode", Instance: "previous"}))
		defer pending.Release()
		if err != nil {
			t.Fatal(err)
		}
		rh.opencode.begin("current")
		defer rh.opencode.watchHello(ctx, rh.run, &rh.opencode.checks, nil)()
		pending.Registered()
		for _, id := range []string{"opencode" + "-external", "opencode"} {
			conn, hello := startOpencodeHello(t, ctx, rh, id, "previous")
			defer conn.Close()
			if err := <-hello; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Sleep(companionHelloGrace)
		wantCompanionSocketWake(t, wake, true)
	})
}
