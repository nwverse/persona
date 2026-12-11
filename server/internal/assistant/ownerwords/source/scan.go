package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	ownerReadPageBytes      = 16 << 20 // one raw session.items response; oversized responses stop only that session's page
	ownerReadMaxItemBytes   = 1 << 20  // a retained candidate row larger than this is skipped and reported
	ownerRetainBytes        = 16 << 20 // hard cap on candidate rows, pending calls and proofs during the read
	ownerEvidencePruneEvery = 32       // prune pending calls after this many new calls when a later line needs them no longer
)

var errOwnerPageBytes = errors.New("owner_messages: a page exceeds the response limit")

// UnmarshalJSON refuses a large response before allocating its item tree; the transport still owns the raw frame.
func (p *ownerPage) UnmarshalJSON(raw []byte) error {
	if len(raw) > ownerReadPageBytes {
		return errOwnerPageBytes
	}
	type page ownerPage
	return json.Unmarshal(raw, (*page)(p))
}

// ownerReadState owns one session's progress. Only the coordinator changes it.
type ownerReadState struct {
	target        ownerTarget
	before, pages int
	oldestTS      time.Time // oldest item seen; a call newer than it cannot prove a future line of this session
	done          bool
	err           error
	pageTooLarge  bool // this session stopped at a response that could not be decoded into an older position
	reading       bool // its current page is still being consumed, so later items can still need evidence
	largeItems    int  // candidate rows skipped individually for being over ownerReadMaxItemBytes
}

// ownerRetain accounts the retained scan incrementally. evidence is the part that online pruning can release and
// replace with much smaller proofs; used is the hard limit that stops the read with a gap.
type ownerRetain struct {
	limit, used, evidence int
}

func (r *ownerRetain) charge(n int) bool {
	if n <= 0 {
		return true
	}
	if r.used+n > r.limit {
		return false
	}
	r.used += n
	return true
}

func (r *ownerRetain) chargeEvidence(n int) bool {
	if !r.charge(n) {
		return false
	}
	r.evidence += n
	return true
}

func (r *ownerRetain) setEvidence(n int) {
	r.used += n - r.evidence
	r.evidence = n
}

func ownerScanTargets(ctx context.Context, targets []ownerTarget, from, until time.Time, read ownerReader, offline map[string]string, pages int) *ownerScan {
	return ownerScanBounded(ctx, targets, from, until, read, offline, pages, ownerReaders, ownerReadMaxItemBytes, ownerRetainBytes)
}

// ownerScanBounded reads deterministic rounds: one page per active session, with a fleet-wide worker limit.
// Responses are consumed in target order, not completion order, so equal-time evidence agrees with serial reads.
// retainLimit is the hard retained-bytes cap; reaching it stops the read and is reported as a gap.
func ownerScanBounded(ctx context.Context, targets []ownerTarget, from, until time.Time, read ownerReader, offline map[string]string, pages, readers, maxItem, retainLimit int) *ownerScan {
	ctx, cancel := context.WithTimeout(ctx, ownerReadTimeout)
	defer cancel()
	sc := &ownerScan{}
	for id, name := range offline {
		sc.unread = append(sc.unread, ownerGap{machine: id, text: name + ": offline"})
	}
	states := make([]ownerReadState, 0, len(targets))
	for _, t := range targets {
		if _, off := offline[t.machine]; !off {
			states = append(states, ownerReadState{target: t})
		}
	}
	used := map[string]int{}
	retain := &ownerRetain{limit: retainLimit}
	prune := func() {
		sc.evidence.prune(sc.lines, states, used, pages)
		n := 2*ownerSize(sc.evidence.calls, retain.limit) + 2*ownerSize(sc.evidence.proofs, retain.limit)
		retain.setEvidence(n)
		if retain.used > retain.limit {
			sc.limited = true
		}
	}
	for !sc.limited && ctx.Err() == nil {
		var round []int
		for i := range states {
			s := &states[i]
			if !s.done && s.err == nil && used[s.target.machine] < pages {
				round = append(round, i)
				used[s.target.machine]++
			}
		}
		if len(round) == 0 {
			break
		}
		for start := 0; start < len(round) && !sc.limited && ctx.Err() == nil; start += readers {
			batch := round[start:min(start+readers, len(round))]
			results := make([]ownerPage, len(batch))
			errs := make([]error, len(batch))
			var wg sync.WaitGroup
			for j, i := range batch {
				wg.Go(func() {
					s := &states[i]
					results[j], errs[j] = read(ctx, s.target.machine, s.target.session, s.before)
				})
			}
			wg.Wait()
			for j, i := range batch {
				s := &states[i]
				if sc.limited {
					break
				}
				if errs[j] != nil {
					if errors.Is(errs[j], errOwnerPageBytes) {
						// The raw page could not be decoded into items, so there is no older position to continue
						// from. Stop this session only and name the gap; other computers keep reading.
						s.pageTooLarge, s.done = true, true
						continue
					}
					if ctx.Err() == nil {
						s.err = errs[j]
					}
					continue
				}
				s.pages++
				s.reading = true
				s.consume(sc, results[j], from, until, maxItem, retain, prune)
				s.reading = false
				results[j] = ownerPage{}
			}
		}
	}
	sc.readGaps(states)
	sortGaps(sc.unread)
	sortGaps(sc.incomplete)
	sc.evidence.compact(sc.lines)
	return sc
}

