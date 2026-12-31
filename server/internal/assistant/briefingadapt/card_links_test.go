package briefingadapt

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

func TestCardLinksBriefProjection(t *testing.T) {
	links := []proto.TodoCardLink{{Label: "Search", URL: "https://example.com/search"}, {Label: "API", URL: "https://example.com/api"}}
	r := &Runner{}
	body := r.Body(&modapi.BriefSnapshot{At: time.Now(), Accept: []modapi.BriefBoardRow{{ID: "task", Asked: time.Now()}}, Asks: map[string]modapi.BriefAsk{"task": {Links: links}}}, "Brief")
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if !strings.Contains(string(raw), link.Label) || !strings.Contains(string(raw), link.URL) {
			t.Fatalf("brief lost %+v: %s", link, raw)
		}
	}
	if len(body.Accept) != 1 || len(body.Accept[0].Links) != 2 {
		t.Fatalf("brief links lost: %+v", body.Accept)
	}
}

type stubBriefPrompts struct{ rendering }

func (stubBriefPrompts) BoardRowMarkdown(string, int, modapi.BriefBoardRow) string { return "row" }
func (stubBriefPrompts) BoardRowPlain(string, int, modapi.BriefBoardRow) string    { return "row" }
func (stubBriefPrompts) OpenStageBar(string, string) string                        { return "" }
func (stubBriefPrompts) Translate(_, key string, _ map[string]any) string          { return key }

func TestBriefingCardRecommendInAppRendersAppLinkOrGuidance(t *testing.T) {
	r := &Runner{prompts: stubBriefPrompts{}}
	now := time.Now().UTC()
	for _, tc := range []struct {
		name     string
		web      string
		wantOpen bool
		wantText string
	}{
		{"with public URL", "https://hub.example", true, "https://hub.example/todos/task-1"},
		{"without public URL", "", false, "Persona app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &modapi.BriefSnapshot{
				Lang:   "en",
				At:     now,
				Web:    tc.web,
				Accept: []modapi.BriefBoardRow{{ID: "task-1", Asked: now}},
				Asks: map[string]modapi.BriefAsk{
					"task-1": {Decide: true, Recommend: "Apply fix", RecommendText: "Recommended: Apply fix", RecommendInApp: true},
				},
			}
			pages, _, _ := r.RenderCards(snap, "Brief", "", "", "Open", tc.web)
			if len(pages) == 0 || pages[0].Card == nil {
				t.Fatalf("expected rendered briefing card, got %+v", pages)
			}
			raw, err := json.Marshal(pages[0].Card)
			if err != nil {
				t.Fatal(err)
			}
			js := string(raw)
			if strings.Contains(js, `"type":"callback"`) && strings.Contains(js, `"a":"accept"`) {
				t.Fatalf("briefing card rendered quick-accept callback for RecommendInApp=true: %s", js)
			}
			if !strings.Contains(js, tc.wantText) {
				t.Fatalf("briefing card missing %q: %s", tc.wantText, js)
			}
			if tc.wantOpen && !strings.Contains(js, `"type":"open_url"`) {
				t.Fatalf("briefing card with public URL missing open_url button: %s", js)
			}
		})
	}
}
