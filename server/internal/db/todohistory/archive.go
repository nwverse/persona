package todohistory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The cursor is private to the store. Positions correspond to the hot array,
// so a wait that needs delivery can outlive its neighbors without changing
// their order. Count detects missing batches on a timeline read.
type cursor struct {
	Summary
	HotDigest []byte  `json:"hot_digest"`
	Previews  []int64 `json:"previews,omitempty"`
	// Input indexes already archived in an earlier version. Their hot
	// previews may no longer be present when the same batch is replayed.
	Mirrored  []int   `json:"mirrored,omitempty"`
	Version   int64   `json:"version"`
	Count     int64   `json:"count"`
	Next      int64   `json:"next"`
	Positions []int64 `json:"positions"`
	Input     []byte  `json:"input,omitempty"`
}

type segment struct {
	Position int64           `json:"position"`
	Payload  json.RawMessage `json:"payload"`
}

// ErrRoundRecorded tells a delayed dispatch or completion that its original
// receipt is already durable even though the hot log no longer includes it.
var ErrRoundRecorded = errors.New("brief round already recorded")

var corrupt = errors.New("inconsistent task history")

func parseCursor(raw []byte) (cursor, error) {
	var c cursor
	if len(raw) == 0 {
		return c, nil
	}
	if json.Unmarshal(raw, &c) != nil || c.Scopes < 0 || len(c.HotDigest) != sha256.Size || c.Version < 1 || c.Count < c.Version || c.Next < c.Count+int64(len(c.Positions)-len(c.Previews)) {
		return cursor{}, corrupt
	}
	var last int64
	for _, pos := range c.Positions {
		if pos <= last || pos > c.Next {
			return cursor{}, corrupt
		}
		last = pos
	}
	last = 0
	for _, pos := range c.Previews {
		if pos <= last || !slices.Contains(c.Positions, pos) {
			return cursor{}, corrupt
		}
		last = pos
	}
	return c, nil
}

// A legacy writer may append to a plain hot array. It may not shift, replace
// or remove any of the positions that the cursor authenticates. PostgreSQL
// returns jsonb in its normalized text representation, including key order.
func (c cursor) checkHot(items []json.RawMessage) error {
	if c.Version == 0 {
		return nil
	}
	if len(items) < len(c.Positions) {
		return corrupt
	}
	h := sha256.New()
	h.Write([]byte("["))
	for i, item := range items[:len(c.Positions)] {
		if i > 0 {
			h.Write([]byte(", "))
		}
		h.Write(item)
	}
	h.Write([]byte("]"))
	if !bytes.Equal(c.HotDigest, h.Sum(nil)) {
		return corrupt
	}
	return nil
}

// Compare equivalent RFC 3339 instants across a typed read and re-encode.
// Legacy numeric timestamps keep their exact equality semantics.
func sameTime(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	// A typed legacy read maps absent and null timestamps to Go zero.
	parse := func(raw json.RawMessage) (time.Time, bool) {
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte(`""`)) {
			return time.Time{}, true
		}
		var t time.Time
		if raw[0] != '"' || json.Unmarshal(raw, &t) != nil {
			return time.Time{}, false
		}
		return t, true
	}
	x, ok := parse(a)
	y, valid := parse(b)
	return ok && valid && x.Equal(y)
}

