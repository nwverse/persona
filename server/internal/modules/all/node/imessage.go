//go:build !persona_without_imessage && !persona_core_only

package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona-extensions/extensions/imessage/legacy"
	"github.com/nwverse/persona/server/internal/node/imessageport"
)

// Managers restored without a package lease still need the original reader.
func init() {
	imessageport.Provide(func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if via, program, ok := imessageport.Privacy(ctx); ok {
			return legacy.ServeLocalWithPrivacy(ctx, via, program, method, params)
		}
		return legacy.ServeLocal(ctx, method, params)
	})
}
