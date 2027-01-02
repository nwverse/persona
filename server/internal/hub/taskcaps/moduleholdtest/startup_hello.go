package moduleholdtest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// CheckStartupHello drives the real hub's authenticated client and manager sockets.
// The first client leaves while the manager is absent. A manager must still be
// able to connect, and the next legacy client must receive its complete first hello.
func CheckStartupHello(t *testing.T, h HubHarness) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	conn, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.BaseURL, "http")+"/api/v1/ws", &websocket.DialOptions{
		HTTPClient: h.Client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + h.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
	})
	cancel()
	if conn != nil {
		_ = conn.CloseNow()
		t.Fatal("cold-start client was upgraded before the default manager reported capabilities")
	}
	if !errors.Is(err, context.DeadlineExceeded) || response != nil {
		t.Fatalf("cold-start handshake: response=%v error=%v, want a bounded client cancellation without hello", response, err)
	}

	// This request stays pending across the bus handshake. No new protocol feature
	// is requested, matching clients that cannot understand a readiness extension.
	hello := make(chan []string, 1)
	go func() { hello <- ReadWSHello(t, h.BaseURL, h.Token) }()
	manager := dialManager(t, h, assistantwire.AssistantID, []string{"modules", "module.recording"})
	select {
	case features := <-hello:
		WantFeatures(t, "first authoritative hello after manager arrival", features, []string{"modules", "module.recording"}, nil)
	case <-time.After(5 * time.Second):
		t.Fatal("manager arrival did not release the pending client handshake")
	}
	WantFeatures(t, "subsequent legacy client", ReadWSHello(t, h.BaseURL, h.Token), []string{"modules", "module.recording"}, nil)
	// A deliberate disable remains authoritative; the admission gate must not
	// invent module.recording when the connected manager says it is off.
	manager.sendStatus(t, assistantwire.ManagerStatus{ModuleFeatures: []string{"modules"}})
	WantFeatures(t, "authoritative recording off", ReadWSHello(t, h.BaseURL, h.Token), []string{"modules"}, []string{"module.recording"})
}
