package kbtools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationBinding reads the conversation's own project for ConversationDirection.
// An unreadable book gives no binding, whatever the direction record says.
func ConversationBinding(ctx context.Context, book *convproject.Book, st convproject.Store, d *direction.Direction, machine, session, project string) (string, time.Time, error) {
	bound, at, err := book.Binding(ctx, st, session)
	if err != nil {
		return "", time.Time{}, kbwire.ConversationStep("project_binding", err)
	}
	host, since, ok := ConversationDirection(d, bound, at, machine, project)
	if !ok {
		return "", time.Time{}, kbwire.ConversationRefused("project_binding", "other_project_or_ended")
	}
	return host, since, nil
}

func BindConversations(selected map[string]string, bind func(session, project string) (string, time.Time, error)) map[string]kbwire.MemoryBinding {
	out := make(map[string]kbwire.MemoryBinding, len(selected))
	for session, project := range selected {
		machine, since, err := bind(session, project)
		out[session] = kbwire.MemoryBinding{Machine: machine, Since: since, Err: err}
	}
	return out
}

func BindingErrors(bindings map[string]kbwire.MemoryBinding) map[string]error {
	out := make(map[string]error, len(bindings))
	for session, b := range bindings {
		out[session] = b.Err
	}
	return out
}

// InMainSpace needs a known space: an unread one is not taken for the main one.
func InMainSpace(spaces map[string]string, id string) bool {
	space, known := spaces[id]
	return known && space == ""
}

func KnownSpaces[T any](out map[string]string, told map[string]T, read func(T) (string, bool)) {
	for id, t := range told {
		if space, known := read(t); known {
			out[id] = space
		}
	}
}

// ConversationsAvailable reads the deletions of sessions on machines, the ids
// of one computer, at once. A failed read makes every one unavailable. A store
// without such a read, or another computer, asks one for each.
func ConversationsAvailable(ctx context.Context, store any, machines, sessions []string, one func(context.Context, string, string) error) func(machine, session string) bool {
	single := func(machine, session string) bool { return one(ctx, machine, session) == nil }
	st, ok := store.(interface {
		ConversationDeletions(context.Context, string, []string) (map[string]json.RawMessage, error)
	})
	if !ok {
		return single
	}
	deleted := map[string]bool{}
	for _, machine := range machines {
		rows, err := st.ConversationDeletions(ctx, machine, sessions)
		if err != nil {
			return func(string, string) bool { return false }
		}
		for session := range rows {
			deleted[session] = true
		}
	}
	return func(machine, session string) bool {
		if !slices.Contains(machines, machine) {
			return single(machine, session)
		}
		return !deleted[session] && logicalhistory.CheckReservedWebBundleSessions(session) == nil
	}
}

// ConversationEligible names the first rule that keeps a conversation out.
func ConversationEligible(personal, available, mainSpace, role, granted bool) error {
	for _, rule := range []struct {
		ok    bool
		class string
	}{{personal, "not_owner_on_this_computer"}, {available, "deleted"}, {mainSpace, "private_or_unknown_space"}, {role, "not_main_or_leader"}, {granted, "sensitive_not_granted"}} {
		if !rule.ok {
			return kbwire.ConversationRefused("eligibility", rule.class)
		}
	}
	return nil
}

// ConversationDirection takes the project from the direction record, else from
// the conversation's own binding (bound, since boundAt). When both are set and
// disagree, neither project gets the text. History starts at the latest change,
// so text from an earlier binding never reaches the current project.
func ConversationDirection(d *direction.Direction, bound string, boundAt time.Time, machine, project string) (string, time.Time, bool) {
	if d == nil || d.Outside != nil || d.EndedAt != nil || d.ConversationOnly || d.At.IsZero() ||
		cmp.Or(d.Project, bound) != project || bound != "" && bound != project {
		return "", time.Time{}, false
	}
	since := d.At
	for _, at := range []time.Time{d.ProjectSince, boundAt} {
		if at.After(since) {
			since = at
		}
	}
	return machine, since, true
}