// The caller owns the parent lock until both writes commit. Check the complete
// batch against the stored rows, including trigger changes and skipped rows.
// An identical conflict is a replay. A different one must abort the transaction.
func storeBatch(ctx context.Context, tx pgx.Tx, kind, id string, version int64, items []segment) error {
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, `INSERT INTO todo_history_segments AS h
   (kind,todo_id,brief_id,version,seq,position,payload,digest)
   SELECT $1,CASE WHEN $1='review' THEN $2::text END,CASE WHEN $1='brief' THEN $2::text END,
    $3,n-1,(e->>'position')::bigint,e->'payload',sha256(convert_to((e->'payload')::text,'UTF8'))
   FROM jsonb_array_elements($4::jsonb) WITH ORDINALITY a(e,n)
   ON CONFLICT (kind,entity_id,version,seq) DO UPDATE SET payload=excluded.payload
    WHERE h.position=excluded.position AND h.payload=excluded.payload AND h.digest=excluded.digest`, kind, id, version, data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(items)) {
		return corrupt
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT count(*)=jsonb_array_length($4::jsonb)
    AND bool_and(seq < jsonb_array_length($4::jsonb)
      AND position=($4::jsonb->seq->>'position')::bigint
      AND payload=$4::jsonb->seq->'payload' AND digest=sha256(convert_to(payload::text,'UTF8')))
   FROM todo_history_segments WHERE kind=$1 AND entity_id=$2 AND version=$3`, kind, id, version, data).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return corrupt
	}
	return nil
}

// prepare returns the hot array and its cursor for the parent write. The
// initial plain array needs no cursor until the first event moves to storage.
func prepare(ctx context.Context, tx pgx.Tx, kind, id string, raw, old, meta []byte, undoRound int) ([]byte, []byte, error) {
	s, err := selectEvents(kind, raw)
	if err != nil {
		return nil, nil, err
	}
	c, err := parseCursor(meta)
	if err != nil {
		return nil, nil, err
	}
	previous, err := decode(old)
	if err != nil {
		return nil, nil, err
	}
	if err := c.checkHot(previous); err != nil {
		return nil, nil, err
	}
	input, err := json.Marshal(s.entries)
	if err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(input)
	replay := bytes.Equal(c.Input, digest[:])
	hot := make([]json.RawMessage, 0, len(s.entries))
	var cold []segment
	var positions, previews []int64
	// Replaying the same full input after a lost commit response must verify
	// the original segment instead of assigning new positions to its events.
	if replay {
		return replayBatch(ctx, tx, kind, id, s, old, meta, c)
	}
	if c.Version == 0 {
		c.Positions = make([]int64, len(previous))
		for i := range previous {
			c.Positions[i] = int64(i + 1)
		}
		c.Next = int64(len(previous))
	}
	if len(c.Positions) > len(previous) {
		return nil, nil, corrupt
	}
	// Older managers can append to a plain array without updating the cursor.
	for len(c.Positions) < len(previous) {
		c.Next++
		c.Positions = append(c.Positions, c.Next)
	}
	if c.Version != 0 || s.preview != nil || slices.Contains(s.keep, false) || len(previous) > len(s.entries) {
		if err := align(kind, &c, previous, s, undoRound); err != nil {
			return nil, nil, err
		}
	}
	if kind == Brief && c.Version > 0 {
		for _, e := range s.events[min(len(c.Positions), len(s.events)):] {
			if e.Round == "" || e.Kind != "dispatch" && e.Kind != "completion" {
				continue
			}
			var found bool
			err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM todo_history_segments
    WHERE brief_id=$1 AND payload->>'round_id'=$2 AND payload->>'kind'=$3
      AND ($3='dispatch' OR payload->>'todo_id'=$4))`, id, e.Round, e.Kind, e.Todo).Scan(&found)
			if err != nil {
				return nil, nil, err
			}
			if found {
				return nil, nil, ErrRoundRecorded
			}
		}
	}
	c.Mirrored = nil
	for i, item := range s.entries {
		var pos int64
		if i < len(c.Positions) {
			pos = c.Positions[i]
		} else {
			c.Next++
			pos = c.Next
		}
		mirrored := slices.Contains(c.Previews, pos)
		oversized := s.preview != nil && i == len(s.entries)-1
		if !s.keep[i] || oversized {
			if mirrored {
				c.Mirrored = append(c.Mirrored, i)
			} else {
				cold = append(cold, segment{pos, item})
			}
		}
		if s.keep[i] {
			if oversized {
				item = s.preview
			}
			if oversized || mirrored {
				previews = append(previews, pos)
			}
			positions = append(positions, pos)
			hot = append(hot, item)
		}
	}
	if len(cold) > 0 {
		c.Version++
		c.Count += int64(len(cold))
		c.Input = digest[:]
		if err := storeBatch(ctx, tx, kind, id, c.Version, cold); err != nil {
			return nil, nil, fmt.Errorf("archive %s history: %w", kind, err)
		}
	} else {
		c.Input = nil
		c.Mirrored = nil
	}
	data, err := json.Marshal(hot)
	if err != nil {
		return nil, nil, err
	}
	if c.Version == 0 {
		meta = nil
	} else {
		c.Positions, c.Previews = positions, previews
		if kind == Brief {
			c.Summary = s.summarize(c.Summary)
		}
		if err = tx.QueryRow(ctx, `SELECT sha256(convert_to($1::jsonb::text,'UTF8'))`, data).Scan(&c.HotDigest); err != nil {
			return nil, nil, err
		}
		meta, err = json.Marshal(c)
		if err != nil {
			return nil, nil, err
		}
	}
	return data, meta, nil
}

