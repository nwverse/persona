package overviewoutline

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type mapIdentities struct {
	of   map[string]string
	lead map[string]string
}

func (m mapIdentities) Of(id string) string { return m.of[id] }
func (m mapIdentities) Lead(id string) (string, bool) {
	lead, ok := m.lead[id]
	return lead, ok
}

func TestOutlineScopeFollowsStableDirection(t *testing.T) {
	ids := mapIdentities{
		of:   map[string]string{"lead-y": "dir-x"},
		lead: map[string]string{"dir-x": "lead-y", "dir-z": "lead-x"},
	}
	h := host{readIdentities: func(context.Context) (DirectionIdentities, error) { return ids, nil }}
	ctx := t.Context()

	fixed, err := h.scopeOf(ctx, "lead-y")
	if err != nil || fixed != "dir-x" {
		t.Fatalf("scopeOf = %q, %v; want dir-x", fixed, err)
	}
	display, err := h.scopeLead(ctx, "dir-x")
	if err != nil || display != "lead-y" {
		t.Fatalf("scopeLead = %q, %v; want lead-y", display, err)
	}
	// global is never converted.
	if got, err := h.scopeOf(ctx, assistantwire.OutlinePromptScopeGlobal); err != nil || got != assistantwire.OutlinePromptScopeGlobal {
		t.Fatalf("global scope changed: %q %v", got, err)
	}
	// x leads dir-z after handing dir-x to y: the two stay distinct outputs.
	if got, _ := h.leadID(ctx, "dir-z"); got != "lead-x" {
		t.Fatalf("dir-z output = %q, want lead-x", got)
	}
}
