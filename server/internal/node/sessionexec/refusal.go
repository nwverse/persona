package sessionexec

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// Refusal says the input was rejected before delivery.
func Refusal(code, message string, details any) error {
	var data json.RawMessage
	if details != nil {
		data, _ = json.Marshal(details)
	}
	return &rpc.Error{Code: code, Message: message, Data: mergeDelivered(data, DeliveredNone)}
}
