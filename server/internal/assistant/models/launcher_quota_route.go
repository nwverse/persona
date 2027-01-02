package models

import (
	"cmp"
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// launcherQuotaRoute says whose quota l's sessions on machine draw on, by the binding dispatch reads headroom with
// (GatewayPoolFor), so that a client shows that quota without working the binding out from names and addresses. The
// routes of one answer share keys (machineKeysOnce).
func (c *Component) launcherQuotaRoute(ctx context.Context, machine string, l proto.Launcher, keys func() (map[string][]MachineKey, error)) *assistantwire.LauncherQuotaRoute {
	if pool, ok := c.GatewayPoolFor(ctx, machine, l.Name); ok {
		return &assistantwire.LauncherQuotaRoute{Source: proto.PublicUsageSource(pool.Source), Provider: canonicalHeadroomProvider(pool.Provider), ModelPools: c.channelModelPools(ctx, l.Name)}
	}
	// An address or a key of its own is a paid API, or a gateway no usage source reads: neither is the quota of the
	// accounts the computer is signed in to.
	if cmp.Or(strings.TrimSpace(l.BaseURL), strings.TrimSpace(c.launcherBaseURL(ctx, machine, l.Name))) != "" {
		return &assistantwire.LauncherQuotaRoute{}
	}
	m, managed := c.ManagedNamed(ctx, l.Name)
	if !managed {
		return &assistantwire.LauncherQuotaRoute{Local: true}
	}
	if m.KeySealed != "" || m.Kind != "" && m.Kind != "launcher" {
		return &assistantwire.LauncherQuotaRoute{}
	}
	// The key that counts is the one machine runs with. While the machines' own keys cannot be read, nothing says that
	// it has none.
	own, err := keys()
	return &assistantwire.LauncherQuotaRoute{Local: err == nil && c.keySealedFor(m, own[m.Name], machine) == ""}
}

// machineKeysOnce is launcherMachineKeys, read when first asked for and only then: a failed read stays failed, so that
// one answer about many launchers does not ask a failing store for each.
func (c *Component) machineKeysOnce(ctx context.Context) func() (map[string][]MachineKey, error) {
	return sync.OnceValues(func() (map[string][]MachineKey, error) { return c.launcherMachineKeys(ctx) })
}

// channelModelPools are the models of launcher's channel whose use is counted under another name (channelPoolModel). An
// empty name is one that is not fit for a client: it then knows that the model's own windows are not the ones to read.
func (c *Component) channelModelPools(ctx context.Context, launcher string) map[string]string {
	l, ok := c.ManagedNamed(ctx, launcher)
	if !ok || l.Channel == "" {
		return nil
	}
	var out map[string]string
	catalog, _ := c.channelCatalog(ctx)
	for _, ch := range catalog {
		if ch.Name != l.Channel {
			continue
		}
		for _, m := range ch.supply().Models {
			if model := proto.PublicModelName(m.Canonical); model != "" && m.QuotaPool != "" && m.QuotaPool != m.Canonical {
				if out == nil {
					out = map[string]string{}
				}
				out[model] = proto.PublicModelName(m.QuotaPool)
			}
		}
	}
	return out
}
