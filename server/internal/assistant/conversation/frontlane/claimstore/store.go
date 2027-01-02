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

const frontLaneColumns = `conversation, client_msg_id, claim, said, answer, lead, told_by, at`

func scanFrontLane(row pgx.CollectableRow) (db.FrontLaneClaim, error) {
	var c db.FrontLaneClaim
	err := row.Scan(&c.Conversation, &c.ClientMsgID, &c.Claim, &c.Said, &c.Answer, &c.Lead, &c.ToldBy, &c.At)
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
	if (c.Claim == db.FrontLaneLead) != (c.Lead != "") {
		return db.FrontLaneClaim{}, errors.New("front lane claim: a lead's claim, and no other, names its lead")
	}
	tag, err := s.exec.Exec(ctx, `INSERT INTO assistant_front_lane_claims (`+frontLaneColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (conversation, client_msg_id, part) DO NOTHING`,
		c.Conversation, c.ClientMsgID, c.Claim, c.Said, c.Answer, c.Lead, c.ToldBy, c.At)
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

// ReturnFrontLane gives message id, which was handed to a lead, back to its conversation as the message by. false: it is
// not with a lead, and went to the conversation as another message than by, which went in as far as anybody knows
// (FrontLaneNotTold).
func (s *Store) ReturnFrontLane(ctx context.Context, conversation, id, by string) (bool, error) {
	tag, err := s.exec.Exec(ctx, `UPDATE assistant_front_lane_claims SET claim='main', lead='', said='', told_by=$3
		WHERE conversation=$1 AND client_msg_id=$2 AND part=0 AND (claim='lead' OR claim='main' AND told_by IN ('', $3))`, conversation, id, by)
	return tag.RowsAffected() > 0, err
}

// FrontLaneTaken are the latest messages since since that conversation did not get itself, at most most of them, oldest
// first.
func (s *Store) FrontLaneTaken(ctx context.Context, conversation string, since time.Time, most int) ([]db.FrontLaneClaim, error) {
	return s.frontLaneRows(ctx, `SELECT * FROM (SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND at >= $2 ORDER BY at DESC LIMIT $3) latest ORDER BY at`, conversation, since, most)
}

// TellFrontLane are the messages it did not get itself that conversation is told of with the owner's message by: those it was not
// told of yet, and on a retry of by the same ones again.
func (s *Store) TellFrontLane(ctx context.Context, conversation, by string) ([]db.FrontLaneClaim, error) {
	return s.frontLaneRows(ctx, `WITH told AS (UPDATE assistant_front_lane_claims SET told_by=$2
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND told_by IN ('', $2) RETURNING `+frontLaneColumns+`) SELECT * FROM told ORDER BY at`, conversation, by)
}

// FrontLaneNotTold takes back what TellFrontLane and ReturnFrontLane noted for a message that did not go in.
func (s *Store) FrontLaneNotTold(ctx context.Context, conversation, by string) error {
	if by == "" {
		return nil
	}
	_, err := s.exec.Exec(ctx, `UPDATE assistant_front_lane_claims SET told_by='' WHERE conversation=$1 AND told_by=$2`, conversation, by)
	return err
}
