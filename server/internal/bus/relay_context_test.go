package bus

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A page that goes away ends the check of its Start card at the assistant, and nothing else: a start goes on.
func TestRelayContextEndsOnlyACardsCheck(t *testing.T) {
	toManager, fromHub := io.Pipe()
	toHub, fromManager := io.Pipe()
	hub, manager := rpc.New("h", fromHub), rpc.New("m", fromManager)
	ended := make(chan bool, 1)
	manager.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			ended <- true
		case <-time.After(300 * time.Millisecond):
			ended <- false
		}
		return nil, nil
	}
	served := make(chan struct{}, 2)
	for peer, in := range map[*rpc.Peer]io.Reader{hub: toHub, manager: toManager} {
		go func() { _ = peer.Serve(t.Context(), in); served <- struct{}{} }()
	}
	t.Cleanup(func() {
		_, _ = fromHub.Close(), fromManager.Close()
		<-served
		<-served
	})
	for pattern, ends := range map[string]bool{assistantwire.RoutePlanPermissionPreview: true, assistantwire.RoutePlanPermissionStart: false, "GET /api/v1/todos": false} {
		page, leave := context.WithTimeout(t.Context(), 50*time.Millisecond)
		if err := hub.Call(RelayContext(page, pattern), "http.request", nil, nil); err == nil {
			t.Errorf("%s: answered", pattern)
		}
		leave()
		if got := <-ended; got != ends {
			t.Errorf("%s ended with its page: %t, want %t", pattern, got, ends)
		}
	}
}