func ConversationRoleAllowed(main, leader bool, project string) bool {
	if main {
		return project == ""
	}
	return leader && project != ""
}

func safeConversationText(text string) bool {
	return safeMemoryText(text)
}

// Tool results and their attachments also have role user, but continue the
// turn. So does a task notice that did not wake the assistant.
func startsConversationTurn(it proto.Item) bool {
	return it.Role == "user" && it.Kind != proto.KindToolResult && it.ToolUseID == "" ||
		it.Wake || it.Source != nil || it.Task != nil && it.Role != "system"
}

// ownerPicture is a picture the owner sent with the words just read.
func ownerPicture(it proto.Item, words *proto.Item) bool {
	return words != nil && it.Kind == proto.KindImage && it.Role == "user" && it.ToolUseID == "" && it.From == "" && it.Injected == nil &&
		(it.Seq == words.Seq || it.ClientMsgID != "" && it.ClientMsgID == words.ClientMsgID)
}

// Retain assistant turns only after a verified owner input. A scheduled or
// injected turn breaks that chain even when its reply has role assistant.
func conversationLine(it proto.Item, receipts conversationhistory.OwnerReceipts, first bool, ownerTurn *bool) string {
	if startsConversationTurn(it) {
		*ownerTurn = false
	}
	if it.Withdrawn || it.RuntimePlaceholder || it.Stored != nil || it.FullSize != 0 || it.Wake || it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || it.Compact != nil || it.NativeLoopID != "" {
		return ""
	}
	if *ownerTurn && it.Kind == proto.KindToolUse && safeConversationText(it.ToolName) {
		return "Action: " + strings.Join(strings.Fields(it.ToolName), " ")
	}
	m, ok := conversationhistory.MessageWithReceipts(it, receipts, first)
	if !ok || !safeConversationText(m.Text) {
		return ""
	}
	if m.Role == "user" && m.Origin == assistantwire.AssistantMessageOriginHumanDirect {
		*ownerTurn = true
		return "User: " + m.Text
	}
	if m.Role == "assistant" && *ownerTurn {
		return "Assistant: " + m.Text
	}
	return ""
}

func ownerCardText(rec db.InteractionRecord) string {
	ix, r, via := rec.Interaction, rec.Resolution, rec.AnsweredVia
	if rec.Status != "resolved" || rec.EndedBy != db.EndedByDevice || via == nil || via.Kind != db.AnsweredOnDevice || !via.Owner ||
		rec.ResolvedAt == nil || rec.ResolvedAt.IsZero() || ix.CreatedAt.IsZero() || rec.ResolvedAt.Before(ix.CreatedAt) ||
		ix.Kind != proto.IxQuestion || ix.ToolName != "ask_user" || ix.Private || ix.Secret || len(ix.Fields) != 0 || ix.Delegating || ix.QuestionSourceUnavailable ||
		cardpolicy.OwnerAuthLinkQuestion(ix) || cardpolicy.QuestionOwnerSource(ix) == "secret_form" ||
		r == nil || r.Cancel || r.Dismiss || r.AnsweredBy != "" || r.Remembered || len(ix.Questions) == 0 || len(ix.Questions) != len(r.Answers) || proto.HasDuplicateQuestionText(ix.Questions) {
		return ""
	}
	switch ix.DecisionClass {
	case proto.DecisionOwnerKnows, proto.DecisionDirection, proto.DecisionOutward, proto.DecisionIrreversible:
	default:
		return ""
	}
	matter := ix.TaskTitle
	if matter == "" {
		matter = ix.SessionTitle
	}
	if matter == "" {
		matter = string(ix.TodoID)
	}
	if matter == "" {
		matter = ix.SessionID
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Owner answered at %s. Matter: %s", rec.ResolvedAt.UTC().Format(time.RFC3339Nano), matter)
	for _, q := range ix.Questions {
		answer := r.Answers[q.Question]
		if !safeConversationText(q.Question) || !safeConversationText(answer) {
			return ""
		}
		fmt.Fprintf(&b, "\nQuestion: %s\nSelected: %s", q.Question, answer)
	}
	if !safeConversationText(b.String()) {
		return ""
	}
	return b.String()
}

type conversationCardStore interface {
	InteractionsPage(context.Context, db.InteractionQuery) (db.InteractionPage, error)
	LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error)
}

