//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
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

// memWords is the test service's database with the queue of the owner's words in memory (ownerwordstest).
type memWords struct {
	*memStore
	*ownerwordstest.Store
}

// The owner's words reach the record and their queue from both hooks; ownerwords holds the rules and their cases. An
// app send is recorded at the hub's time and target with its client message id, clipped as OwnerWords clips, and
// queued with the Agent's tab, directory and title (a health-space session's never; another route's, or one without
// a target, not at all). A conversation's lines join as the chat search index reads them, and leave with it.
func TestTheOwnersWordsReachTheirQueue(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := newFakeHub().withMachine()
	f.settings = &Settings{MachineID: "server", Main: "main"}
	f.setSessions("server", proto.Session{SessionID: "main", Title: "Main", Assistant: true, Rev: 1, UpdatedAt: now})
	st := memWords{memStore: &memStore{}, Store: &ownerwordstest.Store{}}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	line := func(seq int, role, text string) proto.Item { it := msg(seq, role, text); it.TS = now; return it }
	feed := &chatFeed{items: map[string][]proto.Item{"main": {line(1, "user", "Book the dentist."), line(2, "assistant", "Done.")}}, history: map[string]string{}}
	s.search.fetch, s.search.store = feed.fetch, newMemSearch()
	s.searchSweep(context.Background())
	if rows := st.Rows(); len(rows) != 1 || rows[0].SessionID != "main" || rows[0].ItemID != "i1#0" || rows[0].Text != "Book the dentist." {
		t.Fatalf("the queue holds %+v, want the owner's one line", rows)
	}
	if err := s.finishDeletedConversation(context.Background(), "server", "main"); err != nil || len(st.Rows()) != 0 {
		t.Fatalf("after the conversation was deleted the queue holds %+v (%v)", st.Rows(), err)
	}

	devs := newFleetDevs()
	devs.add("mbp", "MacBook")
	devs.setSessions("mbp", []proto.Session{{SessionID: "a-1", Title: "Fix the login", Cwd: "/w", SlotID: "t1", SlotName: "fix-login",
		SpaceKind: "herdr", TabID: "t1"}, {SessionID: "a-health", Title: "Sleep", Space: SpaceHealth}})
	s.devs = devs
	ref, long := SessionRef{MachineID: "mbp", SessionID: "a-1"}, strings.Repeat("x", weeklyReviewWordsMax+100)
	s.noteOwnerAgentInput(ref, " Make the button obvious. ", assistantwire.OwnerInputApp, "c-9", now)
	s.noteOwnerAgentInput(ref, "Another Agent wrote this.", assistantwire.InputAgentMessage, "c-10", now)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp"}, "No session.", assistantwire.OwnerInputApp, "", now)
	s.noteOwnerAgentInput(SessionRef{MachineID: "mbp", SessionID: "a-health"}, long, assistantwire.OwnerInputApp, "", now)
	s.waitWorkEvents()
	ev, rows := ownerInputEvents(s), st.Rows()
	if len(ev) != 2 || ev[0].SessionID != "a-1" || !ev[0].At.Equal(now) || ownerwords.OwnerInputText(ev[0].Detail) != "Make the button obvious." ||
		ownerwords.OwnerInputClientMsgID(ev[0].Detail) != "c-9" || len([]rune(ownerwords.OwnerInputText(ev[1].Detail))) > weeklyReviewWordsMax+1 {
		t.Fatalf("the record holds %+v", ev)
	}
	if len(rows) != 1 || rows[0].ItemID != "c-9" || rows[0].TabTitle != "fix-login" || rows[0].Directory != "/w" || rows[0].ConversationTitle != "Fix the login" {
		t.Fatalf("the queue holds %+v, want the one app send", rows)
	}
}
