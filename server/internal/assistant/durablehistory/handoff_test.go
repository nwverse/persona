package durablehistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type summaryReadStore struct {
	*pageStore
	itemReads int
}

func (store *summaryReadStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	store.itemReads++
	return nil, errors.New("unexpected recent items read")
}

func TestSummaryOnlyHandoff(t *testing.T) {
	tail, empty := 42, 0
	for _, test := range []struct {
		name        string
		history     db.ConversationHistory
		unlisted    bool
		dirty       bool
		source      string
		wantSummary string
		wantPartial bool
		wantCalls   int
		wantError   bool
	}{
		{name: "known without earlier rows", history: db.ConversationHistory{Revision: 5, TailSeq: &tail, SummaryKnown: true, Summary: "saved"}, wantSummary: "saved"},
		{name: "known empty", history: db.ConversationHistory{Revision: 5, TailSeq: &empty, SummaryKnown: true}},
		{name: "unlisted clean", unlisted: true, history: db.ConversationHistory{Revision: 5, TailSeq: &tail, SummaryKnown: true, Summary: "saved"}, wantSummary: "saved"},
		{name: "unlisted dirty", unlisted: true, dirty: true, history: db.ConversationHistory{Revision: 5, TailSeq: &tail, SummaryKnown: true, Summary: "old"}, source: "live", wantSummary: "live", wantCalls: 1},
		{name: "unlisted dirty fallback", unlisted: true, dirty: true, history: db.ConversationHistory{Revision: 5, TailSeq: &tail, SummaryKnown: true, Summary: "old"}, wantSummary: "old", wantPartial: true, wantCalls: 1},
		{name: "unknown", history: db.ConversationHistory{Revision: 5, TailSeq: &tail}, source: "live", wantSummary: "live", wantCalls: 1},
		{name: "unknown and unavailable", history: db.ConversationHistory{Revision: 5, TailSeq: &tail}, wantCalls: 1, wantError: true},
		{name: "unproven tail", history: db.ConversationHistory{Revision: 5, SummaryKnown: true, Summary: "old"}, source: "live", wantSummary: "live", wantCalls: 1},
		{name: "unproven tail fallback", history: db.ConversationHistory{Revision: 5, SummaryKnown: true, Summary: "old"}, wantSummary: "old", wantPartial: true, wantCalls: 1},
		{name: "stale", history: db.ConversationHistory{Revision: 4, TailSeq: &tail, SummaryKnown: true, Summary: "old"}, source: "live", wantSummary: "live", wantCalls: 1},
		{name: "stale fallback", history: db.ConversationHistory{Revision: 4, TailSeq: &tail, SummaryKnown: true, Summary: "old"}, wantSummary: "old", wantPartial: true, wantCalls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			component, host, node, base := newDeltaFixture(t)
			store := &summaryReadStore{pageStore: base}
			host.SetStore(store)
			if !test.unlisted {
				host.setSession(proto.Session{SessionID: "s1", Assistant: true, Rev: 5})
			}
			if test.dirty {
				component.MarkChanged("pc", "s1")
			}
			test.history.MachineID, test.history.SessionID, test.history.History = "pc", "s1", "h1"
			base.history[searchKey{"pc", "s1"}] = &test.history
			unavailable := errors.New("source unavailable")
			node.setHandoffAnswer(func(context.Context, Params) (any, error) {
				if test.source == "" {
					return nil, unavailable
				}
				return historyHandoffAnswer{Summary: test.source}, nil
			})
			raw, handled, err := component.Answer(t.Context(), "pc", assistantwire.DeviceAssistantHandoff, json.RawMessage(`{"session_id":"s1","summary_only":true,"skip_background":true}`))
			if !handled || store.itemReads != 0 || node.handoffCalls() != test.wantCalls {
				t.Fatalf("handled=%v, item reads=%d, handoff calls=%d, error=%v", handled, store.itemReads, node.handoffCalls(), err)
			}
			node.checkSummaryRequest(t)
			if test.wantError {
				if !errors.Is(err, unavailable) || raw != nil {
					t.Fatalf("unknown summary presented as available: %s, %v", raw, err)
				}
				return
			}
			var answer historyHandoffAnswer
			if err != nil || json.Unmarshal(raw, &answer) != nil || answer.Summary != test.wantSummary || answer.Partial != test.wantPartial || answer.Recent != nil {
				t.Fatalf("handoff=%s, error=%v", raw, err)
			}
		})
	}
}

