package agy_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

func apiErrorItems(items []proto.Item) int {
	count := 0
	for _, it := range items {
		if it.Role == "assistant" && strings.HasPrefix(it.Text, "API Error: ") {
			count++
		}
	}
	return count
}

// readExport is what local makes of the export under dir as it is now; a key not read before starts without a snapshot.
func readExport(t *testing.T, local *agy.Local, dir, key string) agytranscript.AgyHistory {
	t.Helper()
	root, err := agytranscript.Brain(dir, parseTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h, _, err := local.Read(nil, root, filepath.Join(dir, key), parseTestID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The history shows the error at the index the export skipped, with one item ID on every read; a step the transcript
// writes there later wins, and a later turn keeps the error between its inputs.
func TestAgyReadShowsScreenError(t *testing.T) {
	dir := t.TempDir()
	const at = "2026-12-09T05:49:22Z"
	body := parseLine(0, "USER_INPUT", "DONE", at, "hello") + parseLine(1, "PLANNER_RESPONSE", "DONE", at, "Hi.") +
		parseLine(2, "USER_INPUT", "DONE", at, "what is next?")
	file := writeParseTranscript(t, dir, agytranscript.TranscriptPath, body)
	local := &agy.Local{}
	before := readExport(t, local, dir, "first")
	if before.Seq() != 3 || apiErrorItems(before.Items()) != 0 {
		t.Fatalf("before: seq %d, %d error items", before.Seq(), apiErrorItems(before.Items()))
	}

	inputAt, _ := time.Parse(time.RFC3339, at)
	if !agy.ReadScreenError("wJ:p1", parseTestID, proto.StatusIdle, silentTurn(inputAt), true, inputAt.Add(time.Minute),
		local.ScreenErrors(), func() bool { return true },
		func(context.Context, string, int) (string, error) { return errorScreen(parseTestID, 3), nil }, nil) {
		t.Fatal("the screen error was not kept")
	}
	first, second := readExport(t, local, dir, "first"), readExport(t, local, dir, "first")
	item := first.Items()[len(first.Items())-1]
	if first.Seq() != 4 || item.Seq != 4 || item.Role != "assistant" || item.Kind != proto.KindText ||
		item.Text != "API Error: "+screenErrQuota || !item.TS.Equal(inputAt) {
		t.Fatalf("after: seq %d, last item %+v", first.Seq(), item)
	}
	if again := second.Items()[len(second.Items())-1]; again.ID != item.ID || first.Token() != second.Token() {
		t.Fatalf("the error item changed between reads: %q %q, tokens %q %q", item.ID, again.ID, first.Token(), second.Token())
	}
	if first.Token() != before.Token() {
		t.Fatalf("the error rewrote the history: %q -> %q", before.Token(), first.Token())
	}

	// agy goes on at the index after the one it skipped: the error stays in its turn
	appendParseFile(t, file, parseLine(4, "USER_INPUT", "DONE", at, "try again"))
	later := readExport(t, local, dir, "first")
	var seqs []int
	for _, it := range later.Items() {
		seqs = append(seqs, it.Seq)
	}
	if later.Seq() != 5 || apiErrorItems(later.Items()) != 1 || later.Items()[len(later.Items())-2].ID != item.ID {
		t.Fatalf("later: seq %d, item seqs %v", later.Seq(), seqs)
	}

	// a step the transcript holds at the error's index wins over it
	if err := os.WriteFile(file, []byte(body+parseLine(3, "PLANNER_RESPONSE", "DONE", at, "Done.")), 0o600); err != nil {
		t.Fatal(err)
	}
	if real := readExport(t, local, dir, "second"); apiErrorItems(real.Items()) != 0 || real.Seq() != 4 {
		t.Fatalf("a real step at the error's index: seq %d, %d error items", real.Seq(), apiErrorItems(real.Items()))
	}
}
