package extmgr

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/extmgr/sourceguard"
	"github.com/nwverse/persona/server/internal/proto"
)

// Same-source /agent duplicate-send guard. The decision and store adaptation
// live in internal/extmgr/sourcechat and sourceguard to keep the root package
// under its size ratchet.
func (h *Manager) sourceChatSendRefusal(ctx context.Context, by asker, name string, args json.RawMessage) (proto.ToolResult, bool, string, json.RawMessage) {
	return sourceguard.Refusal(ctx, h.store, h.larkxPeerUser, by.session, name, args)
}
