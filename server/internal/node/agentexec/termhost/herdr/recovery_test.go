package herdr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type stubRecoveryHost struct {
	sock string
	stop func(context.Context) error
}

func (h *stubRecoveryHost) RecycleSocket() string                 { return h.sock }
func (h *stubRecoveryHost) RecycleStop(ctx context.Context) error { return h.stop(ctx) }

type stubRecoveryDeps struct {
	refreshes atomic.Int32
	starts    atomic.Int32
	startErr  error
	alive     atomic.Bool
	onLog     func(string)
}

func (d *stubRecoveryDeps) Logf(format string, args ...any) {
	if d.onLog != nil {
		d.onLog(fmt.Sprintf(format, args...))
	}
}
func (d *stubRecoveryDeps) StrictRefresh(context.Context, RecoveryHost) error {
	d.refreshes.Add(1)
	return nil
}
func (d *stubRecoveryDeps) StartServer(context.Context, RecoveryHost, string) error {
	d.starts.Add(1)
	return d.startErr
}
func (d *stubRecoveryDeps) Alive(context.Context, string) bool { return d.alive.Load() }

func TestRecoverStartPaneHappyAndCooldown(t *testing.T) {
	var s Starter
	deps := &stubRecoveryDeps{}
	deps.alive.Store(true)
	var stops atomic.Int32
	h := &stubRecoveryHost{
		sock: "/tmp/herdr.sock",
		stop: func(context.Context) error {
			stops.Add(1)
			return nil
		},
	}

	if err := RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown); err != nil {
		t.Fatalf("first recycle failed: %v", err)
	}
	if stops.Load() != 1 || deps.starts.Load() != 1 || deps.refreshes.Load() != 2 {
		t.Fatalf("stops=%d starts=%d refreshes=%d, want 1/1/2", stops.Load(), deps.starts.Load(), deps.refreshes.Load())
	}

	// Second call inside cooldown skips another stop/start and succeeds once socket answers.
	if err := RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown); err != nil {
		t.Fatalf("cooldown path failed: %v", err)
	}
	if stops.Load() != 1 || deps.starts.Load() != 1 {
		t.Fatalf("cooldown must suppress second recycle: stops=%d starts=%d", stops.Load(), deps.starts.Load())
	}
}

func TestRecoverStartPaneFailedRecycleDoesNotPoisonCooldown(t *testing.T) {
	var s Starter
	deps := &stubRecoveryDeps{}
	var stops atomic.Int32
	h := &stubRecoveryHost{
		sock: "/tmp/herdr.sock",
		stop: func(context.Context) error {
			if stops.Add(1) == 1 {
				return errors.New("server is busy")
			}
			return nil
		},
	}

	if err := RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown); err == nil {
		t.Fatal("first recycle must fail when stop fails")
	}
	if err := RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown); err != nil {
		t.Fatalf("second recycle after failed stop must not be suppressed by cooldown: %v", err)
	}
	if stops.Load() != 2 || deps.starts.Load() != 1 {
		t.Fatalf("stops=%d starts=%d, want 2/1", stops.Load(), deps.starts.Load())
	}
}

func TestRecoverStartPaneConcurrentWaiterSharesInFlightFailure(t *testing.T) {
	var s Starter
	waiterLogged := make(chan struct{})
	var waiterOnce sync.Once
	deps := &stubRecoveryDeps{
		onLog: func(line string) {
			if strings.Contains(line, "already in flight") {
				waiterOnce.Do(func() { close(waiterLogged) })
			}
		},
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var stops atomic.Int32
	stopErr := errors.New("server is busy")
	h := &stubRecoveryHost{
		sock: "/tmp/herdr.sock",
		stop: func(context.Context) error {
			if stops.Add(1) == 1 {
				close(entered)
			}
			<-release
			return stopErr
		},
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[0] = RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown)
	}()
	<-entered
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[1] = RecoverStartPane(deps, context.Background(), &s, h, RecycleCooldown)
	}()
	<-waiterLogged
	close(release)
	wg.Wait()

	if stops.Load() != 1 {
		t.Fatalf("stops=%d, want 1 shared attempt", stops.Load())
	}
	for i, err := range errs {
		if !errors.Is(err, stopErr) {
			t.Fatalf("caller %d err = %v, want %v", i, err, stopErr)
		}
	}
}
