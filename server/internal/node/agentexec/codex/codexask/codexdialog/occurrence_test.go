package codexdialog

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestApprovalKeepsOnlyTheCurrentOccurrence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cards Cards
		dialog := &screen.CodexApprovalDialog{Command: "pwd", Rev: "command"}
		agent := codexAgent{kind: "codex", cwd: "/work"}
		current := func() proto.Interaction { return cards.approvalOccurrenceCard("first", agent, "title", dialog) }
		ix := current()
		time.Sleep(time.Second) // sleep-ok: separate two occurrences on the synctest clock
		if ix.SessionID != "first" || ix.SessionTitle != "title" || ix.Summary != "pwd" || ix.Cwd != "/work" || ix.Kind != proto.IxPermission || !current().CreatedAt.Equal(ix.CreatedAt) {
			t.Fatalf("approval changed while still on screen: %+v", ix)
		}
		if !cards.approvalOccurrenceMatches("first", ix.ID, ix.CreatedAt) || cards.approvalOccurrenceMatches("second", ix.ID, ix.CreatedAt) {
			t.Fatal("an approval must belong to the session that showed it")
		}
		cards.approvalGone("first")
		next := current()
		if next.ID != ix.ID || !next.CreatedAt.After(ix.CreatedAt) || cards.approvalOccurrenceMatches("first", ix.ID, ix.CreatedAt) {
			t.Fatal("the reissued dialog accepted a stale approval")
		}
	})
}