// conversationPage reads one page. Durable history reports a page as partial
// when any range of that segment was never stored, even if this page is whole.
// Reading the source directly tells a real gap in the page from that notice.
func conversationPage(ctx context.Context, call conversationhistory.CallFunc, machine, session string, after int) (durablehistory.Page, error) {
	var page durablehistory.Page
	params := map[string]any{"session_id": session, "after_seq": after, "limit": 256, "lazy_images": true}
	if err := call(ctx, machine, assistantwire.DeviceSessionItems, params, &page); err != nil {
		return page, kbwire.ConversationStep("history_page", err)
	}
	if page.Partial && !page.Fallback {
		page = durablehistory.Page{}
		params["strict_read"] = true
		if err := call(ctx, machine, assistantwire.DeviceSessionItems, params, &page); err != nil {
			return page, kbwire.ConversationStep("history_source", err)
		}
	}
	switch {
	case page.Fallback:
		return page, kbwire.ConversationRefused("history_page", "computer_offline")
	case page.Partial:
		return page, kbwire.ConversationRefused("history_source", "missing_range")
	}
	return page, nil
}

func appendConversationPage(w *kbwire.ConversationWindow, page durablehistory.Page, since time.Time, receipts conversationhistory.OwnerReceipts) error {
	c := &w.End
	if c.History != "" && page.History != c.History || page.ToSeq != nil && *page.ToSeq < c.After || page.ClearFloorSeq != nil && *page.ClearFloorSeq > c.After {
		*w = kbwire.ConversationWindow{More: true}
		w.End.History = page.History
		if page.ClearFloorSeq != nil {
			w.End.After = *page.ClearFloorSeq
		}
		return nil
	}
	c.History = page.History
	before := c.After
	var words *proto.Item // the owner's latest words on this page
	// A sequence is a group of blocks. The next read starts strictly
	// after the group, so never checkpoint just its first block.
	for items := page.Items; len(items) > 0; {
		seq := items[0].Seq
		n := 1
		for n < len(items) && items[n].Seq == seq {
			n++
		}
		group := items[:n]
		items = items[n:]
		if seq <= c.After {
			continue
		}
		if page.CommittedToSeq != nil && seq > *page.CommittedToSeq || w.Working && slices.ContainsFunc(group, func(it proto.Item) bool {
			return it.Queued || it.RuntimePlaceholder
		}) {
			w.Working = true
			w.More = false
			return nil
		}
		start := len(w.Lines)
		for _, it := range group {
			first := !c.SeenUser && it.Role == "user" && it.Kind == proto.KindText
			c.SeenUser = c.SeenUser || first
			if it.TS.IsZero() || it.TS.Before(since) {
				c.OwnerTurn = false
				continue
			}
			w.Last = it.TS
			if ownerPicture(it, words) {
				continue
			}
			it = receipts.Linked(it)
			if text := conversationLine(it, receipts, first, &c.OwnerTurn); text != "" {
				if it.Role == "user" {
					words = &it
				}
				id := it.ID
				if _, physical, ok := proto.ParseSegmentItemID(id); ok {
					id = physical
				}
				if it.ClientMsgID != "" && it.Role == "user" {
					id = it.ClientMsgID
				}
				w.Lines = append(w.Lines, kbwire.ConversationLine{ID: kbwire.ConversationLineID(id), At: it.TS, Text: text, User: it.Role == "user"})
			}
		}
		c.After = seq
		for i := start; i < len(w.Lines); i++ {
			w.Lines[i].Cursor = *c
		}
	}
	if page.ToSeq != nil {
		end := *page.ToSeq
		if page.CommittedToSeq != nil {
			end = min(end, *page.CommittedToSeq)
		}
		c.After = max(c.After, end)
	}
	w.More = page.MoreAfter || page.More
	if w.More && before == c.After {
		return kbwire.ErrSourceEventGap
	}
	return nil
}