func (s *ownerReadState) consume(sc *ownerScan, page ownerPage, from, until time.Time, maxItem int, retain *ownerRetain, prune func()) {
	t := s.target
	typed := map[int]bool{}
	for _, pos := range transcript.UserInputPositions(page.Items) {
		typed[pos.Seq] = true
	}
	first, reached := 0, false
	for _, it := range page.Items {
		if first == 0 || it.Seq < first {
			first = it.Seq
		}
		if it.TS.IsZero() {
			continue
		}
		if s.oldestTS.IsZero() || it.TS.Before(s.oldestTS) {
			s.oldestTS = it.TS
		}
		if it.TS.Before(from.Add(-ownerLookback)) {
			reached = true
			continue
		}
		if !it.TS.Before(until) {
			continue
		}
		if it.Kind == proto.KindToolUse {
			var call ownerEvidence
			call.add(it, t.machine, t.session, t.machineName+" / "+t.title)
			if len(call.calls) == 0 {
				continue
			}
			n := 2 * ownerSize(call.calls, retain.limit)
			if !retain.chargeEvidence(n) {
				sc.limited = true
				return
			}
			sc.evidence.calls = append(sc.evidence.calls, call.calls...)
			if len(sc.evidence.calls) >= ownerEvidencePruneEvery && len(sc.evidence.calls)%ownerEvidencePruneEvery == 0 {
				prune()
				if sc.limited {
					return
				}
			}
			continue
		}
		if it.Role != "user" || it.TS.Before(from) {
			continue
		}
		line := ownerLine{item: it, machine: t.machine, session: t.session, pane: t.pane, persona: t.persona, typedTurn: typed[it.Seq]}
		if judgeOwnerLine(line).skip {
			continue // tool results and other non-rows are not retained and get no size gap
		}
		// Keep only fields read by judgeOwnerLine and the row/cursor, never images, tool results or views.
		line.item = proto.Item{ID: it.ID, Seq: it.Seq, TS: it.TS, Role: it.Role, Kind: it.Kind, Text: it.Text,
			ClientMsgID: it.ClientMsgID, From: it.From, Injected: it.Injected, Source: it.Source}
		kept := ownerScanned{line: line, target: &t}
		if maxItem > 0 && ownerSize(kept, maxItem+1) > maxItem {
			s.largeItems++
			continue
		}
		n := 2 * ownerSize(kept, retain.limit)
		if !retain.charge(n) {
			sc.limited = true
			return
		}
		sc.lines = append(sc.lines, kept)
	}
	s.done = reached || !page.HasMore || len(page.Items) == 0 || first <= 1 || (s.before > 0 && first >= s.before)
	s.before = first
}

func (sc *ownerScan) readGaps(states []ownerReadState) {
	type counts struct {
		total, failed, skipped int
		largePage              int
		name                   string
	}
	machines := map[string]counts{}
	for _, s := range states {
		t := s.target
		c := machines[t.machine]
		c.total++
		c.name = t.machineName
		where := t.machineName + " / " + t.title + " (" + t.session + "): "
		why := ""
		switch {
		case s.pageTooLarge:
			if s.pages == 0 {
				c.skipped++
				c.largePage++
				why = "not read (a page larger than the read limit was skipped)"
			} else {
				why = "not read back to the window's start (a page larger than the read limit was skipped)"
			}
		case s.err != nil:
			why = s.err.Error()
			if s.pages == 0 {
				c.failed++
			}
		case !s.done:
			if s.pages == 0 {
				c.skipped++
				why = "not read (the read's time or page budget ran out first)"
			} else {
				why = "not read back to the window's start (the read's time or page budget ran out)"
			}
			if sc.limited {
				why += "; the retained-result limit ran out"
			}
		}
		if why != "" {
			gap := ownerGap{machine: t.machine, text: where + why}
			if s.pages == 0 {
				sc.unread = append(sc.unread, gap)
			} else {
				sc.incomplete = append(sc.incomplete, gap)
			}
		}
		if s.largeItems > 0 {
			sc.incomplete = append(sc.incomplete, ownerGap{machine: t.machine, text: where +
				fmt.Sprintf("%d item(s) larger than the read limit were skipped", s.largeItems)})
		}
		machines[t.machine] = c
	}
	for m, c := range machines {
		if c.failed+c.skipped != c.total {
			continue
		}
		kept := sc.unread[:0]
		for _, gap := range sc.unread {
			if gap.machine != m {
				kept = append(kept, gap)
			}
		}
		sc.unread = kept
		why := "no session could be read"
		switch {
		case c.skipped == 0:
			why = "every read failed"
		case c.failed == 0 && c.largePage == c.skipped:
			why = "not read (a page larger than the read limit was skipped)"
		case c.failed == 0:
			why = "not read (the read's time or page budget ran out first)"
		}
		if sc.limited && c.skipped > 0 {
			why += "; the retained-result limit ran out"
		}
		sc.unread = append(sc.unread, ownerGap{machine: m, text: c.name + ": " + why})
	}
}

