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

// A positional page is continuous between surviving rows. A directional
// cursor also proves the gap next to it, but that gap cannot verify a mention.
func (p *issuedPage) provesRange(first, last, lo, hi int64) bool {
	v := p.view
	center := *v.Position
	empty := len(v.Messages) == 0
	if v.Deferred && !(empty && v.Direction == "around" && v.Reason == "history_around_incomplete") {
		return false
	}
	switch v.Direction {
	case "before":
		if last >= center || hi >= center {
			return false
		}
		if !empty {
			return !v.More || first <= lo
		}
		if p.older == "" {
			return true
		}
		edge := number(p.older)
		return v.More && edge != nil && *edge <= lo
	case "after":
		if first <= center || lo <= center {
			return false
		}
		if p.newer == "" {
			return true
		}
		if !empty {
			return hi <= last
		}
		edge := number(p.newer)
		return edge != nil && hi <= *edge
	case "around":
		// An empty certified deletion is the only committable deferred page.
		if empty && !v.Deferred {
			return false
		}
		if v.ProvenLo == nil && v.ProvenHi == nil {
			return first <= lo && hi <= last
		}
		if v.ProvenLo == nil || v.ProvenHi == nil || *v.ProvenLo < 0 || *v.ProvenLo > center || *v.ProvenHi < center {
			return false
		}
		ranges := [][2]int64{{*v.ProvenLo, *v.ProvenHi}}
		if !empty {
			ranges = append(ranges, [2]int64{first, last})
		}
		return containsRange(mergeRanges(ranges), lo, hi)
	}
	return false
}

func (p *issuedPage) covered(interval [2]int64) (*history.PositionState, bool) {
	v, chat := p.view, p.chat.view
	lo, hi := interval[0], interval[1]
	if v.Position == nil || lo < 0 || hi < lo || hi == math.MaxInt64 || chat.Positions == nil {
		return nil, false
	}
	live := make(map[int64]stepMessage, len(v.Messages))
	first, last := int64(math.MaxInt64), int64(-1)
	for _, m := range v.Messages {
		if m.Position == nil || *m.Position < 0 {
			return nil, false
		}
		pos := *m.Position
		if _, duplicate := live[pos]; duplicate {
			return nil, false
		}
		first, last = min(first, pos), max(last, pos)
		live[pos] = m
	}
	if !p.provesRange(first, last, lo, hi) {
		return nil, false
	}

	ps := copyPositions(chat.Positions)
	checked := false
	for i, a := range ps.Anchors {
		if a.Mine || a.MentionChecked || !chat.Plan.Mentions || a.At.Before(chat.Cutoff) {
			continue
		}
		if m, found := live[a.Pos]; found {
			// A surviving row always has to pass the original mention rules.
			if !m.Mention || !m.At.Equal(a.At) {
				continue
			}
		} else {
			certified := v.Direction == "around" && v.ProvenLo != nil && *v.ProvenLo <= a.Pos && a.Pos <= *v.ProvenHi
			if !certified && !(first < a.Pos && a.Pos < last) {
				continue
			}
		}
		ps.Anchors[i].MentionChecked = true
		checked = true
	}
	chat.Positions = ps
	if !withinWindows(chat, interval) {
		return nil, false
	}
	if v.Deferred && !checked && containsRange(ps.Have, lo, hi) {
		return nil, false
	}
	ps.Have = mergeRanges(append(ps.Have, interval))
	return ps, true
}

func containsRange(ranges [][2]int64, lo, hi int64) bool {
	return slices.ContainsFunc(ranges, func(piece [2]int64) bool { return piece[0] <= lo && piece[1] >= hi })
}

func mergeRanges(ranges [][2]int64) [][2]int64 {
	slices.SortFunc(ranges, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	merged := ranges[:0]
	for _, piece := range ranges {
		if len(merged) > 0 && merged[len(merged)-1][1] >= piece[0]-1 {
			last := &merged[len(merged)-1]
			last[1] = max(last[1], piece[1])
		} else {
			merged = append(merged, piece)
		}
	}
	return merged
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
		if !ok || !containsRange(ps.Have, lo, hi) {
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
