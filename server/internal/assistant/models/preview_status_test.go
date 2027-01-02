package models_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestStartDefaultsPreviewExternalRefusalsAreBadRequests(t *testing.T) {
	for _, key := range []string{
		"purpose_unsupported", "target_not_found", "credentials_missing", "platform_unsupported", "runtime_unsupported",
	} {
		if got := models.PreviewErrorStatus(i18n.Err("external-adapter." + key)); got != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", key, got)
		}
	}
	if got := models.PreviewErrorStatus(i18n.Err("assistant-models.err_no_database")); got != http.StatusInternalServerError {
		t.Errorf("database read failure: status=%d, want 500", got)
	}
}

func TestNormalizePreviewAgyMode(t *testing.T) {
	if got, status, err := models.NormalizePreviewAgyMode(nil); got != nil || status != 0 || err != nil {
		t.Fatalf("nil: got=%v status=%d err=%v", got, status, err)
	}
	for _, raw := range []string{"", "  ", "boost", "goal", "teamwork", "swarm", " swarm "} {
		in := raw
		got, status, err := models.NormalizePreviewAgyMode(&in)
		if err != nil || status != 0 || got == nil || *got != strings.TrimSpace(raw) {
			t.Fatalf("valid %q: got=%v status=%d err=%v", raw, got, status, err)
		}
	}
	bad := "bogus"
	got, status, err := models.NormalizePreviewAgyMode(&bad)
	if got != nil || status != http.StatusBadRequest || err == nil || !strings.Contains(err.Error(), agentprompt.AgyModeSwarm) {
		t.Fatalf("invalid %q: got=%v status=%d err=%v", bad, got, status, err)
	}
}
