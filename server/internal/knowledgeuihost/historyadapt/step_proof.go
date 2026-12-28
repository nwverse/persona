package historyadapt

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A receipt exists only for the outstanding response. Body, cursor and
// checkpoint never cross the process boundary.
type issuedPage struct {
	fill       string
	chat       *boundChat
	view       stepPage
	body       []history.SourceMessage
	older      string
	positional bool
	search     *searchWindow
	hits       []history.PositionAnchor
}

type searchWindow struct {
	since, until time.Time
	local        bool
	next, cursor string
}

type boundChat struct {
	source   *boundSource
	read     history.KBHistoryRead
	id       string
	previous history.HistoryState
	view     stepChat
	rules    history.KBHistoryAnchors
	search   *searchWindow
	searched [][2]time.Time
}

func (c *boundChat) checkpoint() assistantwire.KBHistoryCommit {
	next := c.previous
	next.Source, next.SourceID, next.Connector = cmp.Or(c.read.Chat.Source, c.read.Source), history.HistoryChatID(c.read.Chat.ID), c.read.Source
	plan := c.view.Plan
	next.Plan = &plan
	next.Mode = history.HistoryAnchorMode
	if plan.Whole {
		next.Mode = history.HistoryFull
	}
	next.State = history.HistoryRunning
	return assistantwire.KBHistoryCommit{Read: c.read, Previous: c.previous, Next: next}
}