// ownerSize conservatively counts backing storage, including fields omitted from JSON, without marshaling another copy.
// Time's location is shared clock metadata, not scan-owned data. Stop counting as soon as the caller's limit is exceeded.
func ownerSize(value any, limit int) int {
	var size func(reflect.Value) int
	size = func(v reflect.Value) int {
		if !v.IsValid() {
			return 0
		}
		n := int(v.Type().Size())
		if v.Type() == reflect.TypeFor[time.Time]() {
			return n
		}
		switch v.Kind() {
		case reflect.String:
			n += v.Len()
		case reflect.Pointer, reflect.Interface:
			if !v.IsNil() {
				n += size(v.Elem())
			}
		case reflect.Slice:
			n += (v.Cap() - v.Len()) * int(v.Type().Elem().Size())
			fallthrough
		case reflect.Array:
			for i := 0; i < v.Len() && n <= limit; i++ {
				n += size(v.Index(i))
			}
		case reflect.Struct:
			for i := 0; i < v.NumField() && n <= limit; i++ {
				n += size(v.Field(i))
			}
		case reflect.Map:
			it := v.MapRange()
			for n <= limit && it.Next() {
				n += 32 + size(it.Key()) + size(it.Value())
			}
		}
		return n
	}
	return size(reflect.ValueOf(value))
}

// refreshProofs keeps the latest proving call for every candidate line known so far. Older proofs already moved out
// of e.calls stay in e.proofs; a newly seen call replaces one only when it is later under the sender's total order.
func (e *ownerEvidence) refreshProofs(lines []ownerScanned) {
	if e.proofs == nil {
		e.proofs = map[string]ownerCall{}
	}
	for _, l := range lines {
		v := judgeOwnerLine(l.line)
		if v.source != ownerSourceTyped && v.source != ownerSourceRoute {
			continue
		}
		c, ok := e.sender(v.words, l.line.item.TS, l.line.machine, l.line.session)
		if !ok {
			continue
		}
		id := ownerLineID(l.line)
		if old, exists := e.proofs[id]; exists && !ownerCallProofLess(old, c) {
			continue
		}
		c.words = ""
		e.proofs[id] = c
	}
}

// prune drops pending calls that no future line of any other session can use. A future line is read further back
// than its session's oldest item; once that frontier is strictly before the call's time, the call would be after
// the line and cannot prove it. Proofs for lines already read are refreshed before anything is dropped.
func (e *ownerEvidence) prune(lines []ownerScanned, states []ownerReadState, used map[string]int, pageLimit int) {
	if len(e.calls) == 0 {
		return
	}
	e.sort()
	e.refreshProofs(lines)
	kept := e.calls[:0]
	for _, c := range e.calls {
		needed := false
		for i := range states {
			s := &states[i]
			if s.target.machine == c.machine && s.target.session == c.session {
				continue // a session does not prove its own lines
			}
			closed := s.done || s.err != nil || s.pageTooLarge || (used[s.target.machine] >= pageLimit && !s.reading)
			if !closed && (s.reading || s.oldestTS.IsZero() || !s.oldestTS.Before(c.at)) {
				needed = true
				break
			}
		}
		if needed {
			kept = append(kept, c)
		}
	}
	e.calls = kept
}

// compact finishes the online pruning: every candidate keeps its latest proof and pending argument words are gone.
func (e *ownerEvidence) compact(lines []ownerScanned) {
	e.sort()
	e.refreshProofs(lines)
	e.calls = nil
}

// ownerCallProofLess orders two possible proofs by time and identity, never by their now-empty argument words.
func ownerCallProofLess(a, b ownerCall) bool {
	if !a.at.Equal(b.at) {
		return a.at.Before(b.at)
	}
	for _, pair := range [][2]string{{a.machine, b.machine}, {a.session, b.session}, {a.name, b.name}, {a.who, b.who}} {
		if pair[0] != pair[1] {
			return pair[0] < pair[1]
		}
	}
	return false
}

// sort orders equal-time calls by their identity too, never by which reader finished first.
func ownerCallLess(a, b ownerCall) bool {
	if !a.at.Equal(b.at) {
		return a.at.Before(b.at)
	}
	for _, pair := range [][2]string{{a.machine, b.machine}, {a.session, b.session}, {a.name, b.name}, {a.who, b.who}, {a.words, b.words}} {
		if pair[0] != pair[1] {
			return pair[0] < pair[1]
		}
	}
	return false
}

func (e *ownerEvidence) proof(words string, l ownerLine) (ownerCall, bool) {
	if e.proofs != nil {
		c, ok := e.proofs[ownerLineID(l)]
		return c, ok
	}
	return e.sender(words, l.item.TS, l.machine, l.session)
}
