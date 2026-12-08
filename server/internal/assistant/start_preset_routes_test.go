//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
)

// GET /api/v1/assistant/worker-presets lists available collaboration roles whose launcher the computer has, with the
// launchers whose health check fails now marked, and 404 for a computer that does not exist.
func TestWorkerPresetsRoute(t *testing.T) {
	s, f := defaultsHub(t)
	ctx := context.Background()
	saveTiers(t, s, map[string]models.ModelTier{
		"deep":      {Launcher: "gateway", Model: "gw-deep", Effort: "high", Description: "the deep one"},
		"elsewhere": {Launcher: "other", Model: "o-1"}, // l4's launcher, not box's
		"plain":     {Launcher: "claude", Model: "claude-plain"},
	})
	resets := time.Now().Add(2 * time.Hour)
	s.models().RecordHealth(ctx, "box", "gateway", models.HealthResult{Err: "usage limit reached", Source: models.HealthSourceSession,
		Kind: models.ErrKindUsageLimit, ResetsAt: &resets})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/worker-presets?machine=box", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Presets []workerPreset `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]workerPreset{}
	for _, p := range body.Presets {
		got[p.Name] = p
	}
	if len(got) != 3 || got[models.SuperviseRole].Launcher == "" { // "elsewhere" is unavailable on box
		t.Fatalf("presets = %+v", body.Presets)
	}
	deep, plain := got["deep"], got["plain"]
	if deep.Launcher != "gateway" || deep.Model != "gw-deep" || deep.Effort != "high" || !deep.Unavailable {
		t.Fatalf("deep = %+v", deep)
	}
	if plain.Launcher != "claude" || plain.Unavailable {
		t.Fatalf("plain = %+v", plain)
	}

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/worker-presets?machine=nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown machine: code %d", rec.Code)
	}

	// Without an active profile the standalone catalog is available.
	if err := s.store().PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/worker-presets?machine=box", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("no profile: code %d", rec.Code)
	}
	body.Presets = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got = map[string]workerPreset{}
	for _, preset := range body.Presets {
		got[preset.Name] = preset
	}
	if got["dev"].Launcher == "" || got[models.SuperviseRole].Launcher == "" {
		t.Fatalf("standalone presets = %+v", body.Presets)
	}
	_ = f
}
