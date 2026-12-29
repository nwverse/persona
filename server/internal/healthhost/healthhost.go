// Package healthhost holds Persona Core's Health ownership, authority projection,
// X5-A legacy-to-extension migration orchestration, CLAIMED compatibility translation,
// space authorization, and permanent read-only history subpackage (healthhost/history).
//
// The legacy in-process Health module (server/internal/modules/health) and its
// compile-time Provide/Layer/Host seam have been retired; live Health business logic
// runs in the standalone extensions/health package.
package healthhost

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ModuleID is the Health module's id: the modules row switches it off by this name.
const ModuleID = "health"

// Tool, StrengthTool, and CardPrefix identify the Health tool names and strength draft cards.
const Tool = "health_intake"
const StrengthTool = "health_strength"
const CardPrefix = "health-strength-"

type ToolCall = assistantwire.HealthToolCall

// WaterExtensions exposes only the legacy water extension's migration, never arbitrary extension files.
type WaterExtensions = interface {
	WaterExtension(ctx context.Context, withState bool) (*assistantwire.WaterExtension, error)
	DisableWaterExtension(w http.ResponseWriter, r *http.Request, storageKey string) bool
}
