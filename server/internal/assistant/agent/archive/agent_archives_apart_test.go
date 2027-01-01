package archive

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise index reuse and invalidation here. The manager also compares each
// folded list with a full scan in TestArchiveIndexKeepsTheWholeList.
func TestArchiveTailIndexStaysPerMachine(t *testing.T) {
	f, rows := archiveFixture(t)
	old := proto.Session{MachineID: "mac", SessionID: "old", Agent: "codex", UpdatedAt: time.Now().Add(-24 * time.Hour)}
	if err := f.o.Record(t.Context(), old, true); err != nil {
		t.Fatal(err)
	}
	check := func(list []proto.Session) {
		t.Helper()
		f.list(list)
		got := inventory(t, f.o)
		if len(got) != len(rows)+1 {
			t.Fatalf("inventory: %d rows", len(got))
		}
		if n := len(f.o.ledger.tails); n != 1 {
			t.Fatalf("%d machines indexed", n)
		}
	}
	check(rows)
	rows[0].Title = "Renamed"
	check(rows)
	check(append(rows, old))
	check(rows)
	if err := f.o.Record(t.Context(), rows[1], true); err != nil {
		t.Fatal(err)
	}
	check(rows)
	if !f.o.ledger.records[archiveread.RuntimeListID("mac", rows[1].SessionID)].Archived {
		t.Fatal("archive lost after index rebuild")
	}
}