func (p *issuedPage) prove(op stepResponse) (assistantwire.KBHistoryCommit, error) {
	c := p.chat
	page := c.checkpoint()
	v := p.view
	if op.Page == "" || op.Page != v.Ref || v.Stop || v.RetryAfterMS > 0 || v.Stuck || v.Unreadable || v.Retry {
		return page, errStep
	}
	page.Next.Retries, page.Next.RetryLast, page.Next.Stalls, page.Next.ZeroYieldRetries = 0, 0, 0, 0
	page.Next.RetryAt = time.Time{}
	groups := [][]string{op.Keep, op.Context, op.Buffer, op.Drop}
	if p.search != nil {
		if op.Cover != nil || op.Finish || op.Keep != nil || op.Context != nil || op.Buffer != nil || op.Drop != nil {
			return page, errStep
		}
		ps := copyPositions(c.view.Positions)
		for _, a := range p.hits {
			i, ok := slices.BinarySearchFunc(ps.Anchors, a.Pos, func(b history.PositionAnchor, v int64) int { return cmp.Compare(b.Pos, v) })
			if !ok {
				ps.Anchors = slices.Insert(ps.Anchors, i, a)
			} else {
				ps.Anchors[i].Mine = ps.Anchors[i].Mine || a.Mine
				ps.Anchors[i].MentionChecked = ps.Anchors[i].MentionChecked || a.MentionChecked
			}
		}
		page.Next.Positions = ps
		return page, nil
	}
	class := make(map[string]int)
	for group, refs := range groups {
		for _, ref := range refs {
			if ref == "" || class[ref] != 0 {
				return page, errStep
			}
			class[ref] = group + 1
		}
	}
	if len(class) != len(v.Messages)+len(c.view.Ring) {
		return page, errStep
	}
	terminal := !v.More || len(v.Messages) > 0 && v.Messages[0].At.Before(c.view.Cutoff)
	if p.positional {
		if len(c.view.Ring) > 0 || op.Cover == nil || len(op.Buffer) != 0 {
			return page, errStep
		}
		ps, ok := p.covered(*op.Cover)
		if !ok || op.Finish && (!c.complete() || !allCovered(c.view, ps)) {
			return page, errStep
		}
		page.Next.Positions = ps
		if op.Finish {
			ps.WindowsDone = true
		}
	} else {
		if v.Deferred || op.Cover != nil || op.Finish != terminal || !terminal && (p.older == "" || p.older == c.previous.Cursor) {
			return page, errStep
		}
		page.Next.Cursor = p.older
	}
	if op.Finish {
		page.Next.State = history.HistoryDone
	}
	for _, row := range v.Messages {
		if !p.positional || row.Position != nil && !slices.ContainsFunc(c.view.Positions.Have, func(span [2]int64) bool { return *row.Position >= span[0] && *row.Position <= span[1] }) {
			page.Next.Read++
		}
	}
	rows := slices.Clone(v.Messages)
	body := slices.Clone(p.body)
	for i := len(c.view.Ring) - 1; i >= 0; i-- {
		rows = append(rows, c.view.Ring[i])
		body = append(body, c.previous.Filter.Ring[i])
	}
	plan := c.view.Plan
	var filter history.AnchorFilterState
	if c.previous.Filter != nil {
		filter = *c.previous.Filter
		filter.Ring = nil
		filter.Older = max(0, c.view.Older-len(v.Messages))
		filter.OlderMention = max(0, c.view.OlderMention-len(v.Messages))
	}
	type messageKey struct {
		id, position string
		at           time.Time
	}
	key := func(m history.SourceMessage) messageKey { return messageKey{m.ID, m.Position, m.At} }
	mine, mention := map[messageKey]bool{}, map[messageKey]bool{}
	for i, m := range rows {
		group := class[m.Ref]
		delete(class, m.Ref)
		if group == 0 {
			return page, errStep
		}
		direct := plan.Whole || plan.Mine && m.Mine || plan.Mentions && m.Mention
		nearMine, nearMention := false, false
		unresolved := false
		if p.positional {
			if m.Position == nil {
				return page, errStep
			}
			verified := c.view
			verified.Positions = page.Next.Positions
			nearMine, nearMention = windowAt(verified, *m.Position)
			direct = direct && (nearMine || nearMention)
		} else if !plan.Whole {
			// Membership is a bound on distance to an actual hit, including
			// the unconsumed side of a hit on the previous page.
			distance := len(v.Messages) - i
			nearMine = distance > 0 && distance <= c.view.Older
			nearMention = distance > 0 && distance <= c.view.OlderMention
			width := max(plan.Context, plan.MentionContext)
			unresolved = !terminal && i < width
			for j := max(0, i-width); j < min(len(rows), i+width+1); j++ {
				a := rows[j]
				if a.At.Before(c.view.Cutoff) {
					continue
				}
				d := max(i-j, j-i)
				nearMine = nearMine || plan.Mine && a.Mine && d <= plan.Context
				nearMention = nearMention || plan.Mentions && a.Mention && d <= plan.MentionContext
			}
			if plan.Mine && m.Mine {
				filter.Older = max(filter.Older, plan.Context-i)
			}
			if plan.Mentions && m.Mention {
				filter.OlderMention = max(filter.OlderMention, plan.MentionContext-i)
			}
		}
		if m.At.Before(c.view.Cutoff) {
			direct, nearMine, nearMention, unresolved = false, false, false, false
		}
		switch group {
		case 1, 2:
			if (group == 1) != direct || !direct && !nearMine && !nearMention {
				return page, errStep
			}
			page.Messages = append(page.Messages, body[i])
			k := key(body[i])
			mine[k], mention[k] = nearMine, nearMention
		case 3:
			if !unresolved || direct || nearMine || nearMention {
				return page, errStep
			}
			filter.Ring = append(filter.Ring, body[i])
		case 4:
			if direct || nearMine || nearMention || unresolved {
				return page, errStep
			}
		}
	}
	if len(class) != 0 {
		return page, errStep
	}
	page.Window.NearMine = func(m history.SourceMessage) bool { return mine[key(m)] }
	page.Window.NearMention = func(m history.SourceMessage) bool { return mention[key(m)] }
	if !p.positional && !plan.Whole {
		slices.Reverse(filter.Ring)
		filter.Read += len(v.Messages)
		filter.Kept += len(page.Messages)
		filter.Dropped += len(op.Drop)
		page.Next.Filter = &filter
	}
	return page, nil
}
