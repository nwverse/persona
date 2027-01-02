package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
)

// agyChannelFor resolves the isolated channel pool spec for an Antigravity launcher on demand. Native `agy` (or a
// managed agy launcher without API-key provider settings) returns nil so the companion routes it to the native OAuth pool.
func (n *Node) agyChannelFor(ctx context.Context, launcher string) (*panebind.ChannelSpec, error) {
	if n != nil && strings.HasPrefix(launcher, agyProfilePrefix) {
		id := strings.TrimPrefix(launcher, agyProfilePrefix)
		env, err := enabledAgyProfileEnv(n.home, id)
		if err != nil {
			return nil, err
		}
		identity, signedIn, err := readAgyProfileSignIn(n.home, id)
		if err != nil {
			return nil, err
		}
		if !signedIn {
			return nil, errors.New("agy-profile: sign in before starting a conversation")
		}
		return buildAgyChannelSpec(launcher, agyChannelEnvHash(env)+":"+agyProfileBinding(identity, signedIn), env), nil
	}
	if n == nil || launcher == "" || runtimeowner.ShellLauncherNames()[launcher] {
		return nil, nil
	}
	return n.launcherConfig().AgyChannel(ctx, launcher, n)
}

// agyChannelForRuntime keeps shell account settings on the local companion selected for Assistant.
func (n *Node) agyChannelForRuntime(ctx context.Context, h *runtimeowner.Conn, launcher string) (*panebind.ChannelSpec, error) {
	var ch *panebind.ChannelSpec
	var err error
	if strings.HasPrefix(launcher, agyProfilePrefix) {
		if h != nil && !n.isBuiltinAgyRuntime(h) && !h.LocalAgyRuntime() {
			return nil, errors.New("agy-profile: a local Antigravity companion is required")
		}
		ch, err = n.agyChannelFor(ctx, launcher)
	} else if env, ok := launchers.DiscoveredAgyWrapperEnv(launcher); ok {
		if h == nil || h != n.runtimes.DiscoveredAgyAssistant() {
			return nil, nil
		}
		ch = buildAgyChannelSpec(launcher, "", env)
	} else {
		ch, err = n.agyChannelFor(ctx, launcher)
	}
	if err != nil || ch == nil {
		return ch, err
	}
	if src := sourceproxy.SourceFrom(ctx); src.Role != "" && h.SupportsChannelScope() {
		return panebind.ApplyChannelSource(n.sourceProxyLazy(), ch, src), nil
	}
	return ch, nil
}

func buildAgyChannelSpec(id, rev string, envMap map[string]string) *panebind.ChannelSpec {
	return panebind.NewChannelSpec(id, rev, envMap)
}

func agyChannelEnvHash(env map[string]string) string { return panebind.ChannelEnvHash(env) }
