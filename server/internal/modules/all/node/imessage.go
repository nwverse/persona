//go:build !persona_without_imessage && !persona_core_only

package node

import (
	"github.com/nwverse/persona-extensions/extensions/imessage/legacy"
	"github.com/nwverse/persona/server/internal/node/imessageport"
)

// Managers restored without a package lease still need the original reader.
func init() { imessageport.Provide(legacy.ServeLocal) }
