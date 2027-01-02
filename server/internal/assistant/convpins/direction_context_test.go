package convpins

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestDirectionContextIDsIsolationAndFallback(t *testing.T) {
	each := func(yield func(id, project string, ended, hasNotes bool)) {
		yield("dir-beta", "shared", false, true)
		yield("dir-alpha", "shared", false, true)
		yield("dir-ended", "shared", true, true)
		yield("dir-empty", "shared", false, false)
		yield("dir-other", "other", false, true)
	}

	ids, bound := DirectionContextIDs("dir-alpha", true, []string{"shared"}, each)
	if !bound || !slices.Equal(ids, []string{"dir-alpha"}) {
		t.Fatalf("bound with notes = (%v, %v), want ([dir-alpha], true)", ids, bound)
	}

	ids, bound = DirectionContextIDs("dir-empty", true, []string{"shared"}, each)
	if !bound || !slices.Equal(ids, []string{"dir-empty"}) {
		t.Fatalf("bound without notes = (%v, %v), want ([dir-empty], true)", ids, bound)
	}

	for _, lead := range []string{"", "conv-main"} {
		ids, bound = DirectionContextIDs(lead, false, []string{"shared"}, each)
		if bound || !slices.Equal(ids, []string{"dir-alpha", "dir-beta"}) {
			t.Fatalf("unbound lead=%q = (%v, %v), want ([dir-alpha dir-beta], false)", lead, ids, bound)
		}
	}
}

func TestResolveTodoDirectionAndGroupExtensionBlocks(t *testing.T) {
	active := func(id string) bool { return id == "dir-beta" }
	if got := ResolveTodoDirection("main", "dir-alpha", true, "dir-beta", active); got != "dir-alpha" {
		t.Fatalf("supervision wins: %q", got)
	}
	if got := ResolveTodoDirection("main", "", false, " dir-beta ", active); got != "dir-beta" {
		t.Fatalf("explicit direction_id: %q", got)
	}
	if got := ResolveTodoDirection("main", "", false, "dir-inactive", active); got != "main" {
		t.Fatalf("inactive direction_id keeps fallback: %q", got)
	}

	grouped := GroupExtensionBlocks([]assistantwire.ExtensionContextBlock{
		{Name: "DirExt", Direction: "dir-alpha", Text: "alpha ctx"},
		{Name: "DirExt", Direction: "", Text: "ignored"},
	}, func(b assistantwire.ExtensionContextBlock) string { return b.Direction }, strings.TrimSpace)
	if len(grouped) != 1 || len(grouped["dir-alpha"]) != 1 || grouped["dir-alpha"][0].Text != "alpha ctx" {
		t.Fatalf("grouped = %+v", grouped)
	}

	sec := RenderLeaderDirectionSection("Alpha", []prompts.RecoveryEntry{{Text: "Workspace /ws/alpha"}})
	if !strings.Contains(sec, "Direction extension context (Alpha):") || !strings.Contains(sec, "Workspace /ws/alpha") {
		t.Fatalf("section = %q", sec)
	}
	if empty := RenderLeaderDirectionSection("Alpha", nil); empty != "" {
		t.Fatalf("empty section = %q", empty)
	}
}
