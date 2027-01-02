package codexhistory_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/transcript"
)

const traexNonPaginatedThread = "01a00000-0000-7000-8000-00000000000a"

// TestTraexNonPaginatedRunningTurnCompletesInPlace is the TRAE CLI (no rollout) running-turn projection case moved
// from the node root (Refs #33387): a non-paginated thread's open turn projects once, and completing it appends the
// final answer without duplicating the user message.
func TestTraexNonPaginatedRunningTurnCompletesInPlace(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	home := t.TempDir()
	const turnID = "turn-1"
	const ordinal = 7
	user := sqliteTestUserItem("u1", "Inspect the export")
	turn := runningHistoryTurn{
		thread: traexNonPaginatedThread, id: turnID, status: "inProgress", ordinal: ordinal,
		items: []runningHistoryItem{{id: "u1", ordinal: 0, ms: 1, kind: user[0], raw: user[1]}},
	}
	db := writeRunningHistoryDB(t, sqlite, home, []runningHistoryTurn{turn})
	path := filepath.Join(t.TempDir(), "history.jsonl")
	row := codexhistory.Thread{ID: traexNonPaginatedThread, IncludeRunning: true, Paginated: false}
	file := transcript.NewFile(path)
	project := func(status string) string {
		t.Helper()
		res, err := codexhistory.Write(context.Background(), db, row, path, codexhistory.Mark{}, false, testWriteDeps(sqlite))
		if err != nil {
			t.Fatal(err)
		}
		if res.Turn != int64(ordinal) || res.TurnID != turnID || res.Status != status {
			t.Fatalf("watermark for %s: %+v", status, res)
		}
		items, err := file.Refresh()
		if err != nil {
			t.Fatal(err)
		}
		parts := make([]string, 0, len(items))
		for _, it := range items {
			parts = append(parts, it.Role+":"+string(it.Kind)+":"+it.Text)
		}
		return strings.Join(parts, " | ")
	}
	if got := project("inProgress"); !strings.Contains(got, "user:text:Inspect the export") {
		t.Fatalf("running transcript: %s", got)
	}
	answer := sqliteTestAnswerItem("a1", "The export is correct.")
	turn.status = "completed"
	turn.items = append(turn.items, runningHistoryItem{id: "a1", ordinal: 1, ms: 2, kind: answer[0], raw: answer[1]})
	writeRunningHistoryDB(t, sqlite, home, []runningHistoryTurn{turn})
	if got := project("completed"); strings.Count(got, "user:text:Inspect the export") != 1 ||
		strings.Count(got, "assistant:text:The export is correct.") != 1 {
		t.Fatalf("completed transcript: %s", got)
	}
}
