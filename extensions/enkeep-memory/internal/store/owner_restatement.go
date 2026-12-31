package store

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

type OwnerRestatementDecision struct {
	Blocked                      bool
	NewID, ReleaseAt, ReleaseDay string
	Evidence                     []entry.Evidence
}

func (d OwnerRestatementDecision) Apply(e *entry.Entry) (string, bool) {
	if d.NewID == "" {
		return "", false
	}
	e.Evidence, e.Claims, e.ID = d.Evidence, nil, d.NewID
	if d.ReleaseAt == "" {
		return d.NewID, false
	}
	entry.SetOwnerRelease(e, d.ReleaseAt, d.ReleaseDay)
	return d.NewID, true
}

func evidenceLocationKey(ev entry.Evidence) string {
	return strings.Join([]string{ev.Source, ev.Ref, ev.Day, fmt.Sprint(ev.N), fmt.Sprint(ev.Seq)}, "\x00")
}

func evidenceQuoteKey(ev entry.Evidence, quote string) string {
	return strings.Join([]string{ev.Ref, ev.Day, norm.Q(quote)}, "\x00")
}

func tombstoneMarkDay(ts entry.LineageTombstone, loc *time.Location) (string, bool) {
	v := strings.TrimSpace(ts.MarkedAt)
	if len(v) == 10 {
		_, err := time.Parse("2006-01-02", v)
		return v, err == nil
	}
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return "", false
	}
	if loc == nil {
		loc = time.UTC
	}
	return at.In(loc).Format("2006-01-02"), true
}

func releasedThrough(ts entry.LineageTombstone, release string) bool {
	at, day, ok := strings.Cut(release, "|")
	if !ok {
		return false
	}
	v := strings.TrimSpace(ts.MarkedAt)
	if len(v) == 10 {
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return false
		}
		if _, err := time.Parse("2006-01-02", day); err != nil {
			return false
		}
		return v < day
	}
	mark, err1 := time.Parse(time.RFC3339Nano, v)
	limit, err2 := time.Parse(time.RFC3339Nano, at)
	return err1 == nil && err2 == nil && !mark.After(limit)
}

func lineageBlocked(e *entry.Entry, id string, evidenceIDs, texts []string, tombstones []entry.LineageTombstone) bool {
	release, released := entry.OwnerReleaseValue(e)
	identity := []string{id}
	ledgerRef := ""
	if e != nil {
		identity = append(identity, e.ID, e.MergedInto)
		identity = append(identity, e.Members...)
		ledgerRef = e.LedgerRef
	}
	candidates := MatchingTombstones(e, id, tombstones)
	for _, ts := range tombstones {
		if ts.MatchesLineage(ledgerRef, evidenceIDs) {
			candidates = append(candidates, ts)
			continue
		}
		fp := norm.Q(ts.TextFingerprint)
		for _, text := range texts {
			if tq := norm.Q(text); fp != "" && tq != "" && tq == fp {
				candidates = append(candidates, ts)
				break
			}
		}
	}
	for _, ts := range candidates {
		if ts.MatchesLineage("", identity) || !released || !releasedThrough(ts, release) {
			return true
		}
	}
	return false
}

func IsCurrentLineageBlocked(e *entry.Entry, id string, tombstones []entry.LineageTombstone) bool {
	return lineageBlocked(e, id, nil, nil, tombstones)
}

func ExternalTombstoneBlocks(e *entry.Entry, ids, texts []string, allTS []entry.LineageTombstone) bool {
	return lineageBlocked(e, e.ID, ids, texts, allTS)
}

func (s *State) lineageEvidenceKeys(matches []entry.LineageTombstone) (map[string]struct{}, error) {
	keys := map[string]struct{}{}
	for _, ts := range matches {
		if len(ts.EvidenceIDs) == 0 {
			return nil, fmt.Errorf("lineage has no entry IDs")
		}
		for _, id := range ts.EvidenceIDs {
			e := s.Entries[id]
			if e == nil {
				e = s.ColdEntryByID(id)
			}
			if e == nil {
				return nil, fmt.Errorf("entry missing %s", id)
			}
			evs, err := s.EntryEvidenceStrict(e)
			if err != nil {
				return nil, err
			}
			for _, ev := range evs {
				keys[evidenceLocationKey(ev)] = struct{}{}
				if q := s.QuoteOf(ev); q != "" {
					keys[evidenceQuoteKey(ev, q)] = struct{}{}
				}
			}
		}
	}
	return keys, nil
}

func liveRestatementLanding(s *State, e *entry.Entry) *entry.Entry {
	var best *entry.Entry
	for id, cand := range s.Entries {
		if cand == nil || !cand.Live() || norm.Q(cand.Text) != norm.Q(e.Text) ||
			cand.Facet != e.Facet || cand.Grain != e.Grain || cand.Person != e.Person ||
			entry.ToolErrorKey(cand) != entry.ToolErrorKey(e) || IsCurrentLineageBlocked(cand, cand.ID, s.WrongLineages) {
			continue
		}
		if best == nil || id < best.ID {
			best = cand
		}
	}
	return best
}

func CheckOwnerRestatement(s *State, e *entry.Entry, id string, now time.Time, loc *time.Location) OwnerRestatementDecision {
	d := OwnerRestatementDecision{}
	if loc == nil {
		loc = time.UTC
	}
	matches := MatchingTombstones(e, id, s.WrongLineages)
	if len(matches) == 0 {
		return d
	}
	var oldKeys map[string]struct{}
	for _, ev := range e.Evidence {
		day, err := time.Parse("2006-01-02", strings.TrimSpace(ev.Day))
		q := s.QuoteOf(ev)
		if err != nil || strings.TrimSpace(ev.Ref) == "" || q == "" ||
			entry.IsRelayedOrNonDirectQuote(q) || !entry.IsVerifiedOwnerEvidenceResolved(ev, s.QuoteHint(ev.Ref), q, true) {
			continue
		}
		evDay := day.Format("2006-01-02")
		laterAll, sameDay := true, false
		for _, ts := range matches {
			markDay, ok := tombstoneMarkDay(ts, loc)
			if !ok || evDay < markDay {
				laterAll = false
				break
			}
			sameDay = sameDay || evDay == markDay
		}
		if !laterAll {
			continue
		}
		if !sameDay {
			d.Evidence = append(d.Evidence, ev)
			continue
		}
		if oldKeys == nil {
			var err error
			oldKeys, err = s.lineageEvidenceKeys(matches)
			if err != nil {
				log.Printf("enkeep-memory: wrong lineage evidence unavailable for %d marks: %v", len(matches), err)
				d.Blocked = true
				return d
			}
		}
		_, oldLoc := oldKeys[evidenceLocationKey(ev)]
		_, oldQuote := oldKeys[evidenceQuoteKey(ev, q)]
		if !oldLoc && !oldQuote {
			d.Evidence = append(d.Evidence, ev)
		}
	}
	if len(d.Evidence) == 0 {
		d.Blocked = true
		return d
	}
	if target := liveRestatementLanding(s, e); target != nil {
		d.NewID = target.ID
		return d
	}
	d.ReleaseAt = now.UTC().Format(time.RFC3339Nano)
	d.ReleaseDay = now.In(loc).Format("2006-01-02")
	at, _ := time.Parse(time.RFC3339Nano, d.ReleaseAt)
	d.NewID = fmt.Sprintf("%s-o%d", id, at.UnixNano())
	return d
}
