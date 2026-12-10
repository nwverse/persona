package extmgr

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// extensionStyleCall is a tone-card call from extension id (docs/extensions/extensions.md "Tone cards (style.*)"):
// style.resolve and style.current need style.read (which the legacy full-hub grant also covers: it reads less than
// assistant.read), style.propose and style.proposal need style.write, granted by name only. The manager owns the cards and answers; it is told
// which extension asks (assistantwire.WithToneCaller), so the owner's card names it and a proposal is followed only by
// the extension that made it.
func (ps *extensions) extensionStyleCall(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	scope, granted := extension.ScopeStyleRead, false
	switch method {
	case assistantwire.MethodStyleResolve, assistantwire.MethodStyleCurrent:
		granted = ps.reg != nil && ps.reg.HubScopeAllowed(id, scope)
	case assistantwire.MethodStylePropose, assistantwire.MethodStyleProposal:
		scope = extension.ScopeStyleWrite
		granted = ps.reg != nil && ps.reg.HubScopeGranted(id, scope)
	default:
		return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method}
	}
	if !granted {
		data, _ := json.Marshal(map[string]string{"scope": scope})
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": requires " + scope, Data: data}
	}
	if ps.h == nil {
		return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	var out json.RawMessage
	if err := ps.h.kbAsk(assistantwire.WithToneCaller(ctx, id), method, params, &out); err != nil {
		return nil, err
	}
	return out, nil
}
