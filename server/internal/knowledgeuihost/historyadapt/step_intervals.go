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
	out.Dropped = slices.Clone(ps.Dropped)
	out.Have = slices.Clone(ps.Have)
	return &out
}

func anchorIndex(ps *history.PositionState, pos int64) (int, bool) {
	return slices.BinarySearchFunc(ps.Anchors, pos, func(a history.PositionAnchor, p int64) int { return cmp.Compare(a.Pos, p) })
}

// A full page can extend the windows just like search. Owner hits have
// priority at a shared position, even after an excluded mention.
func mergeAnchor(ps *history.PositionState, hit history.PositionAnchor) {
	i, found := anchorIndex(ps, hit.Pos)
	if !found {
		ps.Anchors = slices.Insert(ps.Anchors, i, hit)
	} else {
		a := &ps.Anchors[i]
		if a.At.IsZero() {
			a.At = hit.At
		}
		a.Mine = a.Mine || hit.Mine
		a.MentionChecked = !a.Mine && (a.MentionChecked || hit.MentionChecked)
	}
}

func windowAt(chat stepChat, pos int64) (mine, mention bool) {
	for _, a := range chat.Positions.Anchors {
		lo, hi, ok := anchorBounds(chat, a)
		if !ok || pos < lo || pos > hi {
			continue
		}
		mine = mine || a.Mine && chat.Plan.Mine
		mention = mention || !a.Mine && a.MentionChecked && chat.Plan.Mentions
	}
	return
}

func allowsPosition(chat stepChat, dir string, pos int64) bool {
	if pos < 0 || pos == math.MaxInt64 || chat.Positions == nil {
		return false
	}
	for _, a := range chat.Positions.Anchors {
		lo, hi, ok := anchorBounds(chat, a)
		if ok && (lo <= pos && pos <= hi || dir == "before" && pos == hi+1 || dir == "after" && pos == lo-1) {
			return true
		}
	}
	return false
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
		return last < center && hi < center && (v.End || first <= lo || empty && v.Edge != nil && *v.Edge <= lo)
	case "after":
		return center < first && center < lo && (v.End || hi <= last || empty && v.Edge != nil && hi <= *v.Edge)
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
	live := make(map[int64]int, len(v.Messages))
	first, last := int64(math.MaxInt64), int64(-1)
	for i, m := range v.Messages {
		if m.Position == nil || *m.Position < 0 {
			return nil, false
		}
		pos := *m.Position
		if _, duplicate := live[pos]; duplicate {
			return nil, false
		}
		first, last = min(first, pos), max(last, pos)
		live[pos] = i
	}
	if !p.provesRange(first, last, lo, hi) {
		return nil, false
	}

	ps := copyPositions(chat.Positions)
	for _, m := range v.Messages {
		mine := chat.Plan.Mine && m.Mine
		mention := chat.Plan.Mentions && m.Mention
		if (!mine && !mention) || m.At.Before(chat.Cutoff) {
			continue
		}
		mergeAnchor(ps, history.PositionAnchor{Pos: *m.Position, At: m.At, Mine: mine, MentionChecked: !mine && mention})
	}

	// Verify the entire page before testing its coverage or classifying
	// any neighbor. A dropped center retires the hit without opening a window.
	checked, droppedCenter := false, false
	kept := ps.Anchors[:0]
	for _, a := range ps.Anchors {
		if a.Mine || !chat.Plan.Mentions || a.At.Before(chat.Cutoff) {
			kept = append(kept, a)
			continue
		}
		if i, found := live[a.Pos]; found {
			// A reaction can keep a row that has no eligible mention.
			// Neither it nor an excluded sender can open mention context.
			if !v.Messages[i].Mention && (p.chat.reacted(p.body[i]) || p.chat.rules.Excluded(p.body[i])) {
				ps.Dropped = append(ps.Dropped, a.Pos)
				droppedCenter = droppedCenter || lo == hi && lo == a.Pos
				continue
			}
		} else if !a.MentionChecked {
			certified := v.Direction == "around" && v.ProvenLo != nil && *v.ProvenLo <= a.Pos && a.Pos <= *v.ProvenHi
			if certified || first < a.Pos && a.Pos < last {
				a.MentionChecked = true
				checked = true
			}
		}
		kept = append(kept, a)
	}
	ps.Anchors = kept
	if len(ps.Dropped) > len(chat.Positions.Dropped) {
		slices.Sort(ps.Dropped)
		ps.Dropped = slices.Compact(ps.Dropped)
	}
	chat.Positions = ps
	if !withinWindows(chat, interval) {
		// Checking the excluded center is progress. It credits no range.
		return ps, droppedCenter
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
	width := 0
	if a.Mine && chat.Plan.Mine {
		width = max(0, chat.Plan.Context)
	} else if !a.Mine && chat.Plan.Mentions && a.MentionChecked {
		width = max(0, chat.Plan.MentionContext)
	}
	if a.At.Before(chat.Cutoff) || a.Pos < 0 || a.Pos >= math.MaxInt64-int64(width) {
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
	if ps == nil {
		return true
	}
	if len(ps.Fallback) != 0 || ps.Year != 0 {
		return false
	}
	for _, a := range ps.Anchors {
		if a.At.Before(chat.Cutoff) {
			continue
		}
		if !a.Mine && chat.Plan.Mentions && chat.Plan.MentionContext > 0 && !a.MentionChecked {
			return false
		}
		lo, hi, ok := anchorBounds(chat, a)
		if !ok || !containsRange(ps.Have, lo, hi) {
			return false
		}
	}
	return true
}

func (c *boundChat) complete() bool {
	target := c.source.view.ApprovedAt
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
		if !end.Before(target) {
			return true
		}
	}
	return false
}
