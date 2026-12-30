package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CodexHomeMismatch refuses resuming a Codex thread when the app-server does not attest its expected CODEX_HOME.
// Neither expected nor reported paths are included in the refusal message or payload.
func CodexHomeMismatch(ctx context.Context) error {
	b, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}{Delivered: sessionexec.DeliveredNone, Retryable: false})
	return &rpc.Error{
		Code:    assistantwire.CodeCodexHomeMismatch,
		Message: i18n.T(i18n.From(ctx), "rpc-errors.codex_home_mismatch"),
		Data:    b,
	}
}

// CodexPermissionUnavailable refuses a permission change a Codex conversation cannot take now.
func CodexPermissionUnavailable(ctx context.Context) error {
	return Refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), "")
}

// CodexSettingsUnknown says a settings change was sent and Codex did not confirm it.
func CodexSettingsUnknown(ctx context.Context) error {
	return Refusal(proto.CodeModesCodexUnconfirmed, i18n.T(i18n.From(ctx), "rpc-errors.modes_partial_failed"), "")
}

// ExternalRefusal is an external adapter's refusal in the caller's language.
func ExternalRefusal(ctx context.Context, code string) error {
	return Refusal(code, i18n.T(i18n.From(ctx), "external-adapter."+strings.TrimPrefix(code, "adapter_")), "")
}
