package hub

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

func init() {
	handleTypedBus(extwire.WebBundlePruneMethod, "custom Web page: ", (*Hub).busWebBundlePrune)
	handleTypedBus(extwire.WebBundleOwnerMethod, "custom Web page: ", (*Hub).busWebBundleOwner)
	handleTypedBus(extwire.WebBundleUseMethod, "custom Web page: ", (*Hub).busWebBundleUse)
}

func (h *Hub) webBundles() httpauth.WebBundles {
	return httpauth.WebBundles{
		Proofs: &h.ext.webBundleOwnerProofs, Store: func() httpauth.WebBundleLedger { s, _ := h.store.(httpauth.WebBundleLedger); return s },
		Issuer: h.hubID, Member: func() bool { return h.peerComponent().IsMember() },
		Principal: func(ctx context.Context) (httpauth.Principal, bool) {
			p, ok := ctx.Value(principalKey{}).(principal)
			return p.facts(), ok
		},
		Token: h.cfg.Token, Hash: hashToken,
		Owner: func(w http.ResponseWriter, r *http.Request) (string, bool) { return h.owner(w, r, h.byRequest) },
		Relay: func(w http.ResponseWriter, r *http.Request, id string) { h.relayTo(w, r, false, id) }, Revoked: h.webBundleGrantRevoked,
	}
}
func (h *Hub) webBundleGrantRevoked(manager string, grant extwire.WebBundleGrantID) {
	if grant != "" {
		event := extwire.WebBundleRevokedEvent{Type: extwire.EventWebBundleGrantRevoked, Manager: manager, GrantID: grant}
		topic := string(event.Type)
		_ = h.notifyBus(manager, topic, grant)
		raw, _ := json.Marshal(event)
		h.broadcastRaw(topic, raw)
	}
}

func (h *Hub) busWebBundlePrune(ctx context.Context, c *busConn, p extwire.WebBundleInstallation) (buswire.None, error) {
	return h.webBundles().Prune(ctx, c.managerID(), p)
}

func (h *Hub) busWebBundleOwner(ctx context.Context, c *busConn, p extwire.WebBundleOwnerCommand) (extwire.WebBundleOwnerReply, error) {
	return h.webBundles().Command(ctx, c.managerID(), p)
}

func (h *Hub) busWebBundleUse(ctx context.Context, c *busConn, p extwire.WebBundleUse) (buswire.None, error) {
	return h.webBundles().Use(ctx, c.managerID(), p)
}
