package hub

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/push"
)

// openWebDevicesLocked is every device with a connection now: by the device id its client_hello named, else by its
// credential (a page from before it named one). h.mu is held.
func (h *Hub) openWebDevicesLocked() push.OpenPages {
	open := push.OpenPages{}
	for c := range h.clients {
		open.Add(c.helloDevice(), c.device)
	}
	return open
}

// helloDevice is the device id c's client_hello named ("": none).
func (c *client) helloDevice() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.meta.DeviceID)
}

// webPushCredential is the credential a request subscribes as: its device token, none for the hub's own token or a
// pairing token about to be traded for one.
func webPushCredential(r *http.Request) string {
	id := principalOf(r.Context()).ID
	if strings.HasPrefix(id, "pair_") {
		return ""
	}
	return id
}
