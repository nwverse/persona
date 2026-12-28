package historyadapt

import (
	"context"
	"crypto/rand"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/history"
)

func number(s string) *int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return nil
	}
	return &n
}

func (c *boundChat) reacted(m history.SourceMessage) bool {
	return c.view.Plan.Mine && slices.ContainsFunc(m.Reactions, func(r history.SourceReaction) bool {
		return r.Mine && strings.TrimSpace(r.Key) != ""
	})
}

func (c *boundChat) message(m history.SourceMessage) stepMessage {
	return stepMessage{Ref: rand.Text(), Position: number(m.Position), At: m.At.UTC(), Mine: m.Mine, Mention: c.rules.Mention(m), Reacted: c.reacted(m)}
}

func (c *boundChat) query(op stepResponse) (history.HistoryQuery, error) {
	q := history.HistoryQuery{Chat: c.read.Chat.ID, Limit: op.Limit}
	if op.Position == nil {
		if op.Direction != "" || op.Before != c.view.Before {
			return q, errStep
		}
		q.Before = c.previous.Cursor
	} else {
		if op.Before != "" || len(c.view.Ring) > 0 || !allowsPosition(c.view, op.Direction, *op.Position) {
			return q, errStep
		}
		position := strconv.FormatInt(*op.Position, 10)
		switch op.Direction {
		case "before":
			q.Before = position
		case "after":
			q.After = position
		case "around":
			q.Around = position
		default:
			return q, errStep
		}
	}
	return q, q.Check()
}

func (p *issuedPage) pace(pace *history.Pace) {
	if pace == nil {
		return
	}
	p.view.Stop = pace.Stop
	p.view.RetryAfterMS = pace.RetryAfterMS
	p.view.Stuck = true
}

func (r *stepRound) read(ctx context.Context, c *boundChat, op stepResponse) (*issuedPage, error) {
	if r.pending != nil || op.Limit < 0 || op.Limit > c.source.view.Limit || c.previous.Finished() || slices.Contains(c.source.view.Settings.DeferChats, c.view.Ref) {
		return nil, errStep
	}
	p := &issuedPage{chat: c, view: stepPage{Ref: rand.Text(), Op: op.Op, Chat: op.Chat}}
	src := c.read.Source
	v := &p.view

	q, err := c.query(op)
	if err != nil {
		return nil, err
	}
	if op.Position != nil {
		v.Direction, v.Position = op.Direction, new(*op.Position)
	}
	if err := r.beforeRead(c.source); err != nil {
		return nil, err
	}
	out, err := r.host.HistoryPage(ctx, src, q)
	if err != nil {
		return nil, err
	}
	p.body, p.older, p.newer, p.fill = out.Messages, out.Older, out.Newer, out.Fill
	v.More, v.Unreadable, v.LocalOnly = out.More, out.Unreadable, out.LocalOnly
	v.Deferred, v.Retry, v.Remaining = out.Deferred, out.Retry, out.Remaining
	switch out.DeferredReason {
	case "history_around_incomplete", "history_cursor_unknown", "local_gap", "excluded", "unavailable":
		v.Reason = out.DeferredReason
	}
	if q.Around != "" {
		v.ProvenLo, v.ProvenHi = out.ProvenLo, out.ProvenHi
	}
	if v.Position == nil {
		v.More = !out.AtStart()
		v.Stuck = v.More && (p.older == "" || p.older == q.Before)
		if v.More && !v.Stuck {
			v.Next = rand.Text()
		}
	}
	p.pace(out.Pace)
	for i, m := range out.Messages {
		if m.At.IsZero() || i > 0 && m.At.Before(out.Messages[i-1].At) {
			return nil, errStep
		}
		v.Messages = append(v.Messages, c.message(m))
	}
	if err := r.authorized(ctx, c); err != nil {
		return nil, err
	}
	if err := c.source.checkGeneration(); err != nil {
		return nil, err
	}
	return p, nil
}
