package materialalgo

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
)

// Limits of a day recording's coverage.
const (
	// MaxCoverageGaps is the most gaps a stored coverage keeps.
	MaxCoverageGaps = 500
	// MaxGapReasonBytes caps a gap reason's UTF-8 byte length.
	MaxGapReasonBytes = 32
)

// Coverage gap reasons (mirror recordingwire's closed set).
const (
	GapPaused      = "paused"
	GapInterrupted = "interrupted"
	GapStopped     = "stopped"
	GapPending     = "pending"
	GapLost        = "lost"
	GapErased      = "erased"
)

// The coverage shapes are the wire contract types, aliased here.
type (
	Coverage = matwire.Coverage
	Gap      = matwire.Gap
)

// finite reports whether f is a real number (not NaN or +/-Inf).
func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// Only known diagnostic categories reach persisted metadata. A newer watch can
// add a cause without breaking upload or recording arbitrary strings.
func watchSnapshot(in *matwire.DayWatch) *matwire.DayWatch {
	if in == nil {
		return nil
	}
	w := *in
	if w.Build != nil && *w.Build <= 0 {
		w.Build = nil
	}
	if w.Pending != nil && *w.Pending < 0 {
		w.Pending = nil
	}
	switch w.State {
	case "off", "recording", "paused", "interrupted", "stopped":
	default:
		w.State = "unknown"
	}
	switch w.TransferError {
	case "none", "stalled", "transfer", "message", "ackTimeout", "unconfirmed":
	default:
		w.TransferError = "unknown"
	}
	switch w.StopSource {
	case "user", "interrupted", "resumeFailed", "microphoneChanged", "audioReset", "lowBattery", "lowStorage", "writeFailed", "moduleOff":
	default:
		w.StopSource = "unknown"
	}
	return &w
}

// MendCoverage is c as the hub keeps it, mended rather than refused: to and the
// gaps clamped to 0 and above, a gap's ends put in order, empty gaps dropped,
// the rest sorted. Overlapping gaps are resolved by precedence: erased gaps
// (what the recap's withdrawal reads) always keep their exact spans; confirmed
// and other non-pending gaps (paused, interrupted, stopped, lost, or unknown
// reasons) take precedence over speculative pending gaps, subtracting and
// splitting any overlapping pending spans so only truly speculative sub-spans
// stay pending. Within the same precedence tier, overlapping or touching gaps
// of the same reason are merged and different-reason overlaps keep the gap that
// starts first. Past MaxCoverageGaps, joinGaps joins the closest non-erased
// same-reason neighbours first, then closest confirmed non-erased neighbours,
// and finally any remaining non-erased neighbours (keeping a confirmed reason
// over pending); erased gaps are never joined. Reasons are trimmed to
// MaxGapReasonBytes bytes, unknown ones kept. Only a number that is not finite
// is refused (JSON has none: Go callers).
func MendCoverage(c *Coverage) (*Coverage, error) {
	if c == nil {
		return nil, nil
	}
	if !finite(c.To) {
		return nil, badUpload("coverage.to must be a number")
	}
	out := &Coverage{To: max(0, c.To), Watch: watchSnapshot(c.Watch)}
	var erased, confirmed, pending []Gap
	for _, g := range c.Gaps {
		if !finite(g.From) || !finite(g.To) {
			return nil, badUpload("coverage gaps must be numbers")
		}
		g.From, g.To = max(0, g.From), max(0, g.To)
		if g.To < g.From {
			g.From, g.To = g.To, g.From
		}
		if g.To == g.From {
			continue
		}
		g.Reason = livealgo.CutBytes(strings.TrimSpace(strings.ToValidUTF8(g.Reason, "")), MaxGapReasonBytes)
		switch g.Reason {
		case GapErased:
			erased = append(erased, g)
		case GapPending:
			pending = append(pending, g)
		default:
			confirmed = append(confirmed, g)
		}
	}
	erased = resolveGapTier(erased)
	confirmed = subtractGaps(resolveGapTier(confirmed), erased)
	occupied := mergeSortedGaps(erased, confirmed)
	pending = subtractGaps(resolveGapTier(pending), occupied)
	out.Gaps = mergeSortedGaps(occupied, pending)
	out.Gaps = joinGaps(out.Gaps, func(a, b Gap) bool { return a.Reason == b.Reason && a.Reason != GapErased })
	// Only a phone gone wrong alternates reasons this often: join closest
	// confirmed pairs before mixing speculative pending with confirmed gaps,
	// keeping erased spans exact so what the hub keeps stays bounded.
	out.Gaps = joinGaps(out.Gaps, func(a, b Gap) bool {
		return a.Reason != GapErased && b.Reason != GapErased && a.Reason != GapPending && b.Reason != GapPending
	})
	out.Gaps = joinGaps(out.Gaps, func(a, b Gap) bool { return a.Reason != GapErased && b.Reason != GapErased })
	return out, nil
}

