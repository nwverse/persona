package db

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// VisitCardAnswers reads a single snapshot of the two authorities. A question
// can have a secondary todo_decisions entry. Use it only for supersession,
// never as independent proof of who answered an ask_user card.
func (d *DB) VisitCardAnswers(ctx context.Context, since time.Time, visit func(TodoRow, TodoDecisionRow, InteractionRecord, []string)) error {
	answers, err := d.cardAnswers(ctx, since)
	if err != nil {
		return err
	}
	for i := range answers {
		a := &answers[i]
		visit(a.task, a.decision, a.interaction, a.replaced)
	}
	return nil
}

type cardAnswer struct {
	task        TodoRow
	decision    TodoDecisionRow
	interaction InteractionRecord
	replaced    []string
}

func (d *DB) cardAnswers(ctx context.Context, since time.Time) ([]cardAnswer, error) {
	rows, err := d.pool.Query(ctx, `
 SELECT t.id, t.title, t.project, d.id, d.question, d.choice, d.created_at,
   d.source_message, d.ask_id, COALESCE(d.supersedes_id,''), NULL::jsonb, NULL::jsonb, NULL::jsonb, '', ARRAY[]::text[]
 FROM todo_decisions d JOIN `+todosTable+` t ON t.id=d.todo_id
 WHERE d.source='card' AND d.created_at >= $1 AND d.ask_id <> '' AND d.ask_id=d.source_message
   AND NOT EXISTS (SELECT FROM todo_decisions n WHERE n.supersedes_id=d.id)
 UNION ALL
 SELECT COALESCE(t.id,''), COALESCE(t.title,''), COALESCE(t.project,''), '', '', '', i.resolved_at,
   '', '', '', i.payload, i.resolution, i.answered_via, i.ended_by,
   ARRAY(SELECT d.question FROM todo_decisions d JOIN todo_decisions n ON n.supersedes_id=d.id
     WHERE d.source='card' AND d.todo_id=t.id AND d.source_message=i.id)
 FROM interactions i LEFT JOIN `+todosTable+` t ON t.id=i.payload->>'todo_id'
 WHERE i.resolved_at >= $1 AND i.status='resolved' AND i.kind='question'
   AND i.payload->>'tool_name'='ask_user' AND i.answered_via IS NOT NULL
 ORDER BY 7,4`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cardAnswer
	for rows.Next() {
		var t TodoRow
		var r TodoDecisionRow
		var rec InteractionRecord
		var payload, resolution, via []byte
		var replaced []string
		if err := rows.Scan(&t.ID, &t.Title, &t.Project, &r.ID, &r.Question, &r.Choice, &r.CreatedAt, &r.SourceMessage, &r.AskID, &r.SupersedesID, &payload, &resolution, &via, &rec.EndedBy, &replaced); err != nil {
			return nil, err
		}
		if payload != nil {
			if err := decodeInteractionRecord(&rec, payload, resolution, via); err != nil {
				return nil, err
			}
			rec.Status, rec.ResolvedAt = "resolved", &r.CreatedAt
			if !rec.OwnerAnsweredAskUser() {
				continue
			}
		} else {
			r.Source, r.TodoID = DecisionCard, t.ID
		}
		out = append(out, cardAnswer{t, r, rec, replaced})
	}
	return out, rows.Err()
}

// OwnerAnsweredAskUser reports whether rec is an ask_user card the owner answered themselves: on a paired device of
// theirs, or in a chat channel, whose press or reply the hub verified as the owner's. ended_by alone does not tell
// (its "device" covers a scoped credential too), so a card whose answerer was not recorded, or was the hub's token,
// an extension, a supervisor or a default, does not count. Neither does one dismissed, cancelled or answered late.
func (rec InteractionRecord) OwnerAnsweredAskUser() bool {
	r, via := rec.Resolution, rec.AnsweredVia
	if rec.Interaction.ToolName != "ask_user" || rec.Status != "resolved" || rec.ResolvedAt == nil || r == nil || via == nil {
		return false
	}
	if r.Outcome() != proto.OutcomeAnswered || r.Remembered || r.Late {
		return false
	}
	return via.Owner || via.Kind == AnsweredInChannel
}
