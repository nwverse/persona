package termhost

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Unsupported marks a missing host capability while preserving the engine's name.
func Unsupported(h host.Host) error {
	data, _ := json.Marshal(map[string]string{"reason": "engine_unsupported", "engine": h.Kind()})
	return host.Mark(&rpc.Error{Code: "unsupported", Message: fmt.Sprintf("%v: %s cannot do this", host.ErrUnsupported, h.Kind()), Data: data}, host.ErrUnsupported)
}
