package codexdaemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// Run the actual production path: 101 succeeds, then initialize loses the socket.
// An accepted handshake resets earlier refusals even when initialize then fails.
func TestCodexRejectRunResetsOnAcceptedHandshake(t *testing.T) {
	accepted := make(chan bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			accepted <- false
			return
		}
		defer ws.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		_, b, err := ws.Read(ctx)
		var req agentexec.CodexMessage
		_ = json.Unmarshal(b, &req)
		accepted <- err == nil && req.Method == "initialize"
		// Close after the actual initialize request, proving the HTTP upgrade worked.
	}))
	defer srv.Close()
	n := remoteTestNode(t)
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http")
	t0 := time.Now().Add(-10 * time.Second)
	n.mu.Lock()
	n.noteRejected(endpoint, 401, t0)
	n.noteRejected(endpoint, 401, t0.Add(5*time.Second))
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := &Remote{pool: n, spec: proto.CodexServer{ID: "reject-reset", Endpoint: endpoint}, ctx: ctx, cancel: cancel, done: make(chan struct{}), threads: map[string]Thread{}, asks: map[string]*remoteAsk{}, finished: map[string]bool{}}
	n.mu.Lock()
	n.remotes[c.spec.ID] = c
	n.mu.Unlock()
	c.run()
	select {
	case ok := <-accepted:
		if !ok {
			t.Fatal("server did not observe initialize after successful 101")
		}
	default:
		t.Fatal("server did not complete the handshake")
	}
	n.mu.Lock()
	lines := n.noteRejected(endpoint, 401, time.Now())
	pending := n.rejectLog.PendingCount(endpoint)
	n.mu.Unlock()
	if len(lines) != 1 || !strings.Contains(lines[0], "attempts=1 ") {
		t.Fatalf("101 succeeded but next 401 was not logged immediately: lines=%q pending=%d", lines, pending)
	}
}
