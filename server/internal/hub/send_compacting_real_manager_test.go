package hub

import (
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

func openRealManagerSend(t *testing.T, loops bool, refuse func() error) (func(string) *httptest.ResponseRecorder, clientoptest.ReadSetting, func() int) {
	t.Helper()
	h, n := quietRelayHub(t, loops)
	n.mu.Lock()
	n.sendErr = func(map[string]any) error { return refuse() }
	n.mu.Unlock()
	return func(body string) *httptest.ResponseRecorder {
		return postUserMessage(h, n.m, "main-0001", body)
	}, h.store.Setting, n.sent
}

func TestSendDuringCompactionIsKeptByTheRealManager(t *testing.T) {
	clientoptest.CheckCompactionReceipt(t, openRealManagerSend)
}

func TestColdAssistantBusyReceipt(t *testing.T) {
	clientoptest.CheckColdAssistantBusyReceipt(t, openRealManagerSend)
	clientoptest.CheckWakingSendFollowsItsReceipt(t, openRealManagerSend)
}
