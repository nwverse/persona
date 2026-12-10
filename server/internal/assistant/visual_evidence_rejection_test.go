//go:build !assistant_shard || assistant_repo_pr

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// TestTaskReviewNamesRejectedScreenshotAndMarksItUnavailable is the focused acceptance test for #28548:
// one screenshot inside the configured artifact root is prepared and rendered; one outside every
// allowed root is rejected, named with its reason in the task_review result, rendered as an
// "Image unavailable" marker next to its label on the card, and exposed to clients as
// unavailable without an image URL. The card is still sent (fail-open).
func TestTaskReviewNamesRejectedScreenshotAndMarksItUnavailable(t *testing.T) {
	needsLarkLayer(t)
	pngBytes := visualTestPNG(t)

	s, f, todo, posts, _ := conclusionService(t, true)
	f.setLocale(string(i18n.En))
	ctx := context.Background()

	// Allowed image: inside the hub-local decision scratch root.
	root := t.TempDir()
	s.decisionScratchRoot = root
	allowed := filepath.Join(root, "allowed-chart.png")
	if err := os.WriteFile(allowed, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	// Rejected image: a real PNG outside the scratch root (and outside the bound agent Cwd).
	outsideDir := t.TempDir()
	rejected := filepath.Join(outsideDir, "outside-evidence.png")
	if err := os.WriteFile(rejected, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var uploads atomic.Int32
	f.answerApp(AppFeishu, FeishuUploadImage, func(raw json.RawMessage) (any, error) {
		uploads.Add(1)
		return map[string]any{"image_key": "img_v3_allowed_28548"}, nil
	})

	hubMachine := strings.TrimSpace(s.settings(ctx).MachineID)
	if hubMachine == "" {
		t.Fatal("fixture requires a host machine id")
	}

	waitsForReview(t, s, f, todo.ID, "Evidence captures are ready.")
	res := reviewTask(t, s, todo.ID, map[string]any{
		"verdict":         "needs_user",
		"reason":          "Choose the release window.",
		"recommend":       "Ship today",
		"cost_of_waiting": "The release slips a day.",
		"options": []map[string]any{
			{"label": "Ship today", "leads_to": "Release the evidence-backed build."},
			{"label": "Wait", "leads_to": "Keep investigating."},
		},
		"visual_evidence": map[string]any{"screenshots": []map[string]any{
			{"label": "Allowed chart", "path": allowed, "machine_id": hubMachine},
			{"label": "Outside scratch", "path": rejected, "machine_id": hubMachine},
		}},
	})

	// 1. The tool result names the rejected item and why, and says the card still went out.
	for _, want := range []string{"Outside scratch", "outside", "card"} {
		if !strings.Contains(strings.ToLower(res), strings.ToLower(want)) {
			t.Errorf("task_review result missing %q:\n%s", want, res)
		}
	}
	if strings.Contains(res, rejected) {
		t.Errorf("tool result must not echo the local rejected path:\n%s", res)
	}
	if strings.Contains(res, hubMachine) {
		t.Errorf("tool result must not expose the machine id:\n%s", res)
	}

	// 2. Exactly one card went out (fail-open), with one rendered image and one unavailable marker.
	cards := posts()
	if len(cards) != 1 {
		t.Fatalf("got %d cards, want exactly 1 (rejected screenshot must not block the card)", len(cards))
	}
	card := cards[0]
	if !strings.Contains(card, "img_v3_allowed_28548") {
		t.Errorf("card missing the allowed uploaded image key:\n%s", card)
	}
	if !strings.Contains(card, "Allowed chart") || !strings.Contains(card, "Outside scratch") {
		t.Errorf("card must keep both screenshot labels:\n%s", card)
	}
	if !strings.Contains(card, i18n.T(i18n.En, "assistant-reports.decision_visual_screenshot_unavailable_badge")) {
		t.Errorf("card must mark the dropped item with the English unavailable marker:\n%s", card)
	}
	for _, leak := range []string{rejected, hubMachine, "outside-evidence.png"} {
		if strings.Contains(card, leak) {
			t.Errorf("card leaked local path/machine/id fragment %q:\n%s", leak, card)
		}
	}
	if uploads.Load() != 1 {
		t.Errorf("upload calls = %d, want exactly 1 (only the allowed image)", uploads.Load())
	}

	// 3. The sanitized client view carries the unavailable flag for exactly the rejected shot.
	ask := listedAsk(t, s, todo.ID)
	ve, ok := ask["visual_evidence"].(map[string]any)
	if !ok {
		t.Fatalf("listedAsk missing visual_evidence: %+v", ask)
	}
	shots, ok := ve["screenshots"].([]any)
	if !ok || len(shots) != 2 {
		t.Fatalf("visual_evidence.screenshots = %#v, want 2 entries", ve["screenshots"])
	}
	first := shots[0].(map[string]any)
	second := shots[1].(map[string]any)
	if first["unavailable"] == true {
		t.Errorf("allowed screenshot must not be unavailable: %+v", first)
	}
	if first["image_url"] == nil || first["image_url"] == "" {
		t.Errorf("allowed screenshot must carry an image_url: %+v", first)
	}
	if second["unavailable"] != true {
		t.Errorf("rejected screenshot must be unavailable=true: %+v", second)
	}
	if second["image_url"] != nil && second["image_url"] != "" {
		t.Errorf("rejected screenshot must not carry an image_url: %+v", second)
	}
	veRawBytes, err := json.Marshal(ve)
	if err != nil {
		t.Fatal(err)
	}
	veRaw := string(veRawBytes)
	for _, forbidden := range []string{rejected, hubMachine, "machine_id", "upload_error", "outside-evidence.png"} {
		if strings.Contains(veRaw, forbidden) {
			t.Errorf("client visual_evidence leaked %q: %s", forbidden, veRaw)
		}
	}
}
