package archive

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
)

// An Antigravity CLI conversation's archive is kept under its own id, agy-<conversation id>, also when it is made on a
// pane's row, which names that id first among its aliases (#14520): it holds once the pane is gone and the companion
// lists the conversation under that id, the tool's archive is asked for that id, and a restore or a later pane finds
// the same record.

const agyTestConversation = "agy-11111111-2222-4333-8444-555555555555"

// agyTestPaneRow is a live Antigravity CLI pane's row showing agyTestConversation, with no time of its own (#13710).
func agyTestPaneRow(id, pane string, earlier ...string) proto.Session {
	s := proto.Session{MachineID: "mac", SessionID: id, Agent: "agy", PaneID: pane, Title: "Release notes",
		Status: proto.StatusIdle, State: proto.StateIdle}
	s.SetAliases(append([]string{agyTestConversation}, earlier...))
	return s
}

// Force archive's fence for a confirmation-blocked pane's row is kept under the conversation's id as well.
func TestAgyForceArchiveFenceIsTheConversations(t *testing.T) {
	ft, pane := closeFixture(t, func(s *proto.Session) {
		*s = agyTestPaneRow("agy-w1-p1", "w1:p1")
		s.Status, s.State = proto.StatusBlocked, proto.StateNeedsYou
	})
	if _, err := ft.o.confirmationArchiveFenceAt(t.Context(), pane, true); err != nil {
		t.Fatal(err)
	}
	records := *ft.o.ledger.snapshot.Load()
	_, conversation := records[archiveread.RuntimeListID("mac", agyTestConversation)]
	_, paneID := records[archiveread.RuntimeListID("mac", pane.SessionID)]
	if !conversation || paneID {
		t.Fatalf("fence under the conversation %v, under the pane %v", conversation, paneID)
	}
}
