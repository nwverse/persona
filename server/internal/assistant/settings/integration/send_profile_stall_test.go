package integration_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// profileStallStore holds every read of the assistant's profile, once armed, until released or until the reader's
// context ends, as a store stuck on that row would.
type profileStallStore struct {
	*platformtest.MemStore
	armed   atomic.Bool
	release chan struct{}
}

func (s *profileStallStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == settings.ProfileKey && s.armed.Load() {
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.MemStore.Setting(ctx, key, out)
}

// stalledService is a service whose store holds every read of the assistant's profile, once armed, until the test ends
// or the reader's context does; warm reads and caches the profile first, as a running manager has it.
func stalledService(t *testing.T, warm bool) (*assistant.Service, *profileStallStore) {
	t.Helper()
	st := &profileStallStore{MemStore: platformtest.NewBase(t).MemStore(), release: make(chan struct{})}
	node := &g.Node{Machine: "server", Cards: make(chan proto.Interaction, 16), Rows: []proto.Session{{
		MachineID: "server", SessionID: "conv", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle}}}
	s := assistant.New(assistant.Options{Store: func() assistant.Store { return st }, Hub: node, Devices: node.Fleet(),
		Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(st.release) }) // runs first: the stuck reads end before the service closes
	// A whole send reads the profile and caches it.
	if warm {
		if _, err := s.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "conv",
			Params: map[string]any{"text": "warm", "client_msg_id": "warm-1"}}); err != nil {
			t.Fatalf("the warming send: %v", err)
		}
	}
	st.armed.Store(true)
	if warm {
		stale, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		s.ProfileChanged(stale) // the cached profile goes stale; reloading it now waits on the store
		cancel()
	}
	return s, st
}

// sendsWithinItsDeadline sends a message with a 300 ms deadline and fails the test if the send outlives it by seconds.
func sendsWithinItsDeadline(t *testing.T, s *assistant.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.SendParams(ctx, assistant.SendParams{MachineID: "server", SessionID: "conv",
			Params: map[string]any{"text": "hi", "client_msg_id": "stall-1"}})
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the send waited for the stuck profile read past its own 300 ms deadline")
	}
}

// With the cached profile stale and every read of it stuck in the store, a message send returns within its own
// deadline: noting its input reads nothing, the session inventory's decoration reads the settings as last read, and
// the reads the send itself needs wait only as long as its context (#41936).
func TestSendReturnsWithinItsDeadlineWhileTheProfileReadIsStuck(t *testing.T) {
	s, _ := stalledService(t, true)
	sendsWithinItsDeadline(t, s)
}

// Before any profile was read, with every read of it stuck in the store, a message send still returns within its own
// deadline: the decoration takes each setting's default rather than waiting (#41936).
func TestSendReturnsWithinItsDeadlineWhenTheFirstProfileReadIsStuck(t *testing.T) {
	s, _ := stalledService(t, false)
	sendsWithinItsDeadline(t, s)
}
