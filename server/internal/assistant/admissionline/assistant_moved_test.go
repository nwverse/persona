package admissionline_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A negative line is refused before approval; zero explicitly turns the direction line off.
func TestAdmissionSettingDirectionCapZeroAndNegative(t *testing.T) {
	zero := 0
	if err := admissionline.ValidateSettings(assistantwire.AdmissionSettings{DirectionCap: &zero}); err != nil {
		t.Fatalf("direction_cap 0 must be accepted as unlimited: %v", err)
	}
	negative := -1
	if err := admissionline.ValidateSettings(assistantwire.AdmissionSettings{DirectionCap: &negative}); err == nil ||
		!strings.Contains(err.Error(), "non-negative") {
		t.Fatalf("a negative direction_cap must be refused, got %v", err)
	}
}

// The approval card names the swap line when the setting changes it, for every computer and for one computer.
func TestAdmissionChangeCardSwapLine(t *testing.T) {
	var was, now assistantwire.AdmissionSettings
	_ = json.Unmarshal([]byte(`{}`), &was)
	if err := json.Unmarshal([]byte(`{"max_swap_percent":90,"machines":{"laptop":{"max_swap_percent":70}}}`), &now); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(admissionline.ChangeCard(i18n.Lang("en"), was, now, ""), "\n")
	want := []string{
		"Execution Agent admission gate:",
		"- Swap in use that stops new Agents, every computer: 80% (default) → 90%",
		"- Swap in use that stops new Agents, laptop: 80% (default) → 70%",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("card:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
