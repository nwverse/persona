package host

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRPCPipeDrainsFinalReplyAndEventsOnChildExit(t *testing.T) {
	var mu sync.Mutex
	var events []string
	lastEvent := make(chan struct{})
	var lastOnce sync.Once

	s := spec(t, "rpc_final_burst")
	s.Startup = true
	s.OnEvent = func(event string, _ json.RawMessage) {
		if event == "demo.slow_first" {
			// Slow handler: the child finishes writing the reply + final event and exits
			// while peer.Serve is still inside this callback.
			time.Sleep(250 * time.Millisecond)
		}
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
		if event == "demo.last_event" {
			lastOnce.Do(func() { close(lastEvent) })
		}
	}

	p := Start(context.Background(), s)
	defer p.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Wait(ctx); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	var reply string
	if err := p.Call(ctx, "demo.burstAndExit", struct{}{}, &reply); err != nil {
		t.Fatalf("Call demo.burstAndExit failed (final reply dropped on child exit): %v", err)
	}
	if reply != "final-ok" {
		t.Fatalf("Call demo.burstAndExit reply = %q, want %q", reply, "final-ok")
	}

	select {
	case <-lastEvent:
	case <-time.After(2 * time.Second):
		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		t.Fatalf("final event demo.last_event was dropped on child exit; saw events=%v", got)
	}
}

func TestRPCInitializePreservesWrongProtocolReplyOnImmediateExit(t *testing.T) {
	s := spec(t, "badproto_exit")
	s.Startup = true
	s.OnEvent = func(event string, _ json.RawMessage) {
		if event == "demo.init_notice" {
			// Hold peer.Serve briefly so the child writes its wrong_protocol reply and exits
			// before peer.Serve reads the next line from stdout.
			time.Sleep(250 * time.Millisecond)
		}
	}

	p := Start(context.Background(), s)
	defer p.Stop()

	waitState(t, p, StateError)
	_, why := p.Status()
	if !strings.Contains(why, "need newer host protocol") {
		t.Fatalf("Status error = %q, want wrong_protocol refusal containing %q", why, "need newer host protocol")
	}
}
