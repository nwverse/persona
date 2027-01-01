package models

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ResolveModelRelayTarget authorizes and resolves a remote node's model.relay.dial request for provider on behalf of
// the connection's authoritative machine ID. The node passes only the logical provider/alias name; the manager checks
// existence, device scope, hub-relay opt-in, and resolves the authoritative upstream Base URL, Proxy and NoProxy from
// its own stored configuration (zero SSRF).
func (c *Component) ResolveModelRelayTarget(ctx context.Context, machine, provider string) (devices.ModelRelayTarget, error) {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeBadRequest),
			Message: "A managed provider name is required.",
		}
	}
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeUnavailable),
			Message: "Unable to read managed model providers.",
		}
	}
	i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == provider })
	if i < 0 || stored[i].Kind == proto.KindFallback || (stored[i].Kind == "api" && !MessagesAPI(stored[i].API)) {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeNotFound),
			Message: "No managed model provider named " + provider + ".",
		}
	}
	l := stored[i]
	if l.Local {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeNotEnabled),
			Message: "Local CLI launchers cannot be relayed through the hub.",
		}
	}
	switch l.Share {
	case ShareNone:
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeForbidden),
			Message: "Provider " + provider + " is not shared with computers.",
		}
	case ShareSelected:
		if !c.inScopeList(l.ScopeMachines, machine) {
			return devices.ModelRelayTarget{}, &rpc.Error{
				Code:    string(nodeproto.ModelRelayCodeForbidden),
				Message: "Provider " + provider + " is outside this computer's device scope.",
			}
		}
	}
	if !c.hubRelayEnabledFor(l, machine) {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeNotEnabled),
			Message: "Hub relay is not enabled for provider " + provider + " on this computer.",
		}
	}
	upstream := strings.TrimSpace(c.HubUpstreamBaseURL(ctx, l))
	if upstream == "" {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeNotEnabled),
			Message: "Provider " + provider + " has no gateway Base URL to relay.",
		}
	}
	u, err := url.Parse(upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return devices.ModelRelayTarget{}, &rpc.Error{
			Code:    string(nodeproto.ModelRelayCodeFailed),
			Message: "Provider " + provider + " has an invalid upstream Base URL.",
		}
	}
	return devices.NewModelRelayTarget(upstream, l.Proxy, l.NoProxy), nil
}
