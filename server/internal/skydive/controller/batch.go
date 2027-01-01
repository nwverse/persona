package controller

import (
	"strings"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
	skydive "github.com/nwverse/persona/server/internal/skydive/contract"
)

// ValidateBatch enforces the static DSL, protected-app and secret-plaintext boundaries before a batch reaches the
// node. Secret fills stay on the existing zero-plaintext fill ticket and are refused here.
func ValidateBatch(app string, batch proto.ControlBatch) error {
	if err := batch.Validate(); err != nil {
		return &skydive.Error{Code: skydive.CodeBatchInvalid, Message: err.Error()}
	}
	if app != "" && (protectedapps.Is(app, app) || protectedapps.IsProtectedOrVaultApp(app, app)) {
		return &skydive.Error{Code: skydive.CodeProtectedApp, Message: "protected apps cannot receive control batches"}
	}
	for _, step := range batch.Steps {
		if stepHasSecretPlaintext(step) {
			return &skydive.Error{Code: skydive.CodeSecretPlaintext, Message: "secret references and plaintext fills are refused in ControlBatch; use the existing fill ticket"}
		}
	}
	return nil
}

func stepHasSecretPlaintext(step proto.ControlBatchStep) bool {
	for _, text := range []string{step.Query, step.Title, step.Expected} {
		if hasSecretMarker(text) {
			return true
		}
	}
	if step.Action != nil {
		if hasSecretMarker(step.Action.Text) || hasSecretMarker(step.Action.Key) {
			return true
		}
	}
	if step.Fallback != nil {
		return stepHasSecretPlaintext(*step.Fallback)
	}
	return false
}

func hasSecretMarker(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(low, "op://") || strings.Contains(low, "secret://") || strings.HasPrefix(low, "onepassword:")
}