// MemoryWindow reads a conversation MemoryBinding already allowed. It looks the
// root up by its own ID. The extension-facing conversation lists apply the
// reader's grant and are empty of a conversation with sensitive categories.
func MemoryWindow(ctx context.Context, machine, session string, since time.Time, start kbwire.ConversationCursor, full func([]kbwire.ConversationLine) bool,
	dbStore any, book *acceptance.Book, find func(context.Context, string, string) (proto.Session, bool),
	options func(context.Context, bool) conversationhistory.Options, call conversationhistory.CallFunc, titles func(map[string]bool) (map[string]string, error)) (kbwire.ConversationWindow, error) {
	w := kbwire.ConversationWindow{End: start}
	store, ok := dbStore.(conversationCardStore)
	if !ok {
		return w, kbwire.ConversationRefused("store", "unavailable")
	}
	receipts, complete := options(ctx, true).LoadOwnerReceiptsChecked(ctx, store, machine, session)
	if !complete {
		return w, kbwire.ConversationRefused("owner_receipts", "incomplete")
	}
	// A conversation no computer lists is not in a turn. Its history can still
	// come from the durable copy, and an unreadable one fails on the page.
	row, listed := find(ctx, machine, session)
	w.Working = listed && row.Status == proto.StatusWorking
	for {
		page, err := conversationPage(ctx, call, machine, session, w.End.After)
		if err != nil {
			return w, err
		}
		n := len(w.Lines)
		if err := appendConversationPage(&w, page, since, receipts); err != nil {
			return w, kbwire.ConversationStep("history_page", err)
		}
		if len(w.Lines) == 0 && w.More {
			return w, nil
		}
		if !w.More || full(w.Lines[n:]) {
			break
		}
	}
	cards, err := conversationTaskCards(ctx, dbStore, book, titles, since)
	if err != nil {
		return w, kbwire.ConversationStep("task_cards", err)
	}
	logical, err := store.LogicalConversation(ctx, machine, session)
	if err != nil {
		return w, kbwire.ConversationStep("logical_conversation", err)
	}
	places := map[[2]string]bool{{machine, session}: true}
	if logical != nil {
		if logical.Deleted {
			return w, kbwire.ConversationRefused("logical_conversation", "deleted")
		}
		for _, seg := range logical.Segments {
			if seg.Ordinal >= logical.ClearFloorOrdinal && seg.MachineID != "" && seg.SessionID != "" {
				places[[2]string{seg.MachineID, seg.SessionID}] = true
			}
		}
	}
	for place := range places {
		q := db.InteractionQuery{Machine: place[0], Session: place[1], Kind: proto.IxQuestion, Since: since, Limit: 500}
		for {
			page, err := store.InteractionsPage(ctx, q)
			if err != nil {
				return w, kbwire.ConversationStep("device_cards", err)
			}
			for _, rec := range page.Records {
				ix := rec.Interaction
				if ix.MachineID == q.Machine && ix.SessionID == q.Session && !ix.CreatedAt.Before(since) {
					if text := ownerCardText(rec); text != "" {
						cards = append(cards, kbwire.ConversationLine{ID: kbwire.ConversationLineID("card:" + ix.ID), At: *rec.ResolvedAt, Text: text, Card: true, User: true})
					}
				}
			}
			if page.NextBefore == nil {
				break
			}
			q.Before, q.BeforeID = *page.NextBefore, page.NextBeforeID
		}
	}
	for _, card := range cards {
		if !w.More || !card.At.After(w.Last) {
			w.Lines = append(w.Lines, card)
		}
	}
	return w, nil
}