// Match on immutable identity only. A park can acquire an outcome or an
// answer after newer reviews have arrived. Continuations can retract their
// own scope event, and a fulfilled commitment removes its temporary decision.
func align(kind string, c *cursor, previous []json.RawMessage, s selection, undoRound int) error {
	slots := make([]int64, 0, len(previous))
	skipped := false
	for i, raw := range previous {
		var prior event
		if json.Unmarshal(raw, &prior) != nil {
			return corrupt
		}
		if len(slots) < len(s.events) {
			e := s.events[len(slots)]
			if sameTime(prior.At, e.At) && prior.Verdict == e.Verdict && prior.Kind == e.Kind && prior.Round == e.Round && prior.Todo == e.Todo {
				slots = append(slots, c.Positions[i])
				continue
			}
		}
		undo := undoRound > 0 && prior.Verdict == "rework" && prior.By == "reviewer" && prior.ReworkRound == undoRound
		scope := kind == Brief && (prior.Kind == "scope" || prior.Kind == "estimate")
		review := kind == Reviews && i == len(previous)-1 && (strings.HasPrefix(prior.Note, "outward-promise:") || undo)
		if !skipped && len(previous) == len(s.events)+1 && (scope || review) {
			// Removing a preview alone would resurrect the full event on read.
			if slices.Contains(c.Previews, c.Positions[i]) {
				return errors.New("cannot retract a mirrored history entry")
			}
			skipped = true
			continue
		}
		return errors.New("task history changed before write")
	}
	if skipped && len(slots) != len(s.events) {
		return corrupt
	}
	c.Positions = slots
	return nil
}

func replayBatch(ctx context.Context, tx pgx.Tx, kind, id string, s selection, old, meta []byte, c cursor) ([]byte, []byte, error) {
	var hot, cold []json.RawMessage
	mirrored := c.Mirrored
	for i, item := range s.entries {
		oversized := i == len(s.entries)-1 && s.preview != nil
		if !s.keep[i] || oversized {
			if len(mirrored) > 0 && mirrored[0] == i {
				mirrored = mirrored[1:]
			} else {
				cold = append(cold, item)
			}
		}
		if s.keep[i] {
			if oversized {
				item = s.preview
			}
			hot = append(hot, item)
		}
	}
	if len(mirrored) != 0 || len(cold) == 0 {
		return nil, nil, corrupt
	}
	a, err := json.Marshal(hot)
	if err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(cold)
	if err != nil {
		return nil, nil, err
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT $4::jsonb=$5::jsonb AND jsonb_agg(payload ORDER BY seq)=$6::jsonb
   AND min(seq)=0 AND max(seq)=count(*)-1 AND bool_and(digest=sha256(convert_to(payload::text,'UTF8')))
  FROM todo_history_segments WHERE kind=$1 AND entity_id=$2 AND version=$3`, kind, id, c.Version, old, a, b).Scan(&ok)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, corrupt
	}
	return a, meta, nil
}
