package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/rpc"
)

func openRealManagerSend(t *testing.T, refusal error) (func(string) *httptest.ResponseRecorder, clientoptest.ReadSetting, func() int) {
	t.Helper()
	h, n := quietRelayHub(t)
	n.mu.Lock()
	n.sendErr = func(map[string]any) error { return refusal }
	n.mu.Unlock()
	send := func(body string) *httptest.ResponseRecorder {
		return postUserMessage(h, n.m, "main-0001", body)
	}
	return send, h.store.Setting, n.sent
}

func TestSendDuringCompactionIsKeptByTheRealManager(t *testing.T) {
	clientoptest.CheckCompactionReceipt(t, openRealManagerSend)
}

func TestColdAssistantBusyReceipt(t *testing.T) {
	clientoptest.CheckColdAssistantBusyReceipt(t, openRealManagerSend)
}

// The node leaves a direct send to an idle, unloaded conversation for its kept delivery. The app has its 202 at once,
// and the manager's own send reaches the node right after, well before the first busy retry at 15 seconds (#53222).
func TestColdAssistantSendIsDispatchedRightAfterItsReceipt(t *testing.T) {
	h, n := quietRelayHubWith(t, func(h *Hub) {
		h.bus.idents = &memIdents{}
		mux := http.NewServeMux()
		h.busRoutes(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		dialAssistant(t, h, srv.URL, true)
	})
	refusals := 0
	n.mu.Lock()
	n.sendErr = func(map[string]any) error {
		if refusals++; refusals == 1 {
			return &rpc.Error{Code: assistantwire.CodeConversationBusy, Data: json.RawMessage(`{"delivered":"none","reason":"waking"}`)}
		}
		return nil
	}
	n.mu.Unlock()
	w := postUserMessage(h, n.m, "main-0001", `{"text":"hello","client_msg_id":"cold-input"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"delivered":"later"`) || !strings.Contains(w.Body.String(), `"blocker":"waking"`) {
		t.Fatalf("answer: %d %s, want 202 with the message kept as waking", w.Code, w.Body)
	}
	eventually(t, 5*time.Second, "the kept message delivered", func() bool {
		var saved map[string][]struct{ ID string }
		ok, err := h.store.Setting(t.Context(), "assistant.undelivered", &saved)
		return ok && err == nil && len(saved["main-0001"]) == 0 && n.sent() == 2
	})
}
