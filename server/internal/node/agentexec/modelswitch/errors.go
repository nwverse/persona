package modelswitch

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// refusal builds the same coded RPC error the node root's refusal constructor
// does: every refusal carries delivered="none" in its data. The leaf has no
// other refusal data, so the payload is a typed string map (no untyped map).
func refusal(code, message string) error {
	b, _ := json.Marshal(map[string]string{"delivered": "none"})
	return &rpc.Error{Code: code, Message: message, Data: b}
}
