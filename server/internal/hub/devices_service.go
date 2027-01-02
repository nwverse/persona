package hub

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
)

const kindService = "service"

func (h *Hub) connectors() trust.Connectors[*Machine, *busConn] {
	return trust.NewConnectors(h.machineAccess(), h.reg(), h.centerStore(), connectorIO{h})
}

// connectorIO keeps the hub's key and manager transport at the edge.
type connectorIO struct{ h *Hub }

func (p connectorIO) OpenToken(token string) (string, error) {
	tok, err := p.h.openKey(token)
	if err != nil {
		return "", fmt.Errorf("读不出连接器的凭据：%w", err)
	}
	return tok, nil
}
func (p connectorIO) SealToken(token string) (string, error) { return p.h.sealKey(token) }
func (p connectorIO) Pair(ctx context.Context, owner string, req devicewire.PairConnector) (string, string, error) {
	_ = p.h.waitDevicesFor(ctx, owner)
	out, err := buswire.Call(ctx, p.h.managerCaller(owner), devicewire.PairConnectorMethod, req)
	if errors.Is(err, errBusOffline) {
		return "", "", errAssistantOffline
	}
	if err != nil {
		return "", "", err
	}
	return out.Address, out.Version, nil
}
