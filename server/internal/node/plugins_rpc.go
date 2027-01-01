package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/localext/program"
)

// pluginBuiltins is the node-root half of the plugin program owner: built-in programs and macOS privacy attribution.
type pluginBuiltins struct {
	lcu     lcuCaller
	cookies func(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error)
}

func (b pluginBuiltins) Call(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if b.cookies != nil {
		if out, ok, err := b.cookies(ctx, id, method, params); ok {
			return out, err
		}
	}
	return callBuiltin(ctx, id, method, params, b.lcu)
}
func (pluginBuiltins) Privacy() (string, string) {
	privacy := nodePrivacyValues()
	return privacy.via, privacy.program
}

func init() {
	register(&nodeBindings, "plugin.node.", func(n *Node, t *Methods) {
		t.bindPrefix("plugin.node.", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			var lcu lcuCaller
			if n.peer != nil {
				lcu = n.lcuComputerCall
			}
			var streams program.Streams
			if n.streams != nil {
				streams = n.streams
			}
			host := program.Acquire(n.dir, n.logger.Printf, n.peer, pluginBuiltins{lcu: lcu, cookies: n.preview.RemoteCookiesJSONForCall})
			return host.Handle(ctx, method, raw, streams)
		})
	})
}
