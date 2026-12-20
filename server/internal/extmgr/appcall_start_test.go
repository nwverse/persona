package extmgr

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// An app call that comes in while Run is still starting everything waits for the start, bounded, instead of being
// answered offline at once: the assistant answers the routes the hub relays (the channel list) as soon as it is on
// the bus, before the extensions here have started (#36386). A stopped manager still answers offline at once.
func TestAppCallWaitsForTheStart(t *testing.T) {
	starting := &Manager{started: make(chan struct{}), stopped: make(chan struct{})}
	ready := make(chan bool, 1)
	go func() { ready <- starting.readyWithin(context.Background(), 5*time.Second) }()
	select {
	case ok := <-ready:
		t.Fatalf("readyWithin answered %v before the start", ok)
	case <-time.After(50 * time.Millisecond):
	}
	close(starting.started)
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("not ready once started")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after the start")
	}

	never := &Manager{started: make(chan struct{}), stopped: make(chan struct{})}
	began := time.Now()
	if never.readyWithin(context.Background(), 100*time.Millisecond) {
		t.Fatal("ready with no start")
	}
	if waited := time.Since(began); waited < 100*time.Millisecond || waited > 3*time.Second {
		t.Fatalf("waited %s for a start that does not come, want its 100ms bound", waited)
	}

	stopped := &Manager{started: make(chan struct{}), stopped: make(chan struct{})}
	close(stopped.stopped)
	began = time.Now()
	_, handled, err := stopped.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList})
	if !handled || !errors.Is(err, errAssistantOffline) {
		t.Fatalf("a stopped manager answered handled=%v, %v; want offline", handled, err)
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("a stopped manager waited %s before answering offline", waited)
	}
}
