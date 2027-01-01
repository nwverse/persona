package hub

import (
	"strings"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// sandboxOrigin returns the canonical sandbox_origin when validly configured, else "".
func (h *Hub) sandboxOrigin() string {
	if h.cfg == nil || strings.TrimSpace(h.cfg.SandboxOrigin) == "" {
		return ""
	}
	return h.cfg.originSite().ValidSandboxOrigin()
}

func (h *Hub) sandboxOriginEnabled() bool { return h.sandboxOrigin() != "" }

// sandboxOriginFeatures returns the sandbox feature only when sandbox_origin is validly configured. Read statically
// by scripts/test/test_doc_wire.py: returned literals stay recognizable; the rule and its feature name live in
// previeworigin.
func (h *Hub) sandboxOriginFeatures() []string {
	if !h.sandboxOriginEnabled() {
		return nil
	}
	return []string{previeworigin.FeatureSandboxOrigin}
}
