package updateprogram

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAssistantGatePausesAndResumes(t *testing.T) {
	var g AssistantGate
	ctx := context.Background()
	if err := g.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	resumed := make(chan bool, 1)
	go func() { resumed <- g.WaitResumed(ctx) }()
	select {
	case <-resumed:
		t.Fatal("the supervisor resumed while paused")
	case <-time.After(30 * time.Millisecond):
	}
	if g.Register(make(chan struct{}), func() {}) {
		t.Fatal("a child was registered while paused")
	}
	g.Start()
	select {
	case ok := <-resumed:
		if !ok {
			t.Fatal("the supervisor did not resume")
		}
	case <-time.After(time.Second):
		t.Fatal("resume did not wake the supervisor")
	}

	// A running child is stopped and pause waits for its exit.
	exit := make(chan struct{})
	cancelled := make(chan struct{})
	if !g.Register(exit, func() { close(cancelled) }) {
		t.Fatal("a child was not registered")
	}
	done := make(chan error, 1)
	go func() { done <- g.Pause(ctx) }()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("Pause did not cancel the child")
	}
	select {
	case err := <-done:
		t.Fatalf("pause returned before the child exited: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if paused := g.Unregister(); !paused {
		t.Fatal("the supervisor lost the pause")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.Start()
}

func TestAssistantGateAsksOnlyBeforeItStopsAChild(t *testing.T) {
	var g AssistantGate
	if err := g.Ask(func() error { t.Error("asked without a child"); return nil }); err != nil || g.Asked() {
		t.Fatalf("without a child: %v, asked %t", err, g.Asked())
	}
	g.Register(make(chan struct{}), func() {})
	refusal := IdleRefusal("m1", "native_idle_proof_missing")
	if err := g.Ask(func() error { return refusal }); !errors.Is(err, refusal) || g.Asked() {
		t.Fatalf("a computer at work: %v, asked %t", err, g.Asked())
	}
	if err := g.Ask(func() error { return nil }); err != nil || !g.Asked() {
		t.Fatalf("idle computers: %v, asked %t", err, g.Asked())
	}
	g.Start() // the switch did not come
	if g.Asked() {
		t.Fatal("the answer outlived the pause")
	}
}
