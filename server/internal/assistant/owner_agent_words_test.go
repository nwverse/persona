//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/ownerwordstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ownerInputEvents are the owner's messages to Agents a service without a database kept, oldest first.
func ownerInputEvents(s *Service) []db.WorkEvent {
	var out []db.WorkEvent
	for _, e := range testEvents(s) {
		if e.Kind == ownerwords.OwnerInputEvent {
			out = append(out, e)
		}
	}
	return out
}

// Only a send from the owner's own app is recorded as the owner's words to an Agent (#22076; the rule's cases are
// ownerwords' TestOwnerInputIsOnlyTheOwnersAppSend), at the hub's time and target, clipped the way OwnerWords clips,
// and never without a target.
func TestOnlyTheOwnersAppSendsAreRecordedAsTheirWordsToAnAgent(t *testing.T) {
	ref := SessionRef{MachineID: "mbp", SessionID: "a-app"}
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.noteOwnerAgentInput(ref, "Park the check.", assistantwire.InputAgentMessage, "", at)
	s.noteOwnerAgentInput(ref, "/compact", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(ref, " Make the sign-in button obvious. ", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(SessionRef{SessionID: "a-app"}, "No machine.", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp"}, "No session.", assistantwire.OwnerInputApp, "", at)
	s.noteOwnerAgentInput(ref, strings.Repeat("x", weeklyReviewWordsMax+100), assistantwire.OwnerInputApp, "", at.Add(time.Minute))
	got := ownerInputEvents(s)
	if len(got) != 2 || got[0].MachineID != "mbp" || got[0].SessionID != "a-app" || !got[0].At.Equal(at) ||
		ownerwords.OwnerInputText(got[0].Detail) != "Make the sign-in button obvious." {
		t.Fatalf("the owner's own sends recorded %+v", got)
	}
	if n := len([]rune(ownerwords.OwnerInputText(got[1].Detail))); n > weeklyReviewWordsMax+1 {
		t.Fatalf("a long message kept %d characters", n)
	}
}

// memWords is the test service's database with the queue of the owner's words in memory (ownerwordstest).
type memWords struct {
	*memStore
	*ownerwordstest.Store
}

// newWordsService is a test service whose database keeps the queue of the owner's words in memory.
func newWordsService(t *testing.T, f *fakeHub) (*Service, *ownerwordstest.Store) {
	t.Helper()
	st := memWords{memStore: &memStore{}, Store: &ownerwordstest.Store{}}
	return withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})), st.Store
}

// What noteOwnerAgentInput records joins the queue of the owner's words too (ownerwords: how a send is named and its
// evidence), with the Agent's tab, directory and title, and the work event keeps the client message id the line is
// named by; a send through another route, a command, or one to a health-space session does not.
func TestOwnerAppSendsJoinTheQueue(t *testing.T) {
	s, st := newWordsService(t, newFakeHub().withMachine())
	devs := newFleetDevs()
	devs.add("mbp", "MacBook")
	devs.setSessions("mbp", []proto.Session{
		{SessionID: "a-1", Title: "Fix the login", Cwd: "/work/app", SpaceKind: "herdr", TabID: "t1", SlotID: "t1", SlotName: "fix-login"},
		{SessionID: "a-health", Title: "Sleep notes", Space: SpaceHealth}})
	s.devs = devs
	at, ref := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), SessionRef{MachineID: "mbp", SessionID: "a-1"}
	s.noteOwnerAgentInput(ref, "Make the sign-in button obvious.", assistantwire.OwnerInputApp, "c-9", at)
	s.noteOwnerAgentInput(ref, "Another Agent wrote this.", assistantwire.InputAgentMessage, "c-10", at)
	s.noteOwnerAgentInput(ref, "/compact", assistantwire.OwnerInputApp, "c-11", at)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp", SessionID: "a-health"}, "Note my sleep.", assistantwire.OwnerInputApp, "c-12", at)
	s.waitWorkEvents()

	rows, events := st.Rows(), ownerInputEvents(s)
	if len(rows) != 1 || rows[0].ItemID != "c-9" || rows[0].TabTitle != "fix-login" || rows[0].Directory != "/work/app" ||
		rows[0].ConversationTitle != "Fix the login" || !rows[0].At.Equal(at) || rows[0].Source != db.UtteranceSourceOwnerApp {
		t.Fatalf("the queue holds %+v, want the one app send", rows)
	}
	if len(events) != 2 || !slices.ContainsFunc(events, func(e db.WorkEvent) bool { return ownerwords.OwnerInputClientMsgID(e.Detail) == "c-9" }) {
		t.Fatalf("the work events: %+v", events)
	}
}
