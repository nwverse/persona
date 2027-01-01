package node

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyBuiltinMethod maps the old built-in RPC names to their program id and method.
func legacyBuiltinMethod(name string) (id, method string) {
	switch name {
	case "computer.status", "computer.call", "computer.inspect", "computer.install", "computer.grant", "computer.cancel",
		"computer.clipboard", "computer.cursor", "computer.nolock", "computer.lock":
		return "cua", strings.TrimPrefix(name, "computer.")
	case "browser.status", "browser.install", "browser.open", "browser.cancel", "browser.call",
		"browser.download_info", "browser.download_chunk", "browser.cookies.list", "browser.cookies.import", "browser.cookies.clear", "browser.cookies.export", "browser.storage_state.import":
		return "ego", strings.TrimPrefix(name, "browser.")
	case "connector.list", "connector.chats", "connector.older", "connector.changes", "connector.search":
		return imessagewire.ID, name
	}
	return "", ""
}

func (n *Node) legacyBuiltinCall(ctx context.Context, name string, params json.RawMessage) (any, error) {
	id, method := legacyBuiltinMethod(name)
	if id == "" {
		return nil, fmt.Errorf("unknown method %s", name)
	}
	if out, ok, err := n.preview.RemoteCookiesForCall(ctx, id, method, params, n.logf); ok {
		return out, err
	}
	if program.CanHandoff(id) {
		if ph := program.Lookup(n.dir); ph != nil {
			call := proto.PluginNodeCall{ID: proto.PluginNodeExtensionID(id), Method: method, Params: proto.PluginNodeCallParams(params)}
			if out, ok, err := ph.CallHandoff(ctx, call); ok {
				return out, err
			}
		}
	}
	return builtinCall(ctx, id, method, params, n.lcuComputerCall)
}
