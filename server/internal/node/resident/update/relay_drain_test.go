package update

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
)

func TestRelayDrainZeroValueAllowsFreezeAndWaitStep(t *testing.T) {
	var d RelayDrain
	if !d.TryFreeze(true) {
		t.Fatal("zero RelayDrain TryFreeze(true) = false, want true")
	}
	d.Pause()
	d.Resume()

	rpcIdle := make(chan struct{})
	close(rpcIdle)
	if err := d.WaitStep(context.Background(), time.Time{}, rpcIdle); err != nil {
		t.Fatalf("WaitStep with closed rpcIdle: %v", err)
	}

	if err := d.WaitStep(context.Background(), time.Now().Add(-time.Millisecond), nil); err != nil {
		t.Fatalf("WaitStep with expired deadline: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.WaitStep(ctx, time.Time{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitStep with canceled ctx = %v, want context.Canceled", err)
	}
}

func TestRelayDrainSetAndDetach(t *testing.T) {
	p := netdiag.NewModelRelayProxy(nil)
	defer p.Close()

	var d RelayDrain
	d.Set(p)
	// Setting the same proxy is an idempotent no-op.
	d.Set(p)
	if !d.TryFreeze(true) {
		t.Fatal("TryFreeze(true) on idle proxy = false, want true")
	}
	d.Resume()

	// WaitStep returns immediately when proxy has no active requests.
	if err := d.WaitStep(context.Background(), time.Now().Add(time.Second), nil); err != nil {
		t.Fatalf("WaitStep on idle proxy: %v", err)
	}

	// Detaching clears the notifier cleanly.
	d.Set(nil)
	if !d.TryFreeze(true) {
		t.Fatal("TryFreeze(true) after Set(nil) = false, want true")
	}
}
