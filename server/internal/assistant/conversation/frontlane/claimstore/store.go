// Package claimstore persists who took each of the owner's messages to a conversation (#52083) in PostgreSQL over the
// domain-neutral db.Executor seam.
//
//persona:layer application
package claimstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
)

// Store owns assistant_front_lane_claims without adding methods to *db.DB.
type Store struct {
	exec db.Executor
}

// New wraps database through db.NewExecutor: every statement uses the guarded pool and the manager's writer lease.
func New(database *db.DB) *Store {
	return &Store{exec: db.NewExecutor(database)}
}

// frontLaneKeep is how long a claim is kept. A message is retried for minutes.
const frontLaneKeep = 30 * 24 * time.Hour

const frontLaneColumns = `conversation, client_msg_id, claim, said, answer, at`

func scanFrontLane(row pgx.CollectableRow) (db.FrontLaneClaim, error) {
	var c db.FrontLaneClaim
	err := row.Scan(&c.Conversation, &c.ClientMsgID, &c.Claim, &c.Said, &c.Answer, &c.At)
	return c, err
}

func (s *Store) frontLaneRows(ctx context.Context, sql string, args ...any) ([]db.FrontLaneClaim, error) {
	rows, err := s.exec.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanFrontLane)
}

// FrontLaneClaim is the claim on message id of conversation; false when nobody took it yet.
func (s *Store) FrontLaneClaim(ctx context.Context, conversation, id string) (db.FrontLaneClaim, bool, error) {
	out, err := s.frontLaneRows(ctx, `SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND client_msg_id=$2 AND part=0`, conversation, id)
	if err != nil || len(out) == 0 {
		return db.FrontLaneClaim{}, false, err
	}
	return out[0], true, nil
}

// ClaimFrontLane takes a message for c.Claim unless it is taken, and answers the claim that stands.
func (s *Store) ClaimFrontLane(ctx context.Context, c db.FrontLaneClaim) (db.FrontLaneClaim, error) {
	if c.Conversation == "" || c.ClientMsgID == "" || c.Claim == "" || c.At.IsZero() {
		return db.FrontLaneClaim{}, errors.New("front lane claim: conversation, message, claim and time are required")
	}
	tag, err := s.exec.Exec(ctx, `INSERT INTO assistant_front_lane_claims (`+frontLaneColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (conversation, client_msg_id, part) DO NOTHING`,
		c.Conversation, c.ClientMsgID, c.Claim, c.Said, c.Answer, c.At)
	if err != nil {
		return db.FrontLaneClaim{}, err
	}
	if tag.RowsAffected() == 0 {
		stands, ok, err := s.FrontLaneClaim(ctx, c.Conversation, c.ClientMsgID)
		if err == nil && !ok {
			err = errors.New("front lane claim: the claim that stood is gone")
		}
		return stands, err
	}
	// Housekeeping: the claim stands whether or not the old ones go now.
	_, _ = s.exec.Exec(ctx, `DELETE FROM assistant_front_lane_claims WHERE conversation=$1 AND at < $2`, c.Conversation, c.At.Add(-frontLaneKeep))
	return c, nil
}

// FrontLaneAnswers are the latest answered messages of conversation since since, at most most of them, oldest first.
func (s *Store) FrontLaneAnswers(ctx context.Context, conversation string, since time.Time, most int) ([]db.FrontLaneClaim, error) {
	return s.frontLaneRows(ctx, `SELECT * FROM (SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND claim='front' AND at >= $2 ORDER BY at DESC LIMIT $3) latest ORDER BY at`, conversation, since, most)
}

// TellFrontLane are the answered messages that conversation is told of with the owner's message by: those it was not
// told of yet, and on a retry of by the same ones again.
func (s *Store) TellFrontLane(ctx context.Context, conversation, by string) ([]db.FrontLaneClaim, error) {
	return s.frontLaneRows(ctx, `WITH told AS (UPDATE assistant_front_lane_claims SET told_by=$2
		WHERE conversation=$1 AND claim='front' AND told_by IN ('', $2) RETURNING `+frontLaneColumns+`) SELECT * FROM told ORDER BY at`, conversation, by)
}

// FrontLaneNotTold takes back TellFrontLane for a message that did not go in.
func (s *Store) FrontLaneNotTold(ctx context.Context, conversation, by string) error {
	if by == "" {
		return nil
	}
	_, err := s.exec.Exec(ctx, `UPDATE assistant_front_lane_claims SET told_by='' WHERE conversation=$1 AND told_by=$2`, conversation, by)
	return err
}