// resolveGapTier merges overlapping or touching gaps of the same reason and
// trims different-reason overlaps first-start-wins within one precedence tier.
func resolveGapTier(gaps []Gap) []Gap {
	if len(gaps) == 0 {
		return nil
	}
	sort.SliceStable(gaps, func(i, j int) bool {
		if gaps[i].From != gaps[j].From {
			return gaps[i].From < gaps[j].From
		}
		return gaps[i].To < gaps[j].To
	})
	out := make([]Gap, 0, len(gaps))
	for _, g := range gaps {
		if n := len(out); n > 0 {
			last := &out[n-1]
			switch {
			case g.Reason == last.Reason && g.From <= last.To:
				last.To = max(last.To, g.To)
				continue
			case g.From < last.To:
				if g.From = last.To; g.To <= g.From {
					continue // all of it inside the one before
				}
			}
		}
		out = append(out, g)
	}
	return out
}

// subtractGaps returns the sub-intervals of base (sorted, non-overlapping) not
// covered by mask (sorted, non-overlapping).
func subtractGaps(base, mask []Gap) []Gap {
	if len(base) == 0 || len(mask) == 0 {
		return base
	}
	out := make([]Gap, 0, len(base))
	j := 0
	for _, g := range base {
		cur := g.From
		for j < len(mask) && mask[j].To <= cur {
			j++
		}
		for k := j; k < len(mask) && mask[k].From < g.To; k++ {
			if mask[k].From > cur {
				out = append(out, Gap{From: cur, To: mask[k].From, Reason: g.Reason})
			}
			if mask[k].To > cur {
				cur = mask[k].To
			}
			if cur >= g.To {
				break
			}
		}
		if cur < g.To {
			out = append(out, Gap{From: cur, To: g.To, Reason: g.Reason})
		}
	}
	return out
}

// mergeSortedGaps merges two sorted, mutually non-overlapping gap slices in
// chronological order.
func mergeSortedGaps(a, b []Gap) []Gap {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]Gap, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].From <= b[j].From {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	out = append(out, a[i:]...)
	out = append(out, b[j:]...)
	return out
}

// joinGaps joins the closest neighbours among gaps (sorted, apart) that may be
// joined, keeping a confirmed reason over speculative pending (otherwise the
// first one's reason), until at most MaxCoverageGaps are left or no pair may be.
func joinGaps(gaps []Gap, may func(a, b Gap) bool) []Gap {
	extra := len(gaps) - MaxCoverageGaps
	if extra <= 0 {
		return gaps
	}
	var pairs []int // i: gaps[i] and gaps[i+1]
	for i := range len(gaps) - 1 {
		if may(gaps[i], gaps[i+1]) {
			pairs = append(pairs, i)
		}
	}
	// Whether a pair may be joined is the same once its neighbours are: the closest extra pairs, in one pass.
	dist := func(i int) float64 { return gaps[i+1].From - gaps[i].To }
	slices.SortStableFunc(pairs, func(a, b int) int { return cmp.Compare(dist(a), dist(b)) })
	join := make([]bool, len(gaps))
	for _, i := range pairs[:min(extra, len(pairs))] {
		join[i] = true
	}
	out := make([]Gap, 1, len(gaps)-min(extra, len(pairs)))
	out[0] = gaps[0]
	for i, g := range gaps[1:] {
		if join[i] {
			last := &out[len(out)-1]
			if last.Reason == GapPending && g.Reason != GapPending {
				last.Reason = g.Reason
			}
			last.To = g.To
			continue
		}
		out = append(out, g)
	}
	return out
}
