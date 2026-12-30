package kbtools

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationBinding reads the conversation's own project for ConversationDirection.
// An unreadable book gives no binding, whatever the direction record says.
func ConversationBinding(ctx context.Context, book *convproject.Book, st convproject.Store, d *direction.Direction, machine, session, project string) (string, time.Time, bool) {
	bound, at, err := book.Binding(ctx, st, session)
	if err != nil {
		return "", time.Time{}, false
	}
	return ConversationDirection(d, bound, at, machine, project)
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

// Retain assistant turns only after a verified owner input. A scheduled or
// injected turn breaks that chain even when its reply has role assistant.
func conversationLine(it proto.Item, receipts conversationhistory.OwnerReceipts, first bool, ownerTurn *bool) string {
	if it.Role == "user" || it.Wake || it.Source != nil || it.Task != nil {
		*ownerTurn = false
	}
	if it.Withdrawn || it.Queued || it.RuntimePlaceholder || it.Stored != nil || it.FullSize != 0 || it.Wake || it.Source != nil || it.Injected != nil || it.From != "" || it.Task != nil || it.Compact != nil || it.NativeLoopID != "" {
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

func appendConversationPage(w *kbwire.ConversationWindow, page durablehistory.Page, since time.Time, receipts conversationhistory.OwnerReceipts) error {
	c := &w.End
	if page.Partial || page.Fallback {
		return kbwire.ErrSourceEventGap
	}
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
			if text := conversationLine(it, receipts, first, &c.OwnerTurn); text != "" {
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

func MemoryWindow(ctx context.Context, machine, session string, since time.Time, start kbwire.ConversationCursor, full func([]kbwire.ConversationLine) bool,
	dbStore any, book *acceptance.Book, own func(context.Context, bool) ([]proto.Session, string, error),
	options func(context.Context, bool) conversationhistory.Options, call conversationhistory.CallFunc, titles func(map[string]bool) (map[string]string, error)) (kbwire.ConversationWindow, error) {
	w := kbwire.ConversationWindow{End: start}
	store, ok := dbStore.(conversationCardStore)
	if !ok {
		return w, kbwire.ErrSourceEventGap
	}
	live, _, err := own(ctx, true)
	if err != nil {
		return w, err
	}
	opts := options(ctx, true)
	row, err := conversationhistory.Find(ctx, opts, live, session)
	if err != nil || row == nil || row.MachineID != machine || row.SessionID != session {
		return w, kbwire.ErrSourceEventGap
	}
	receipts, complete := opts.LoadOwnerReceiptsChecked(ctx, store, machine, session)
	if !complete {
		return w, kbwire.ErrSourceEventGap
	}
	w.Working = row.Status == proto.StatusWorking
	for {
		var page durablehistory.Page
		if err := call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": session, "after_seq": w.End.After, "limit": 256, "lazy_images": true}, &page); err != nil {
			return w, err
		}
		n := len(w.Lines)
		if err := appendConversationPage(&w, page, since, receipts); err != nil {
			return w, err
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
		return w, err
	}
	logical, err := store.LogicalConversation(ctx, machine, session)
	if err != nil {
		return w, err
	}
	places := map[[2]string]bool{{machine, session}: true}
	if logical != nil {
		if logical.Deleted {
			return w, kbwire.ErrSourceEventGap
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
				return w, err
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
