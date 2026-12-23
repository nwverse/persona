package db

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Cached background importance judgments for chat timeline highlights (#18813,
// migrations/manager/20261202063727_timeline_turn_judgments.sql).

const timelineTurnJudgmentReasonMaxRunes = 200

// TimelineTurnJudgment stores one judged turn (including empty marks so ordinary turns are not re-judged).
type TimelineTurnJudgment struct {
	MachineID     wireids.MachineID
	SessionID     wireids.SessionID
	History       string
	ItemID        proto.UserInputItemID
	Seq           int
	ContentHash   string
	PromptVersion int
	ModelFP       string
	Marks         []string
	Reason        string
	JudgedAt      time.Time
}

func clipTimelineJudgmentReason(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= timelineTurnJudgmentReasonMaxRunes {
		return s
	}
	return string([]rune(s)[:timelineTurnJudgmentReasonMaxRunes])
}

// TimelineTurnJudgments returns all cached judgments for (machine, session, history), keyed by item id.
func (d *DB) TimelineTurnJudgments(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history string) (map[proto.UserInputItemID]TimelineTurnJudgment, error) {
	out := map[proto.UserInputItemID]TimelineTurnJudgment{}
	if d.sets&ManagerSet == 0 || machine == "" || session == "" || history == "" {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT machine_id, session_id, history, item_id, seq, content_hash, prompt_version, model_fp, marks, reason, judged_at
		FROM timeline_turn_judgments
		WHERE machine_id = $1 AND session_id = $2 AND history = $3
		ORDER BY seq, item_id`, string(machine), string(session), history)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			r        TimelineTurnJudgment
			mid, sid string
			itemID   string
			pv       int16
		)
		if err := rows.Scan(&mid, &sid, &r.History, &itemID, &r.Seq, &r.ContentHash, &pv, &r.ModelFP, &r.Marks, &r.Reason, &r.JudgedAt); err != nil {
			return nil, err
		}
		r.MachineID = wireids.MachineID(mid)
		r.SessionID = wireids.SessionID(sid)
		r.ItemID = proto.UserInputItemID(itemID)
		r.PromptVersion = int(pv)
		out[r.ItemID] = r
	}
	return out, rows.Err()
}

// UpsertTimelineTurnJudgments writes one or more turn judgments atomically.
func (d *DB) UpsertTimelineTurnJudgments(ctx context.Context, rows []TimelineTurnJudgment) error {
	if d.sets&ManagerSet == 0 || len(rows) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		const q = `INSERT INTO timeline_turn_judgments
			(machine_id, session_id, history, item_id, seq, content_hash, prompt_version, model_fp, marks, reason, judged_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (machine_id, session_id, history, item_id) DO UPDATE SET
				seq = EXCLUDED.seq,
				content_hash = EXCLUDED.content_hash,
				prompt_version = EXCLUDED.prompt_version,
				model_fp = EXCLUDED.model_fp,
				marks = EXCLUDED.marks,
				reason = EXCLUDED.reason,
				judged_at = EXCLUDED.judged_at`
		now := time.Now().UTC()
		for _, r := range rows {
			if r.MachineID == "" || r.SessionID == "" || r.History == "" || r.ItemID == "" || r.Seq <= 0 || r.PromptVersion <= 0 {
				continue
			}
			marks := r.Marks
			if marks == nil {
				marks = []string{}
			} else {
				marks = slices.Clone(marks)
			}
			at := r.JudgedAt
			if at.IsZero() {
				at = now
			}
			if _, err := tx.Exec(ctx, q,
				string(r.MachineID), string(r.SessionID), r.History, string(r.ItemID),
				r.Seq, r.ContentHash, int16(r.PromptVersion), r.ModelFP, marks, clipTimelineJudgmentReason(r.Reason), at); err != nil {
				return err
			}
		}
		return nil
	})
}

// AdoptTimelineTurnJudgments gives turns that have no judgment under their conversation's current history token the one
// the same turn has under an earlier token (#39845), and returns how many it moved. want is one row per turn, all of one
// conversation and token: its item, its seq and, as ContentHash, only the turn's source hash (a stored hash up to its
// first colon), with the prompt version and the model the judgment must be of. The newest judgment that agrees on all of
// them is moved, not copied, so a conversation keeps one row a turn however often its token changes; JudgedAt stays, so
// the retention counts from when the turn was judged. The summaries it was judged with are the caller's to compare, as
// for a row that was always under this token.
func (d *DB) AdoptTimelineTurnJudgments(ctx context.Context, want []TimelineTurnJudgment) (int64, error) {
	if d.sets&ManagerSet == 0 || len(want) == 0 {
		return 0, nil
	}
	of := want[0]
	if of.MachineID == "" || of.SessionID == "" || of.History == "" || of.ModelFP == "" {
		return 0, nil
	}
	items, sources, seqs := make([]string, len(want)), make([]string, len(want)), make([]int32, len(want))
	for i, w := range want {
		items[i], sources[i], seqs[i] = string(w.ItemID), w.ContentHash, int32(w.Seq)
	}
	tag, err := d.pool.Exec(ctx, `UPDATE timeline_turn_judgments t SET history = $3, seq = f.seq
		FROM (
			SELECT DISTINCT ON (j.item_id) j.item_id, j.history, w.seq
			FROM timeline_turn_judgments j
			JOIN unnest($6::text[], $7::text[], $8::int[]) AS w(item_id, source, seq)
				ON j.item_id = w.item_id AND split_part(j.content_hash, ':', 1) = w.source
			WHERE j.machine_id = $1 AND j.session_id = $2 AND j.history <> $3 AND j.prompt_version = $4 AND j.model_fp = $5
				AND NOT EXISTS (SELECT 1 FROM timeline_turn_judgments c
					WHERE c.machine_id = $1 AND c.session_id = $2 AND c.history = $3 AND c.item_id = w.item_id)
			ORDER BY j.item_id, j.judged_at DESC
		) f
		WHERE t.machine_id = $1 AND t.session_id = $2 AND t.history = f.history AND t.item_id = f.item_id`,
		string(of.MachineID), string(of.SessionID), of.History, int16(of.PromptVersion), of.ModelFP, items, sources, seqs)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PruneTimelineTurnJudgments removes judgments older than cutoff and returns how many rows were deleted.
func (d *DB) PruneTimelineTurnJudgments(ctx context.Context, cutoff time.Time) (int64, error) {
	if d.sets&ManagerSet == 0 || cutoff.IsZero() {
		return 0, nil
	}
	tag, err := d.pool.Exec(ctx, `DELETE FROM timeline_turn_judgments WHERE judged_at < $1`, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
