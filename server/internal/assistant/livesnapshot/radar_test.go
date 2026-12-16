package livesnapshot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

type inventory []db.MatterHealthRow

func (i inventory) MatterHealth(context.Context, time.Time) ([]db.MatterHealthRow, error) {
	return i, nil
}

func TestRadarPrivacyAndProfiles(t *testing.T) {
	now := time.Now()
	rows := inventory{{Kind: "job", ID: "sync", Owner: "lead", State: "ok"}}
	hidden := map[string]bool{"secret": true}
	c := prompts.AssistantContext{Main: true, Direct: true, Language: "English", Directions: []prompts.ContextDirection{{ID: "lead", Name: "Work"}}}
	if text := AddRadar(t.Context(), rows, &c, "main", hidden, now); text != "" || c.Directions[0].Name != "Work" {
		t.Fatal(text)
	}
	for _, kind := range []string{"job", "matter", "handoff"} {
		rows = append(rows, db.MatterHealthRow{Kind: kind, ID: "secret-id", Owner: "secret", State: "failed", Title: "sensitive", Reason: "internal-reason"})
	}
	rows = append(rows, db.MatterHealthRow{Kind: "job", ID: "public", Owner: "lead", Title: "Check", State: "stalled", Since: now})
	for _, direct := range []bool{true, false} {
		c.Direct = direct
		text := AddRadar(t.Context(), rows, &c, "main", hidden, now)
		if !strings.Contains(text, "violations=1 overdue=1 alerts=1") || !strings.Contains(text, "public") || strings.Contains(text, "secret") || strings.Contains(text, "sensitive") || strings.Contains(text, "internal-reason") {
			t.Fatal(text)
		}
	}
	if text := prompts.RenderAssistantContext(c); strings.Count(text, "jobs=2(ok=1/alert=1)") != 1 || strings.Count(text, "Work jobs=") > 1 {
		t.Fatal(text)
	}
}
