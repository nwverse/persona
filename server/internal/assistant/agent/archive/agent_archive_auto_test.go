package archive

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/proto"
)

// A finished task's automatic close is an automatic archive too: closing the agent does not ask its tool to archive
// it, whether the close went through or its metadata write failed (#25036).
func TestAutomaticArchiveCloseLeavesTheToolAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft, rows := archiveFixture(t)
		nn := playNativeNode(ft, "mac")
		actx := idleclose.WithArchiveSource(t.Context(), &proto.ArchiveSource{Kind: proto.ArchiveSourceAutoClosed,
			Action: proto.ArchiveActionAutoClosed, Tool: "auto_close"})
		row := rows[1] // the Codex session
		at, err := ft.o.RecordAt(actx, row, true)
		if err != nil {
			t.Fatal(err)
		}
		row.ArchiveChangedAt = &at
		if _, err := ft.o.CompleteClose(t.Context(), row, time.Now(), true); err != nil {
			t.Fatal(err)
		}
		ft.o.RetryNativeArchiveClosed(t.Context(), row)
		synctest.Wait()
		if c := nn.calls(); len(c) != 0 {
			t.Fatalf("the automatic close asked the tool: %v", c)
		}
	})
}
