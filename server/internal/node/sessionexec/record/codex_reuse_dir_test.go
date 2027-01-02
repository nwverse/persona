package record_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestReuseCodexDirectoryRechecksCurrentIdentity(t *testing.T) {
	snapshot := new(string)
	live := snapshot
	current := func() *string { return live }
	base := func() recordtest.Row {
		return recordtest.Row{Launcher: "codex", CreationID: "c", Incarnation: "i", TodoCreationID: "t"}
	}
	cases := []struct {
		name   string
		edit   func(*record.Store)
		want   string
		writes int
	}{
		{"fill empty once", func(s *record.Store) { recordtest.Set(s, "id", base()) }, "/dir", 1},
		{"same value writes nothing", func(s *record.Store) { st := base(); st.Cwd = "/dir"; recordtest.Set(s, "id", st) }, "/dir", 0},
		{"manager pointer replaced with equal text", func(s *record.Store) { other := *snapshot; live = &other; recordtest.Set(s, "id", base()) }, "", 0},
		{"creation changed", func(s *record.Store) { st := base(); st.CreationID = "new"; recordtest.Set(s, "id", st) }, "", 0},
		{"incarnation changed", func(s *record.Store) { st := base(); st.Incarnation = "new"; recordtest.Set(s, "id", st) }, "", 0},
		{"todo changed", func(s *record.Store) { st := base(); st.TodoCreationID = "new"; recordtest.Set(s, "id", st) }, "", 0},
		{"no longer eligible", func(s *record.Store) { st := base(); st.RuntimeAssistant = true; recordtest.Set(s, "id", st) }, "", 0},
		{"row gone", func(s *record.Store) { s.AbandonStart("id") }, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			live = snapshot
			s := record.New(nil, nil)
			tc.edit(s)
			writes := 0
			recordtest.OnSave(s, func(string, recordtest.Row) { writes++ })
			got := s.ReuseCodexDirectory("id", "/dir", "c", "i", "t", snapshot, current)
			if got != tc.want || writes != tc.writes {
				t.Fatalf("resolved=%q want %q writes=%d want %d", got, tc.want, writes, tc.writes)
			}
		})
	}
}
