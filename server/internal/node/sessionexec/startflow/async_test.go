package startflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A start that fails at once (here: no terminal host) can finish before startAsync answers. The answer is the session
// as it was when the start began, never one the start goroutine is updating (go test -race caught the read of the
// record racing finish).
func TestStartAsyncAnswersBeforeAFastFailure(t *testing.T) {
	n := new(State)
	t.Cleanup(n.Close)

	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("11111111-2222-3333-4444-%012d", i)
		s, err := n.Start(id, unavailableTerminal{id}, silentView{}, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if s.SessionID != id || !s.Starting || s.Status != proto.StatusIdle || s.StartError != "" {
			t.Fatalf("answered %+v, want the starting session", s)
		}
		// Wait on the record's channel, not through the log: taking the log's lock here would order this read before
		// finish for the race detector and hide the race this test is for. Only this goroutine writes the map.
		r := n.m[id]
		<-r.done
		if r.err == nil {
			t.Fatalf("start %s should fail without a terminal host", id)
		}
	}
}

func TestStartAsyncAllowsExpiredFailedID(t *testing.T) {
	n := new(State)
	t.Cleanup(n.Close)

	const id = "11111111-2222-3333-4444-555555555555"
	if _, err := n.Start(id, unavailableTerminal{id}, silentView{}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	first := n.get(id)
	if first == nil {
		t.Fatal("the first start has no record")
	}
	<-first.done
	if first.err == nil {
		t.Fatal("the first start should fail without a terminal host")
	}
	if _, err := n.Start(id, unavailableTerminal{id}, silentView{}, time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "already starting") {
		t.Fatalf("an unexpired failed ID must still refuse a duplicate: %v", err)
	}

	n.mu.Lock()
	first.ended = time.Now().Add(-startFailedFor - time.Second)
	n.mu.Unlock()
	if got := n.Listed(nil); len(got) != 0 {
		t.Fatalf("the expired failure should no longer be listed: %+v", got)
	}
	s, err := n.Start(id, unavailableTerminal{id}, silentView{}, time.Now().UTC())
	if err != nil {
		t.Fatalf("the expired failed ID must be retryable: %v", err)
	}
	if s == nil || !s.Starting {
		t.Fatalf("the retry must answer as a new starting session: %+v", s)
	}
	second := n.get(id)
	if second == nil || second == first {
		t.Fatal("the retry must have a distinct start record")
	}
	<-second.done
	if second.err == nil {
		t.Fatal("the retry's worker should run and fail again without a terminal host")
	}
}

type unavailableTerminal struct{ id string }

func (f unavailableTerminal) Row(at time.Time) proto.Session {
	return proto.Session{SessionID: f.id, Status: proto.StatusIdle, Starting: true, UpdatedAt: at}
}
func (unavailableTerminal) Context() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
func (unavailableTerminal) Run(context.Context, string) error { return errors.New("no terminal") }
func (unavailableTerminal) Secret() bool                      { return false }
func (unavailableTerminal) Reserve(time.Time)                 {}

type silentView struct{}

func (silentView) NotifySessions()        {}
func (silentView) Project(*proto.Session) {}
