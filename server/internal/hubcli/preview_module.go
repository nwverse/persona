package hubcli

import (
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// previewScreenShareModule is the built-in module whose node media service serves preview_webrtc_v1. The hub
// composition root names it so the hub core stays independent of optional modules. Registration is unconditional,
// like module.engines-extra, so a core-only hub relaying to a separate full-module manager and node still withdraws
// preview_webrtc_v1 and pushes node.configure when the module switches off at run time.
const previewScreenShareModule = "screen-share"

func init() {
	previeworigin.RegisterCapabilityModule(previewScreenShareModule, nodeproto.PreviewWebRTCV1)
	hub.RegisterLiveNodeModuleFeature("module." + previewScreenShareModule)
}
