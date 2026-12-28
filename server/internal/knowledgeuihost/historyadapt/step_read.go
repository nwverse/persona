package historyadapt

import (
	"cmp"
	"context"
	"crypto/rand"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func number(s string) *int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return nil
	}
	return &n
}

func (c *boundChat) message(m history.SourceMessage) stepMessage {
	return stepMessage{Ref: rand.Text(), Position: number(m.Position), At: m.At.UTC(), Mine: m.Mine, Mention: c.rules.Mention(m)}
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

func (c *boundChat) searchQuery(op stepResponse, now time.Time) (history.HistoryAnchorsQuery, error) {
	q := history.HistoryAnchorsQuery{Chat: c.read.Chat.ID, Since: op.Since, Until: op.Until, Limit: op.Limit}
	if !c.source.view.Anchors || op.Local && !c.source.view.Local || !c.view.Plan.Personal || op.Since.Before(c.view.Cutoff) || op.Until.After(now) || !op.Since.Before(op.Until) {
		return q, errStep
	}
	if op.Local {
		q.Fill = "local"
	}
	w := c.search
	if op.Before != "" {
		if w == nil || w.next != op.Before || w.local != op.Local || !w.since.Equal(op.Since) || !w.until.Equal(op.Until) {
			return q, errStep
		}
		q.Cursor = w.cursor
	} else if w != nil && w.next != "" && w.local == op.Local && w.since.Equal(op.Since) && w.until.Equal(op.Until) {
		return q, errStep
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

func (r *stepRound) read(ctx context.Context, c *boundChat, op stepResponse, now time.Time) (*issuedPage, error) {
	if r.pending != nil || op.Limit < 0 || op.Limit > c.source.view.Limit || c.previous.Finished() || slices.Contains(c.source.view.Settings.DeferChats, c.view.Ref) {
		return nil, errStep
	}
	p := &issuedPage{chat: c, view: stepPage{Ref: rand.Text(), Op: op.Op, Chat: op.Chat}}
	src := c.read.Source
	v := &p.view
	switch op.Op {
	case "read":
		q, err := c.query(op)
		if err != nil {
			return nil, err
		}
		out, err := r.host.HistoryPage(ctx, src, q)
		if err != nil {
			return nil, err
		}
		p.positional = op.Position != nil
		p.body, p.older, p.fill = out.Messages, out.Older, out.Fill
		v.More, v.Unreadable, v.LocalOnly = out.More, out.Unreadable, out.LocalOnly
		v.Deferred, v.Retry, v.Remaining = out.Deferred, out.Retry, out.Remaining
		switch out.DeferredReason {
		case "history_around_incomplete", "history_cursor_unknown", "local_gap", "excluded", "unavailable":
			v.Reason = out.DeferredReason
		}
		if out.Deferred && v.Reason == "history_around_incomplete" && len(out.Messages) == 0 {
			v.ProvenLo, v.ProvenHi = out.ProvenLo, out.ProvenHi
		}
		if !p.positional {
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
	case "anchors":
		q, err := c.searchQuery(op, now)
		if err != nil {
			return nil, err
		}
		out, err := r.host.HistoryAnchors(ctx, src, q)
		if err != nil {
			return nil, err
		}
		v.More, v.LocalOnly = out.More, op.Local
		if out.MonotonicOrder == "asc" || out.MonotonicOrder == "desc" {
			v.Order = out.MonotonicOrder
		}
		v.Stuck = out.More && (out.Next == "" || out.Next == q.Cursor)
		if out.More && !v.Stuck {
			v.Next = rand.Text()
		}
		p.search = &searchWindow{q.Since, q.Until, op.Local, v.Next, out.Next}
		p.pace(out.Pace)
		for _, a := range out.Anchors {
			pos := number(a.Position)
			if pos == nil || a.Chat != q.Chat || cmp.Or(a.Source, src) != cmp.Or(c.read.Chat.Source, src) || a.At.Before(q.Since) || a.At.After(q.Until) {
				return nil, errStep
			}
			mine := a.Mine && c.view.Plan.Mine
			mention := a.Mention && c.view.Plan.Mentions
			if m := a.Message; m != nil {
				if m.Position != "" && m.Position != a.Position || !m.At.IsZero() && !m.At.Equal(a.At) {
					return nil, errStep
				}
				mention = mention && !c.rules.Excluded(*m)
			}
			if !mine && !mention {
				continue
			}
			p.hits = append(p.hits, history.PositionAnchor{Pos: *pos, At: a.At.UTC(), Mine: mine, MentionChecked: mention && a.Message != nil})
			v.Messages = append(v.Messages, stepMessage{Ref: rand.Text(), At: a.At.UTC(), Position: pos, Mine: mine, Mention: mention})
		}
	default:
		return nil, errStep
	}
	if err := r.authorized(ctx, c); err != nil {
		return nil, err
	}
	return p, nil
}
