package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// MemoryBinding is also called immediately before dispatch. Never infer a
// destination from the text of a main conversation or from a worker's task.
func (h knowledgeHost) MemoryBinding(ctx context.Context, session, project string) (string, time.Time, bool) {
	s := h.s
	machine := s.directionMachine(ctx, s.settings(ctx), session)
	if !s.canReadPersonalMemory(ctx, machine, session) || s.conversationAvailable(ctx, machine, session) != nil {
		return "", time.Time{}, false
	}
	space := s.conversationSpaces(ctx, []string{session})[session]
	if !space.known || space.space != "" {
		return "", time.Time{}, false
	}
	main := s.isMain(ctx, session)
	if !conversationRoleAllowed(main, s.supervisionRoleOf(ctx, session).IsLeader(), project) {
		return "", time.Time{}, false
	}
	if main {
		return machine, time.Time{}, true
	}
	d := s.directions().Of(session)
	if d == nil || d.Outside != nil || d.EndedAt != nil || d.ConversationOnly || d.Project != project || d.At.IsZero() {
		return "", time.Time{}, false
	}
	since := d.At
	if d.ProjectSince.After(since) {
		since = d.ProjectSince
	}
	return machine, since, true
}

func conversationRoleAllowed(main, leader bool, project string) bool {
	if main {
		return project == ""
	}
	return leader && project != ""
}

func safeConversationText(text string) bool {
	return kbtools.SafeMemoryText(text)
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
	case proto.DecisionDirection, proto.DecisionOutward, proto.DecisionIrreversible:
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

func (h knowledgeHost) MemoryLines(ctx context.Context, machine, session string, since time.Time, emit func(string, time.Time, string)) error {
	s := h.s
	store, ok := s.store().(conversationCardStore)
	if !ok {
		return kbwire.ErrSourceEventGap
	}
	live, _, err := s.ownConversations(ctx, true)
	if err != nil {
		return err
	}
	opts := s.conversationHistoryOptions(ctx, true)
	row, err := conversationhistory.Find(ctx, opts, live, session)
	if err != nil || row == nil || row.MachineID != machine || row.SessionID != session {
		return kbwire.ErrSourceEventGap
	}
	receipts := opts.LoadOwnerReceipts(ctx, store, machine, session)
	after, first, ownerTurn := 0, true, false
	for {
		var page struct {
			Items []proto.Item `json:"items"`
			More  bool         `json:"more_after"`
		}
		if err := s.call(ctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": session, "after_seq": after, "lazy_images": true}, &page); err != nil {
			return err
		}
		before := after
		for _, it := range page.Items {
			if it.Seq <= after {
				continue
			}
			after = it.Seq
			isFirst := first && it.Role == "user" && it.Kind == proto.KindText
			first = first && !isFirst
			if it.TS.IsZero() || it.TS.Before(since) {
				continue
			}
			if text := conversationLine(it, receipts, isFirst, &ownerTurn); text != "" {
				id := it.ID
				if it.ClientMsgID != "" && it.Role == "user" {
					id = it.ClientMsgID
				}
				emit(id, it.TS, text)
			}
		}
		if !page.More {
			break
		}
		if after == before {
			return kbwire.ErrSourceEventGap
		}
	}
	logical, err := store.LogicalConversation(ctx, machine, session)
	if err != nil {
		return err
	}
	places := map[[2]string]bool{{machine, session}: true}
	if logical != nil {
		if logical.Deleted {
			return kbwire.ErrSourceEventGap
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
				return err
			}
			for _, rec := range page.Records {
				ix := rec.Interaction
				if ix.MachineID == q.Machine && ix.SessionID == q.Session && !ix.CreatedAt.Before(since) {
					if text := ownerCardText(rec); text != "" {
						emit("card:"+ix.ID, *rec.ResolvedAt, text)
					}
				}
			}
			if page.NextBefore == nil {
				break
			}
			q.Before, q.BeforeID = *page.NextBefore, page.NextBeforeID
		}
	}
	return nil
}