func TestSummaryRefreshDistinguishesEmptyAndIncomplete(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply json.RawMessage
		known bool
	}{
		{name: "empty checkpoint", reply: json.RawMessage(`{}`), known: true},
		{name: "absent answer", reply: json.RawMessage(`null`)},
		{name: "partial answer", reply: json.RawMessage(`{"summary":"unfinished","partial":true}`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			component, _, node, base := newDeltaFixture(t)
			seedDeltaHistory(t, base, deltaItems(1), 5)
			node.setHandoffAnswer(func(context.Context, Params) (any, error) { return test.reply, nil })
			node.setAnswer(func(context.Context, Params) (any, error) { return Page{History: "h1"}, nil })
			page := Page{Items: []proto.Item{{Compact: &proto.Compact{Trigger: "auto"}}}}
			err := component.refreshDeltaSummary(t.Context(), base, "pc", "s1", page)
			history := deltaStored(t, base)
			if (err == nil) != test.known || history.SummaryKnown != test.known || history.Summary != "" {
				t.Fatalf("summary known=%v, text=%q, error=%v", history.SummaryKnown, history.Summary, err)
			}
		})
	}
}

type handoffItemsStore struct {
	PageStore
	rows []logwire.Item
}

func (h handoffItemsStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return h.rows, nil
}

// The handoff read from stored history leaves background rounds out the same way the node does.
func TestStoredHandoffCanLeaveTheBackgroundRoundsOut(t *testing.T) {
	var rows []logwire.Item
	for i, it := range []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "plan the trip", ClientMsgID: "m1"},
		{Role: "assistant", Kind: proto.KindText, Text: "Here is a plan."},
		{Role: "user", Kind: proto.KindText, Text: "check the build task", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Role: "assistant", Kind: proto.KindToolUse, Text: "tool"},
		{Role: "assistant", Kind: proto.KindText, Text: "The build task is on track."},
		{Role: "user", Kind: proto.KindText, Text: "hello from the side", Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "side"}},
		{Role: "assistant", Kind: proto.KindText, Text: "Answered the side conversation."},
		{Role: "user", Kind: proto.KindText, Text: "book the hotel", ClientMsgID: "m2"},
		{Role: "assistant", Kind: proto.KindText, Text: "Booked."},
	} {
		it.ID, it.Seq = fmt.Sprintf("i%d", i+1), i+1
		row, err := logread.Bound(it)
		if err != nil || !row.Complete {
			t.Fatalf("item %d: %+v %v", i, row, err)
		}
		rows = append(rows, row)
	}
	tail := len(rows)
	// No coverage is recorded, so the handoff is partial, as it is while the source is offline.
	h := &db.ConversationHistory{MachineID: "server", SessionID: "conv1", History: "h1", TailSeq: &tail, SummaryKnown: true,
		Summary: "the plan so far"}
	recent := func(skip bool) string {
		out, ok := New(nil).Handoff(t.Context(), handoffItemsStore{rows: rows}, h, true, skip)
		if !ok {
			t.Fatalf("no handoff (skip %v)", skip)
		}
		var got struct {
			Summary string `json:"summary"`
			Partial bool   `json:"partial"`
			Recent  []struct {
				Text string `json:"text"`
			} `json:"recent"`
		}
		if err := json.Unmarshal(out, &got); err != nil || got.Summary != "the plan so far" || !got.Partial {
			t.Fatalf("handoff (skip %v): %s %v", skip, out, err)
		}
		var texts []string
		for _, r := range got.Recent {
			texts = append(texts, r.Text)
		}
		return strings.Join(texts, "|")
	}
	if got, want := recent(false), "plan the trip|Here is a plan.|check the build task|The build task is on track.|hello from the side|"+
		"Answered the side conversation.|book the hotel|Booked."; got != want {
		t.Fatalf("every round:\n got %s\nwant %s", got, want)
	}
	if got, want := recent(true), "plan the trip|Here is a plan.|book the hotel|Booked."; got != want {
		t.Fatalf("the owner's own:\n got %s\nwant %s", got, want)
	}
}
