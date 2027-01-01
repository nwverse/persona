package hub

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
)

const featureMachineRename = "machine_rename"

func (h *Hub) naming() trust.Naming[*Machine, *busConn] {
	return h.machineTrust().Naming((*Machine).setName, h.linkSwitchUnderWay, keeperErr)
}

func (h *Hub) machineRenameRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineRenameRoute(api, h.machineDeps())
}

func init() {
	handleTypedBus(devicewire.RenameMethod, devicewire.MethodRename+": ", func(h *Hub, ctx context.Context, c *busConn, p devicewire.Rename) (devicewire.RenameReply, error) {
		return h.naming().RenameFromLink(ctx, c, p, h.userLang)
	})
}
