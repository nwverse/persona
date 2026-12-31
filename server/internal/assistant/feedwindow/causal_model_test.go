package feedwindow

// Reference timeline model used by the rapid properties and the ChatTimelineU7 trace emitter.
// Production server code uses ResolveWrite, Retracts, FilterAfterClearFence and ClearFence in
// causal.go; this test-only model aligns its retraction and ordering steps with those paths.

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// InclusiveClearFloor maps the U7 wire clear_floor_seq, an exclusive lower bound, to the
// inclusive minimum kept effective causal sequence: clear_floor = clear_floor_seq + 1.
func InclusiveClearFloor(exclusive *int) int64 {
	if exclusive == nil || *exclusive < 0 {
		return 0
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if int64(*exclusive) >= maxInt64 {
		return maxInt64
	}
	return int64(*exclusive) + 1
}

// NextCausalSeq models strictly increasing server causal sequence allocation.
func NextCausalSeq(last int64, inclusiveFloor int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if last < 0 {
		last = 0
	}
	next := last + 1
	if last >= maxInt64-1 {
		next = maxInt64
	}
	if inclusiveFloor > next {
		next = inclusiveFloor
		if next > maxInt64 {
			next = maxInt64
		}
	}
	return next
}

// NextCausalSeqAfterExclusive models allocation after a wire clear floor.
func NextCausalSeqAfterExclusive(last int64, exclusive *int) int64 {
	return NextCausalSeq(last, InclusiveClearFloor(exclusive))
}

// Keeps reports whether a model card survives the inclusive clear floor.
func Keeps(c card, inclusiveFloor int64) bool {
	if inclusiveFloor <= 0 || c.CausalSeq <= 0 {
		return true
	}
	return c.CausalSeq >= inclusiveFloor
}

// card is one feed card in the causal ordering model.
type card struct {
	ID          string
	TurnID      string
	AfterItemID string
	CausalSeq   int64
	CausalEpoch int64
	At          time.Time
}

// item is one transcript item in the causal ordering model.
type item struct {
	ID        string
	Role      string
	Turn      int64
	CausalSeq int64
	At        time.Time
}

func cardOf(item assistantwire.FeedItem) card {
	return card{ID: item.ID, TurnID: string(item.TurnID), AfterItemID: string(item.AfterItemID),
		CausalSeq: item.CausalSeq, CausalEpoch: item.CausalEpoch, At: item.At}
}

// retracts keeps the model's retraction step identical to production Retracts.
func retracts(c card, removedItems, removedTurns map[string]bool) bool {
	return Retracts(assistantwire.FeedItem{ID: c.ID, TurnID: assistantwire.FeedTurnID(c.TurnID),
		AfterItemID: assistantwire.FeedAnchorItemID(c.AfterItemID), CausalSeq: c.CausalSeq, CausalEpoch: c.CausalEpoch, At: c.At}, removedItems, removedTurns)
}

func EffectiveItemSeq(item item) int64 {
	if item.CausalSeq > 0 {
		return item.CausalSeq
	}
	if item.Turn > 0 {
		return item.Turn
	}
	return 0
}

func AnchorSeq(card card, visible map[string]item) int64 {
	if card.AfterItemID == "" {
		return 0
	}
	it, ok := visible[card.AfterItemID]
	if !ok {
		return 0
	}
	return EffectiveItemSeq(it)
}

func MaxUserSeq(visible map[string]item) int64 {
	var max int64
	for _, it := range visible {
		if it.Role != "user" {
			continue
		}
		if seq := EffectiveItemSeq(it); seq > max {
			max = seq
		}
	}
	return max
}

func EffectiveCardSeq(card card, visible map[string]item, resolved, settled bool) int64 {
	if settled && !resolved {
		return MaxUserSeq(visible)
	}
	if seq := AnchorSeq(card, visible); seq > 0 {
		return seq
	}
	if card.CausalSeq > 0 {
		return card.CausalSeq
	}
	return 0
}

func timeKey(t time.Time) (bucket int, valueNs int64) {
	if t.IsZero() || t.UnixNano() <= 0 {
		return 1, 0
	}
	return 0, t.UnixNano()
}

func FallbackLess(atA time.Time, idA string, atB time.Time, idB string) bool {
	ba, va := timeKey(atA)
	bb, vb := timeKey(atB)
	if ba != bb {
		return ba < bb
	}
	if va != vb {
		return va < vb
	}
	return idA < idB
}

func RoleRank(role string) int {
	switch role {
	case "user":
		return 0
	case "assistant":
		return 1
	default:
		return 2
	}
}

func Less(seqA int64, roleA string, atA time.Time, idA string, seqB int64, roleB string, atB time.Time, idB string) bool {
	if seqA != seqB {
		return seqA < seqB
	}
	if ra, rb := RoleRank(roleA), RoleRank(roleB); ra != rb {
		return ra < rb
	}
	ba, va := timeKey(atA)
	bb, vb := timeKey(atB)
	if ba != bb {
		return ba < bb
	}
	if va != vb {
		return va < vb
	}
	return idA < idB
}

func ClipClearFloor(items []item, cards []card, resolved, settled map[string]bool, inclusiveFloor int64) ([]item, []card, map[string]bool, map[string]bool) {
	if inclusiveFloor <= 0 {
		return items, cards, resolved, settled
	}
	visible := make(map[string]item, len(items))
	for _, it := range items {
		visible[it.ID] = it
	}
	keptItems := make([]item, 0, len(items))
	for _, it := range items {
		if EffectiveItemSeq(it) >= inclusiveFloor {
			keptItems = append(keptItems, it)
		}
	}
	keptCards := make([]card, 0, len(cards))
	nextResolved := make(map[string]bool, len(resolved))
	nextSettled := make(map[string]bool, len(settled))
	for _, c := range cards {
		if EffectiveCardSeq(c, visible, resolved[c.ID], settled[c.ID]) < inclusiveFloor {
			continue
		}
		keptCards = append(keptCards, c)
		if resolved[c.ID] {
			nextResolved[c.ID] = true
		}
		if settled[c.ID] {
			nextSettled[c.ID] = true
		}
	}
	for id := range nextResolved {
		if !cardContains(keptCards, id) {
			delete(nextResolved, id)
		}
	}
	for id := range nextSettled {
		if !cardContains(keptCards, id) {
			delete(nextSettled, id)
		}
	}
	return keptItems, keptCards, nextResolved, nextSettled
}

func cardContains(cards []card, id string) bool {
	for _, c := range cards {
		if c.ID == id {
			return true
		}
	}
	return false
}

// rewindResult is the atomic post-rewind state.
type rewindResult struct {
	Items    []item
	Cards    []card
	Resolved map[string]bool
	Settled  map[string]bool
}

// BranchRewind applies the authoritative rewrite with inclusive toTurn: it removes transcript
// items, optimistic bubbles and cards with effective causal sequence above toTurn and cards
// anchored to a removed item, prunes resolved/settled state, and installs replacement items
// and cards in the same step. Replacements get fresh resolution state; a replacement whose
// effective causal sequence is below inclusiveFloor stays out of the visible transcript.
func BranchRewind(items []item, cards []card, resolved, settled map[string]bool, toTurn, inclusiveFloor int64,
	replacementItems []item, replacementCards []card, hubCausal bool) rewindResult {
	preVisible := make(map[string]item, len(items))
	for _, it := range items {
		preVisible[it.ID] = it
	}
	keptItems := make([]item, 0, len(items))
	retracted := map[string]bool{}
	for _, it := range items {
		if EffectiveItemSeq(it) > toTurn {
			retracted[it.ID] = true
			continue
		}
		keptItems = append(keptItems, it)
	}
	retractedTurns := map[string]bool{}
	for _, it := range items {
		if retracted[it.ID] {
			retractedTurns[it.ID] = true
		}
	}
	keptCards := make([]card, 0, len(cards))
	nextResolved := map[string]bool{}
	nextSettled := map[string]bool{}
	for _, c := range cards {
		if retracts(c, retracted, retractedTurns) {
			continue
		}
		if EffectiveCardSeq(c, preVisible, resolved[c.ID], settled[c.ID]) > toTurn {
			continue
		}
		keptCards = append(keptCards, c)
		if resolved[c.ID] {
			nextResolved[c.ID] = true
		}
		if settled[c.ID] {
			nextSettled[c.ID] = true
		}
	}
	if inclusiveFloor > 0 {
		postVisible := make(map[string]item, len(keptItems))
		for _, it := range keptItems {
			postVisible[it.ID] = it
		}
		keptCards = slices.DeleteFunc(keptCards, func(c card) bool {
			return EffectiveCardSeq(c, postVisible, resolved[c.ID], settled[c.ID]) < inclusiveFloor
		})
		for id := range nextResolved {
			if !cardContains(keptCards, id) {
				delete(nextResolved, id)
			}
		}
		for id := range nextSettled {
			if !cardContains(keptCards, id) {
				delete(nextSettled, id)
			}
		}
		keptItems = slices.DeleteFunc(keptItems, func(it item) bool {
			return EffectiveItemSeq(it) < inclusiveFloor
		})
	}
	for _, it := range replacementItems {
		keptItems = slices.DeleteFunc(keptItems, func(existing item) bool { return existing.ID == it.ID })
		if EffectiveItemSeq(it) < inclusiveFloor {
			continue
		}
		keptItems = append(keptItems, it)
	}
	newVisible := make(map[string]item, len(keptItems))
	for _, it := range keptItems {
		newVisible[it.ID] = it
	}
	for _, c := range replacementCards {
		delete(nextResolved, c.ID)
		delete(nextSettled, c.ID)
		keptCards = slices.DeleteFunc(keptCards, func(existing card) bool { return existing.ID == c.ID })
		if EffectiveCardSeq(c, newVisible, false, false) < inclusiveFloor {
			continue
		}
		keptCards = append(keptCards, c)
		if hubCausal && c.AfterItemID != "" {
			if _, ok := newVisible[c.AfterItemID]; ok {
				nextResolved[c.ID] = true
			}
		}
	}
	return rewindResult{Items: keptItems, Cards: keptCards, Resolved: nextResolved, Settled: nextSettled}
}
