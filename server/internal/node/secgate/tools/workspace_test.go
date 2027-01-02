package tools

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestWorkspaceFrozenOpeningRefreshAndRevocation(t *testing.T) {
	var p Preparations
	dir := t.TempDir()
	p.Store(dir, Preparation{})
	_, frozen := record.CaptureOpening(false, record.NewOpeningInputs("Earlier opening", "", assistantwire.SupervisionRoleNone, "", ""))
	store := recordtest.New(map[string]recordtest.Row{
		"lead":    {Cwd: dir, Opening: frozen, IsLeader: true},
		"other":   {Cwd: t.TempDir(), Opening: frozen},
		"guest":   {Cwd: dir, Guest: []string{"example"}},
		"visitor": {Cwd: dir, Visitor: true},
	})
	st, _ := store.Get("lead")
	const snap = "- Example snapshot"
	p.SetWorkspace(dir, "Check coverage.", "\nRead once.")
	read := func() string { return p.WorkspaceSnapshot(st, true, snap) }
	first, seen, _ := assistant.DeliveryBlock(nil, "", read())
	if !strings.Contains(first, "Read once.") {
		t.Fatal(first)
	}
	if next, _, _ := assistant.DeliveryBlock(seen, "", read()); strings.Contains(next, "Read once.") {
		t.Fatal("unchanged update repeated")
	}
	p.SetWorkspace(dir, "Check coverage.", "")
	update, _, _ := assistant.DeliveryBlock(seen, "", read())
	if strings.Contains(update, "Read once.") || !strings.Contains(update, "Disregard removed procedures") || !strings.Contains(update, "Check coverage.") {
		t.Fatal(update)
	}
	if !st.Opening().Equal(frozen) || p.WorkspaceSnapshot(st, false, snap) != snap {
		t.Fatal("changed opening or unrequested context")
	}
	for _, id := range []string{"other", "guest", "visitor"} {
		v, _ := store.Get(id)
		if p.WorkspaceSnapshot(v, true, snap) != snap {
			t.Fatalf("leaked into %s", id)
		}
	}
}
