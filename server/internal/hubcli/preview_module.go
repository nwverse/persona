//go:build !persona_without_screen_share && !persona_core_only

package hubcli

import (
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// previewScreenShareModule is the built-in module whose node media service serves preview_webrtc_v1. The hub
// composition root names it so the hub core stays independent of optional modules; a build without the module
// registers nothing.
const previewScreenShareModule = "screen-share"

func init() {
	previeworigin.RegisterCapabilityModule(previewScreenShareModule, nodeproto.PreviewWebRTCV1)
	hub.RegisterLiveNodeModuleFeature("module." + previewScreenShareModule)
}
