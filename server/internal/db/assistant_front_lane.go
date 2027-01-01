package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Who took an owner's message, in FrontLaneClaim.Claim.
const (
	FrontLaneMain  = "main"  // the main conversation's queue
	FrontLaneFront = "front" // answered beside it
	FrontLaneLead  = "lead"  // handed to the direction lead in Lead
	FrontLaneSteer = "steer" // the main conversation's, in the turn that runs
)

// frontLaneKeep is how long a claim is kept. A message is retried for minutes.
const frontLaneKeep = 30 * 24 * time.Hour

// FrontLaneClaim is who took one of the owner's messages to a conversation (#52083). Said is kept of a message that the
// conversation itself did not get, Answer of an answered one. ToldBy is the message that told the conversation of it, or
// that it got in place of one a lead gave back.
type FrontLaneClaim struct {
	Conversation string
	ClientMsgID  string
	Claim        string
	Said         string
	Answer       string
	Lead         string
	ToldBy       string
	At           time.Time
}

const frontLaneColumns = `conversation, client_msg_id, claim, said, answer, lead, told_by, at`

func scanFrontLane(row pgx.CollectableRow) (FrontLaneClaim, error) {
	var c FrontLaneClaim
	err := row.Scan(&c.Conversation, &c.ClientMsgID, &c.Claim, &c.Said, &c.Answer, &c.Lead, &c.ToldBy, &c.At)
	return c, err
}

func (d *DB) frontLaneRows(ctx context.Context, sql string, args ...any) ([]FrontLaneClaim, error) {
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanFrontLane)
}

// FrontLaneClaim is the claim on message id of conversation; false when nobody took it yet.
func (d *DB) FrontLaneClaim(ctx context.Context, conversation, id string) (FrontLaneClaim, bool, error) {
	out, err := d.frontLaneRows(ctx, `SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND client_msg_id=$2 AND part=0`, conversation, id)
	if err != nil || len(out) == 0 {
		return FrontLaneClaim{}, false, err
	}
	return out[0], true, nil
}

// ClaimFrontLane takes a message for c.Claim unless it is taken, and answers the claim that stands.
func (d *DB) ClaimFrontLane(ctx context.Context, c FrontLaneClaim) (FrontLaneClaim, error) {
	if c.Conversation == "" || c.ClientMsgID == "" || c.Claim == "" || c.At.IsZero() {
		return FrontLaneClaim{}, errors.New("front lane claim: conversation, message, claim and time are required")
	}
	if (c.Claim == FrontLaneLead) != (c.Lead != "") {
		return FrontLaneClaim{}, errors.New("front lane claim: a lead's claim, and no other, names its lead")
	}
	tag, err := d.pool.Exec(ctx, `INSERT INTO assistant_front_lane_claims (`+frontLaneColumns+`)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (conversation, client_msg_id, part) DO NOTHING`,
		c.Conversation, c.ClientMsgID, c.Claim, c.Said, c.Answer, c.Lead, c.ToldBy, c.At)
	if err != nil {
		return FrontLaneClaim{}, err
	}
	if tag.RowsAffected() == 0 {
		stands, ok, err := d.FrontLaneClaim(ctx, c.Conversation, c.ClientMsgID)
		if err == nil && !ok {
			err = errors.New("front lane claim: the claim that stood is gone")
		}
		return stands, err
	}
	// Housekeeping: the claim stands whether or not the old ones go now.
	_, _ = d.pool.Exec(ctx, `DELETE FROM assistant_front_lane_claims WHERE conversation=$1 AND at < $2`, c.Conversation, c.At.Add(-frontLaneKeep))
	return c, nil
}

// ReturnFrontLane gives message id, which was handed to a lead, back to its conversation as the message by. false: it is
// not with a lead, and went to the conversation as another message than by, which went in as far as anybody knows
// (FrontLaneNotTold).
func (d *DB) ReturnFrontLane(ctx context.Context, conversation, id, by string) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE assistant_front_lane_claims SET claim='main', lead='', said='', told_by=$3
		WHERE conversation=$1 AND client_msg_id=$2 AND part=0 AND (claim='lead' OR claim='main' AND told_by IN ('', $3))`, conversation, id, by)
	return tag.RowsAffected() > 0, err
}

// FrontLaneTaken are the latest messages since since that conversation did not get itself, at most most of them, oldest
// first.
func (d *DB) FrontLaneTaken(ctx context.Context, conversation string, since time.Time, most int) ([]FrontLaneClaim, error) {
	return d.frontLaneRows(ctx, `SELECT * FROM (SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND at >= $2 ORDER BY at DESC LIMIT $3) latest ORDER BY at`, conversation, since, most)
}

// TellFrontLane are the messages it did not get itself that conversation is told of with the owner's message by: those it was not
// told of yet, and on a retry of by the same ones again.
func (d *DB) TellFrontLane(ctx context.Context, conversation, by string) ([]FrontLaneClaim, error) {
	return d.frontLaneRows(ctx, `WITH told AS (UPDATE assistant_front_lane_claims SET told_by=$2
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND told_by IN ('', $2) RETURNING `+frontLaneColumns+`) SELECT * FROM told ORDER BY at`, conversation, by)
}

// FrontLaneNotTold takes back what TellFrontLane and ReturnFrontLane noted for a message that did not go in.
func (d *DB) FrontLaneNotTold(ctx context.Context, conversation, by string) error {
	if by == "" {
		return nil
	}
	_, err := d.pool.Exec(ctx, `UPDATE assistant_front_lane_claims SET told_by='' WHERE conversation=$1 AND told_by=$2`, conversation, by)
	return err
}
