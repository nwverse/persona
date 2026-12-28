package historyadapt

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func copyPositions(ps *history.PositionState) *history.PositionState {
	if ps == nil {
		return &history.PositionState{}
	}
	out := *ps
	out.Anchors = slices.Clone(ps.Anchors)
	out.Have = slices.Clone(ps.Have)
	return &out
}

func windowAt(chat stepChat, pos int64) (mine, mention bool) {
	if pos < 0 || chat.Positions == nil {
		return
	}
	for _, a := range chat.Positions.Anchors {
		if a.Pos < 0 || a.At.Before(chat.Cutoff) {
			continue
		}
		d := max(pos-a.Pos, a.Pos-pos)
		mine = mine || chat.Plan.Mine && a.Mine && d <= int64(chat.Plan.Context)
		mention = mention || chat.Plan.Mentions && a.MentionChecked && d <= int64(chat.Plan.MentionContext)
	}
	return
}

func allowsPosition(chat stepChat, dir string, pos int64) bool {
	if pos < 0 || pos == math.MaxInt64 || chat.Positions == nil {
		return false
	}
	mine, mention := windowAt(chat, pos)
	if mine || mention {
		return true
	}
	if dir == "before" {
		mine, mention = windowAt(chat, pos-1)
	}
	if dir == "after" {
		mine, mention = windowAt(chat, pos+1)
	}
	if mine || mention {
		return true
	}
	// A sender-less search hit can authorize verification of the hit itself.
	return dir == "around" && chat.Plan.Mentions && slices.ContainsFunc(chat.Positions.Anchors, func(a history.PositionAnchor) bool { return !a.Mine && a.Pos == pos && !a.At.Before(chat.Cutoff) })
}

func (p *issuedPage) covered(interval [2]int64) (*history.PositionState, bool) {
	v, chat := p.view, p.chat.view
	lo, hi := interval[0], interval[1]
	if lo < 0 || hi < lo || hi == math.MaxInt64 || chat.Positions == nil {
		return nil, false
	}
	ps := copyPositions(chat.Positions)
	if v.Deferred {
		if v.Reason != "history_around_incomplete" || len(v.Messages) != 0 || v.ProvenLo == nil || v.ProvenHi == nil || *v.ProvenLo > lo || *v.ProvenHi < hi {
			return nil, false
		}
	} else {
		if hi-lo >= int64(len(v.Messages)) {
			return nil, false
		}
		have := make(map[int64]bool)
		for _, m := range v.Messages {
			if m.Position == nil || have[*m.Position] {
				return nil, false
			}
			have[*m.Position] = true
			// A search hit without a sender proves only the hit position. Its
			// actual row must pass the mention rules before it can open a window.
			if m.Mention && !m.At.Before(chat.Cutoff) {
				for j, a := range ps.Anchors {
					if a.Pos == *m.Position && !a.Mine && m.At.Equal(a.At) {
						ps.Anchors[j].MentionChecked = true
					}
				}
			}
		}
		for i := lo; i <= hi; i++ {
			if !have[i] {
				return nil, false
			}
		}
	}
	chat.Positions = ps
	if !withinWindows(chat, interval) {
		return nil, false
	}
	ps.Have = append(ps.Have, interval)
	slices.SortFunc(ps.Have, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	merged := ps.Have[:0]
	for _, piece := range ps.Have {
		if len(merged) > 0 && merged[len(merged)-1][1] >= piece[0]-1 {
			last := &merged[len(merged)-1]
			last[1] = max(last[1], piece[1])
		} else {
			merged = append(merged, piece)
		}
	}
	ps.Have = merged
	return ps, true
}

// Only observed, in-scope windows can be credited. Check intervals without
// walking potentially large ranges claimed by a connector.
func anchorBounds(chat stepChat, a history.PositionAnchor) (int64, int64, bool) {
	width := -1
	if a.Mine && chat.Plan.Mine {
		width = chat.Plan.Context
	}
	if a.MentionChecked && chat.Plan.Mentions {
		width = max(width, chat.Plan.MentionContext)
	}
	if width < 0 || a.At.Before(chat.Cutoff) || a.Pos < 0 || a.Pos >= math.MaxInt64-int64(width) {
		return 0, 0, false
	}
	return max(0, a.Pos-int64(width)), a.Pos + int64(width), true
}
func withinWindows(chat stepChat, interval [2]int64) bool {
	lo := interval[0]
	for _, a := range chat.Positions.Anchors {
		left, right, ok := anchorBounds(chat, a)
		if ok && left <= lo {
			lo = max(lo, right+1)
		}
	}
	return lo > interval[1]
}
func allCovered(chat stepChat, ps *history.PositionState) bool {
	if len(ps.Fallback) != 0 {
		return false
	}
	for _, a := range ps.Anchors {
		lo, hi, ok := anchorBounds(chat, a)
		if !ok || !slices.ContainsFunc(ps.Have, func(piece [2]int64) bool { return piece[0] <= lo && piece[1] >= hi }) {
			return false
		}
	}
	return true
}

func (c *boundChat) complete() bool {
	if c.source == nil {
		return false
	}
	end := c.view.Cutoff
	// Search intervals are inclusive. The old calendar periods meet at
	// adjacent whole seconds. Only a completed remote range proves coverage.
	for _, w := range c.source.view.Search {
		if w.Local || !w.Done || w.Partial || !w.Until.After(end) {
			continue
		}
		adjacent := !end.Equal(c.view.Cutoff) && end.Nanosecond() == 0 && w.Since.Sub(end) == time.Second
		if w.Since.After(end) && !adjacent {
			return false
		}
		end = w.Until
	}
	return !end.Before(c.source.start)
}
