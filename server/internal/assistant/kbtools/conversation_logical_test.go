package kbtools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type memoryPageHost struct {
	logicalhistory.Host
}

type memoryPageStore struct {
	ports.LogicalConversationStore
	row *db.LogicalConversation
}

func (s memoryPageStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.row, nil
}

func TestConversationLogicalHistoryResumesAfterCompaction(t *testing.T) {
	end := 6
	first := logwire.Segment{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "side-chat", State: "retired"}
	first.FrozenEnd, first.SourceHistory = &end, "h1"
	second := logwire.Segment{ID: "two", Ordinal: 2, MachineID: "server", SessionID: "main-chat", State: "active"}
	second.Offset, second.SourceHistory = end, "h2"
	lc := db.LogicalConversation{MachineID: "server", SessionID: "main-chat", Epoch: 2, History: "combined", Segments: []logwire.Segment{first, second}}
	st := memoryPageStore{row: &lc}
	history := logicalhistory.New(memoryPageHost{}, nil)
	_, digest, _ := assistantshare.PrepareOwnerTypedReceipt("Question")
	r := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{ClientMsgID: "h1", ContentDigest: digest}, {ClientMsgID: "h2", ContentDigest: digest}})
	var w kbwire.ConversationWindow
	var got []int
	var texts []string
	for _, after := range []int{0, 6, 6} {
		page, err := history.Page(t.Context(), st, &lc, durablehistory.Params{After: &after, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if err := appendConversationPage(&w, page, time.Time{}, r); err != nil {
			t.Fatal(err, page)
		}
		for _, l := range w.Lines {
			got = append(got, l.Cursor.After)
			texts = append(texts, l.Text)
		}
		w = kbwire.ConversationWindow{End: w.End}
	}
	if !slices.Equal(got, []int{1, 6, 6, 7, 9, 9}) || !slices.Equal(texts, []string{
		"User: Question", "Action: read", "Assistant: Answer",
		"User: Question", "Action: read", "Assistant: Answer",
	}) {
		t.Fatal(got, texts)
	}
}

func (memoryPageHost) HistoryAnswer(_ context.Context, _, _ string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	history, last, base := "h1", 6, 0
	if p.SessionID == "main-chat" {
		history, last, base = "h2", 3, 6
	}
	items := []proto.Item{
		{ID: "u", ClientMsgID: history, Seq: 1, TS: time.Unix(int64(base+1), 0), Role: "user", Kind: proto.KindText, Text: "Question"},
		{ID: "c", Seq: 2, TS: time.Unix(int64(base+2), 0), Role: "assistant", Kind: proto.KindText, Compact: &proto.Compact{}, Text: "Summary"},
		{ID: "a#0", Seq: last, TS: time.Unix(int64(base+last), 0), Role: "assistant", Kind: proto.KindToolUse, ToolName: "read"},
		{ID: "a#1", Seq: last, TS: time.Unix(int64(base+last), 0), Role: "assistant", Kind: proto.KindText, Text: "Answer"},
	}
	data, err := json.Marshal(map[string]any{"history": history, "from_seq": 0, "to_seq": last, "items": items})
	return data, true, err
}

type pagedHistoryHost struct {
	memoryPageHost
}

func (p pagedHistoryHost) HistoryAnswer(_ context.Context, _, _ string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var req struct {
		SessionID string `json:"session_id"`
		After     int    `json:"after_seq"`
		Limit     int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, true, err
	}
	if req.SessionID == "side-chat" {
		var items []proto.Item
		for seq := 1; seq <= 10; seq++ {
			at := time.Unix(int64(900+seq), 0)
			if seq%2 == 1 {
				text := fmt.Sprintf("Side question %d", seq)
				items = append(items, proto.Item{ID: fmt.Sprintf("s%d", seq), ClientMsgID: fmt.Sprintf("cs%d", seq), Seq: seq, TS: at, Role: "user", Kind: proto.KindText, Text: text})
			} else {
				items = append(items, proto.Item{ID: fmt.Sprintf("s%d", seq), Seq: seq, TS: at, Role: "assistant", Kind: proto.KindText, Text: "Side answer"})
			}
		}
		data, err := json.Marshal(map[string]any{"history": "h1", "from_seq": 1, "to_seq": 10, "items": items})
		return data, true, err
	}
	// The active segment starts at logical offset 10; its physical sequences
	// run 1..600 and are projected to logical 11..610.
	const offset, total = 10, 600
	after := max(0, req.After-offset)
	end := min(total, after+max(1, req.Limit))
	var items []proto.Item
	for seq := after + 1; seq <= end; seq++ {
		at := time.Unix(int64(1000+offset+seq), 0)
		if seq%2 == 1 {
			items = append(items, proto.Item{ID: fmt.Sprintf("u%d", seq), ClientMsgID: fmt.Sprintf("c%d", offset+seq), Seq: seq, TS: at, Role: "user", Kind: proto.KindText, Text: fmt.Sprintf("Question %d", offset+seq)})
		} else {
			items = append(items, proto.Item{ID: fmt.Sprintf("a%d", seq), Seq: seq, TS: at, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("Answer %d", offset+seq)})
		}
	}
	data, err := json.Marshal(map[string]any{
		"history": "h2", "from_seq": after, "to_seq": end, "items": items,
		"more_after": end < total,
	})
	return data, true, err
}

type pagedMemoryStore struct {
	memoryPageStore
	receipts map[string][]db.AssistantShareReceipt
	cards    map[[2]string][]db.InteractionRecord
}

func (s pagedMemoryStore) AssistantShareReceipts(_ context.Context, machine, session string) ([]db.AssistantShareReceipt, error) {
	if session == "main-chat" {
		var rows []db.AssistantShareReceipt
		for seq := 11; seq <= 610; seq += 2 {
			_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(fmt.Sprintf("Question %d", seq))
			if !ok {
				return nil, fmt.Errorf("receipt %d", seq)
			}
			rows = append(rows, db.AssistantShareReceipt{ClientMsgID: fmt.Sprintf("c%d", seq), ContentDigest: digest})
		}
		return rows, nil
	}
	if session == "side-chat" {
		var rows []db.AssistantShareReceipt
		for seq := 1; seq <= 10; seq += 2 {
			text := fmt.Sprintf("Side question %d", seq)
			_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(text)
			if !ok {
				return nil, fmt.Errorf("side receipt %d", seq)
			}
			rows = append(rows, db.AssistantShareReceipt{ClientMsgID: fmt.Sprintf("cs%d", seq), ContentDigest: digest})
		}
		return rows, nil
	}
	return nil, nil
}

func (s pagedMemoryStore) InteractionsPage(_ context.Context, q db.InteractionQuery) (db.InteractionPage, error) {
	return db.InteractionPage{Records: s.cards[[2]string{q.Machine, q.Session}]}, nil
}

func (s pagedMemoryStore) ListTodoDecisionsByTodos(context.Context, []string) (map[string][]db.TodoDecisionRow, error) {
	return map[string][]db.TodoDecisionRow{}, nil
}

type emptyAcceptanceHost struct{}

func (emptyAcceptanceHost) Settings() roundbind.RoundStore { return nil }
func (emptyAcceptanceHost) WaitsChanged()                  {}
func (emptyAcceptanceHost) TaskSaved(db.TodoRow)           {}

func pagedOwnerCard(id, matter, session string, at time.Time) db.InteractionRecord {
	return db.InteractionRecord{
		Status: "resolved", EndedBy: db.EndedByDevice, ResolvedAt: &at,
		AnsweredVia: &db.CardAnswerer{Kind: db.AnsweredOnDevice, Owner: true},
		Interaction: proto.Interaction{
			ID: id, MachineID: "server", SessionID: session, Kind: proto.IxQuestion, ToolName: "ask_user", DecisionClass: proto.DecisionDirection,
			CreatedAt: at.Add(-time.Hour), TaskTitle: matter,
			Questions: []proto.Question{{Question: "Color?"}},
		},
		Resolution: &proto.Resolution{Answers: map[string]string{"Color?": "Blue"}},
	}
}

func TestConversationLogicalHistoryPaginatesBeyondFiveHundredBlocks(t *testing.T) {
	end := 10
	first := logwire.Segment{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "side-chat", State: "retired"}
	first.FrozenEnd, first.SourceHistory = &end, "h1"
	second := logwire.Segment{ID: "two", Ordinal: 2, MachineID: "server", SessionID: "main-chat", State: "active", Offset: end, SourceHistory: "h2"}
	lc := db.LogicalConversation{MachineID: "server", SessionID: "main-chat", Epoch: 2, History: "combined", Segments: []logwire.Segment{first, second}}
	receipts := map[string][]db.AssistantShareReceipt{
		"server\x00side-chat": {{ClientMsgID: "h1"}},
	}
	cardAt := time.Unix(990, 0)
	cards := map[[2]string][]db.InteractionRecord{
		{"server", "main-chat"}: {pagedOwnerCard("ix-main", "Main matter", "main-chat", cardAt)},
		{"server", "side-chat"}: {pagedOwnerCard("ix-side", "Side matter", "side-chat", cardAt)},
	}
	st := pagedMemoryStore{
		memoryPageStore: memoryPageStore{row: &lc},
		receipts:        receipts,
		cards:           cards,
	}
	history := logicalhistory.New(pagedHistoryHost{}, nil)
	find := func(context.Context, string, string) (proto.Session, bool) {
		return proto.Session{MachineID: "server", SessionID: "main-chat", Assistant: true}, true
	}
	options := func(context.Context, bool) conversationhistory.Options {
		return conversationhistory.Options{}.Logical(func(string, string) (*db.LogicalConversation, error) {
			return &lc, nil
		}, nil)
	}
	call := func(ctx context.Context, _ string, _ string, p any, out any) error {
		after := p.(map[string]any)["after_seq"].(int)
		page, err := history.Page(ctx, st, &lc, durablehistory.Params{After: &after, Limit: 256})
		if err != nil {
			return err
		}
		*out.(*durablehistory.Page) = page
		return nil
	}
	titles := func(map[string]bool) (map[string]string, error) {
		t.Fatal("no task decisions expected")
		return nil, nil
	}

	book := acceptance.NewBook(emptyAcceptanceHost{}, nil, t.Logf)
	cur := kbwire.ConversationCursor{}
	seen := map[string]int{}
	var texts []string
	startAfters := []int{}
	for page := 0; page < 20; page++ {
		startAfters = append(startAfters, cur.After)
		// The retain lane stops a read once the new page exceeds its character
		// budget; that forces the outer call to resume from the returned cursor.
		full := func(page []kbwire.ConversationLine) bool {
			return len(page) >= 500
		}
		w, err := MemoryWindow(t.Context(), "server", "main-chat", time.Time{}, cur, full,
			st, book, find, options, call, titles)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range w.Lines {
			id := string(line.ID)
			seen[id]++
			texts = append(texts, line.Text)
		}
		if !w.More {
			// Window reads re-query task cards on every page; the retain lane
			// filters them through its durable Done set. Messages must be unique.
			messages, cards := 0, 0
			for id, n := range seen {
				if strings.HasPrefix(id, "card:") {
					cards++
					if n < 1 {
						t.Fatalf("card %s missing", id)
					}
					continue
				}
				messages++
				if n != 1 {
					t.Fatalf("message %s delivered %d times", id, n)
				}
			}
			if messages != 610 || cards != 2 {
				t.Fatalf("expected 610 unique messages and 2 cards, got %d messages, %d cards", messages, cards)
			}
			joined := strings.Join(texts, "\n")
			if !strings.Contains(joined, "Matter: Main matter") || !strings.Contains(joined, "Matter: Side matter") {
				t.Fatalf("owner cards missing from their own segments: %v", texts)
			}
			if w.End.After != 610 {
				t.Fatalf("final cursor after %d, want 610", w.End.After)
			}
			if startAfters[0] != 0 || startAfters[len(startAfters)-1] != 500 {
				t.Fatalf("cursor did not advance across pages: %v", startAfters)
			}
			return
		}
		cur = w.End
	}
	t.Fatalf("history did not finish paging: %v", startAfters)
}

func TestConversationWaitsForAllBlocksInWorkingSequence(t *testing.T) {
	w := kbwire.ConversationWindow{End: kbwire.ConversationCursor{After: 4, OwnerTurn: true}, Working: true}
	page := durablehistory.Page{Items: []proto.Item{
		{ID: "a#0", Seq: 5, TS: time.Unix(5, 0), Role: "assistant", Kind: proto.KindText, Text: "First"},
		{ID: "a#1", Seq: 5, TS: time.Unix(5, 0), Role: "assistant", Kind: proto.KindText, RuntimePlaceholder: true},
	}}
	read := func() {
		t.Helper()
		if err := appendConversationPage(&w, page, time.Time{}, conversationhistory.OwnerReceipts{}); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if w.End.After != 4 || len(w.Lines) != 0 {
		t.Fatal("partial sequence advanced the cursor")
	}
	page.Items[1].RuntimePlaceholder = false
	page.Items[1].Text = "Second"
	read()
	read()
	if w.End.After != 5 || len(w.Lines) != 2 || w.Lines[0].Text != "Assistant: First" || w.Lines[1].Text != "Assistant: Second" {
		t.Fatal(w)
	}
}

// Durable history calls a page partial for a gap anywhere in the segment. Only
// a page that is itself incomplete, or an outdated copy, may stop the reader.
func TestConversationPagePartialNotice(t *testing.T) {
	whole := durablehistory.Page{History: "h", Items: []proto.Item{{ID: "a", Seq: 1}}}
	notice, gap, offline := whole, whole, whole
	notice.Partial, gap.Partial = true, true
	offline.Partial, offline.Fallback = true, true
	for _, tc := range []struct {
		name          string
		first, source durablehistory.Page
		reads         int
		refused       string
	}{
		{"whole", whole, whole, 1, ""},
		{"gap elsewhere", notice, whole, 2, ""},
		{"gap in this page", notice, gap, 2, "step=history_source class=missing_range"},
		{"computer offline", offline, whole, 1, "step=history_page class=computer_offline"},
	} {
		reads := 0
		page, err := conversationPage(t.Context(), func(_ context.Context, _, _ string, p, out any) error {
			reads++
			*out.(*durablehistory.Page) = tc.first
			if p.(map[string]any)["strict_read"] == true {
				*out.(*durablehistory.Page) = tc.source
			}
			return nil
		}, "server", "main-chat", 0)
		if reads != tc.reads || (err == nil) != (tc.refused == "") || err != nil && err.Error() != tc.refused || err == nil && len(page.Items) != 1 {
			t.Fatalf("%s: reads %d, %v", tc.name, reads, err)
		}
	}
}

// The shape of a recorded Claude round: tool results are stored with role user,
// and the reply the owner waits for comes after them.
func TestConversationTurnContinuesAcrossToolResults(t *testing.T) {
	at := func(seq int) time.Time { return time.Unix(int64(seq), 0) }
	tool := func(seq int, name string) proto.Item {
		return proto.Item{ID: fmt.Sprintf("t%d", seq), Seq: seq, TS: at(seq), Role: "assistant", Kind: proto.KindToolUse, ToolName: name, ToolUseID: fmt.Sprintf("call-%d", seq)}
	}
	result := func(seq int) proto.Item {
		return proto.Item{ID: fmt.Sprintf("r%d", seq), Seq: seq, TS: at(seq), Role: "user", Kind: proto.KindToolResult, ToolUseID: fmt.Sprintf("call-%d", seq-1), Text: "PRIVATE OUTPUT"}
	}
	words := func(seq int, role, id, text string) proto.Item {
		return proto.Item{ID: fmt.Sprintf("m%d", seq), ClientMsgID: id, Seq: seq, TS: at(seq), Role: role, Kind: proto.KindText, Text: text}
	}
	picture := proto.Item{ID: "p3", Seq: 3, TS: at(3), Role: "user", Kind: proto.KindImage, ToolUseID: "call-2", Image: &proto.Image{}}
	sent := proto.Item{ID: "p1", ClientMsgID: "ask", Seq: 1, TS: at(1), Role: "user", Kind: proto.KindImage, Image: &proto.Image{}}
	queued := words(7, "user", "more", "[Image attached: /tmp/persona-tui-1/image-1-0.png]\n\nOne more thing")
	queued.Queued = true
	supervision := words(10, "user", "", "Check the task")
	supervision.Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "supervise"}
	relayed := words(13, "user", "", "From another conversation")
	relayed.From = "peer"
	wake := proto.Item{ID: "w16", Seq: 16, TS: at(16), Role: "system", Kind: proto.KindNotice, Wake: true, Task: &proto.TaskNote{}}
	absorbed := proto.Item{ID: "n8", Seq: 8, TS: at(8), Role: "system", Kind: proto.KindNotice, Task: &proto.TaskNote{}}
	items := []proto.Item{
		words(1, "user", "", "How do we work together?"), sent, // a stored copy without its send id
		tool(2, "Read"), result(3), picture, tool(4, "Bash"), result(5), words(6, "assistant", "", "Interim"),
		queued, absorbed, words(9, "assistant", "", "The formal reply"),
		supervision, tool(11, "Hidden"), words(12, "assistant", "", "Supervision reply"),
		relayed, result(14), words(15, "assistant", "", "Relay reply"),
		wake, words(17, "assistant", "", "Wake reply"),
	}
	var receipts []db.AssistantShareReceipt
	for id, text := range map[string]string{"ask": "How do we work together?", "more": "One more thing"} {
		_, digest, ok := assistantshare.PrepareOwnerTypedReceipt(text)
		if !ok {
			t.Fatal("receipt")
		}
		receipts = append(receipts, db.AssistantShareReceipt{ClientMsgID: id, ContentDigest: digest, CreatedAt: time.Unix(20, 0)})
	}
	want := []string{"User: How do we work together?", "Action: Read", "Action: Bash", "Assistant: Interim", "User: One more thing", "Assistant: The formal reply"}
	for _, size := range []int{1, 2, 3, 100} { // a new read continues from the cursor alone
		var cursor kbwire.ConversationCursor
		var got []string
		for cursor.After < 17 {
			var page durablehistory.Page
			end := min(17, cursor.After+size)
			for _, it := range items {
				if it.Seq > cursor.After && it.Seq <= end {
					page.Items = append(page.Items, it)
				}
			}
			page.ToSeq, page.MoreAfter = &end, end < 17
			w := kbwire.ConversationWindow{End: cursor}
			if err := appendConversationPage(&w, page, time.Time{}, conversationhistory.NewOwnerReceipts(receipts)); err != nil {
				t.Fatal(err)
			}
			for _, line := range w.Lines {
				got = append(got, line.Text)
			}
			cursor = w.End
		}
		if !slices.Equal(got, want) {
			t.Fatalf("pages of %d: %q", size, got)
		}
	}
}

func TestConversationReceiptLinksOnlyTheSameSend(t *testing.T) {
	_, digest, ok := assistantshare.PrepareOwnerTypedReceipt("Go on")
	if !ok {
		t.Fatal("receipt")
	}
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{ClientMsgID: "send", ContentDigest: digest, CreatedAt: time.Unix(1000, 0)}})
	item := proto.Item{Seq: 1, TS: time.Unix(1005, 0), Role: "user", Kind: proto.KindText, Text: "Go on"}
	if got := receipts.Linked(item); got.ClientMsgID != "send" {
		t.Fatal("the stored copy was not linked")
	}
	for name, change := range map[string]func(*proto.Item){
		"later":    func(it *proto.Item) { it.TS = time.Unix(1200, 0) },
		"edited":   func(it *proto.Item) { it.Text = "Go on now" },
		"relayed":  func(it *proto.Item) { it.From = "peer" },
		"injected": func(it *proto.Item) { it.Injected = &proto.Injected{Kind: proto.InjectedSystem} },
	} {
		other := item
		change(&other)
		if got := receipts.Linked(other); got.ClientMsgID != "" {
			t.Fatalf("%s input was taken for the owner's", name)
		}
	}
}
