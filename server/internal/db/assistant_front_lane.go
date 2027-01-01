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

// FrontLaneClaim is who took one of the owner's messages to a conversation, or one of the requests in it (#52083): Part
// counts those, and 0 is the conversation's own where it has one. Said is kept of what the conversation itself did not get,
// and of a message that was split. Answer is an answered one's. ToldBy is the message that told the conversation of it, or
// that it got in place of one a lead gave back.
type FrontLaneClaim struct {
	Conversation string
	ClientMsgID  string
	Part         int
	Claim        string
	Said         string
	Answer       string
	Lead         string
	ToldBy       string
	At           time.Time
}

const frontLaneColumns = `conversation, client_msg_id, part, claim, said, answer, lead, told_by, at`

func scanFrontLane(row pgx.CollectableRow) (FrontLaneClaim, error) {
	var c FrontLaneClaim
	err := row.Scan(&c.Conversation, &c.ClientMsgID, &c.Part, &c.Claim, &c.Said, &c.Answer, &c.Lead, &c.ToldBy, &c.At)
	return c, err
}

func (d *DB) frontLaneRows(ctx context.Context, sql string, args ...any) ([]FrontLaneClaim, error) {
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanFrontLane)
}

// FrontLaneClaims are the claims on message id of conversation, one for each of its parts; none when nobody took it yet.
func (d *DB) FrontLaneClaims(ctx context.Context, conversation, id string) ([]FrontLaneClaim, error) {
	return d.frontLaneRows(ctx, `SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND client_msg_id=$2 ORDER BY part`, conversation, id)
}

// ClaimFrontLane takes one message with the claims on its parts, all or none, unless it is taken. It answers the claims
// that stand.
func (d *DB) ClaimFrontLane(ctx context.Context, parts ...FrontLaneClaim) ([]FrontLaneClaim, error) {
	for i, c := range parts {
		if c.Conversation == "" || c.ClientMsgID == "" || c.Claim == "" || c.At.IsZero() {
			return nil, errors.New("front lane claim: conversation, message, claim and time are required")
		}
		if (c.Claim == FrontLaneLead) != (c.Lead != "") {
			return nil, errors.New("front lane claim: a lead's claim, and no other, names its lead")
		}
		if c.Part != i || c.Conversation != parts[0].Conversation || c.ClientMsgID != parts[0].ClientMsgID {
			return nil, errors.New("front lane claim: these are not the parts of one message")
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("front lane claim: no claim")
	}
	first, taken := parts[0], false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		for i, c := range parts {
			tag, err := tx.Exec(ctx, `INSERT INTO assistant_front_lane_claims (`+frontLaneColumns+`)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (conversation, client_msg_id, part) DO NOTHING`,
				c.Conversation, c.ClientMsgID, c.Part, c.Claim, c.Said, c.Answer, c.Lead, c.ToldBy, c.At)
			if err != nil {
				return err
			}
			if taken = tag.RowsAffected() == 0; taken && i == 0 {
				return nil // the first part has the message: nobody writes the others without it
			}
			if taken {
				return errors.New("front lane claim: a part has a claim and the message has none")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if taken {
		stands, err := d.FrontLaneClaims(ctx, first.Conversation, first.ClientMsgID)
		if err == nil && len(stands) == 0 {
			err = errors.New("front lane claim: the claim that stood is gone")
		}
		return stands, err
	}
	// Housekeeping: the claim stands whether or not the old ones go now.
	_, _ = d.pool.Exec(ctx, `DELETE FROM assistant_front_lane_claims WHERE conversation=$1 AND at < $2`, first.Conversation, first.At.Add(-frontLaneKeep))
	return parts, nil
}

// ReturnFrontLane gives a part of message id, which was handed to a lead, back to its conversation as the message by.
// false: it is not with a lead, and went to the conversation as another message than by, which went in as far as anybody
// knows (FrontLaneNotTold).
func (d *DB) ReturnFrontLane(ctx context.Context, conversation, id string, part int, by string) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE assistant_front_lane_claims SET claim='main', lead='', said='', told_by=$4
		WHERE conversation=$1 AND client_msg_id=$2 AND part=$3 AND (claim='lead' OR claim='main' AND said='' AND told_by IN ('', $4))`, conversation, id, part, by)
	return tag.RowsAffected() > 0, err
}

// FrontLaneTaken are the latest messages since since that conversation did not get itself, at most most of them, oldest
// first.
func (d *DB) FrontLaneTaken(ctx context.Context, conversation string, since time.Time, most int) ([]FrontLaneClaim, error) {
	return d.frontLaneRows(ctx, `SELECT * FROM (SELECT `+frontLaneColumns+` FROM assistant_front_lane_claims
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND at >= $2 ORDER BY at DESC LIMIT $3) latest ORDER BY at, part`, conversation, since, most)
}

// TellFrontLane are the messages it did not get itself that conversation is told of with the owner's message by: those it was not
// told of yet, and on a retry of by the same ones again.
func (d *DB) TellFrontLane(ctx context.Context, conversation, by string) ([]FrontLaneClaim, error) {
	return d.frontLaneRows(ctx, `WITH told AS (UPDATE assistant_front_lane_claims SET told_by=$2
		WHERE conversation=$1 AND claim IN ('front', 'lead') AND told_by IN ('', $2) RETURNING `+frontLaneColumns+`) SELECT * FROM told ORDER BY at, part`, conversation, by)
}

// FrontLaneNotTold takes back what TellFrontLane and ReturnFrontLane noted for a message that did not go in.
func (d *DB) FrontLaneNotTold(ctx context.Context, conversation, by string) error {
	if by == "" {
		return nil
	}
	_, err := d.pool.Exec(ctx, `UPDATE assistant_front_lane_claims SET told_by='' WHERE conversation=$1 AND told_by=$2`, conversation, by)
	return err
}
