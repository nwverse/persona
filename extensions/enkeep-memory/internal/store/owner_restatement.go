package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

type OwnerRestatementDecision struct {
	Blocked    bool
	NewID      string
	TargetID   string
	ReleaseAt  string
	ReleaseDay string
	Evidence   []entry.Evidence
}

func RestatementID(oldID, salt, level string) string {
	oldID = stripDeltaIDPrefix(oldID)
	prefix := "l"
	if oldID != "" {
		prefix = oldID[:1]
	}
	sum := sha256.Sum256([]byte(oldID + "\x00" + strings.TrimSpace(salt) + "\x00" + level))
	return prefix + "-" + hex.EncodeToString(sum[:5])
}

func evidenceLocationKey(ev entry.Evidence) string {
	return strings.Join([]string{ev.Source, ev.Ref, ev.Day, fmt.Sprint(ev.N), fmt.Sprint(ev.Seq)}, "\x00")
}

func evidenceQuoteKey(ev entry.Evidence, quote string) string {
	return strings.Join([]string{ev.Ref, ev.Day, norm.Q(quote)}, "\x00")
}

func tombstoneMarkDay(ts entry.LineageTombstone, loc *time.Location) (string, bool) {
	value := strings.TrimSpace(ts.MarkedAt)
	if _, err := time.Parse("2006-01-02", value); err == nil {
		return value, true
	}
	marked, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", false
	}
	if loc == nil {
		loc = time.UTC
	}
	return marked.In(loc).Format("2006-01-02"), true
}

func releaseCovers(ts entry.LineageTombstone, instant time.Time, localDay string) bool {
	value := strings.TrimSpace(ts.MarkedAt)
	if day, err := time.Parse("2006-01-02", value); err == nil {
		return day.Format("2006-01-02") <= localDay
	}
	marked, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !marked.After(instant)
}

func lineageIdentityIDs(e *entry.Entry, id string) []string {
	ids := []string{stripDeltaIDPrefix(id)}
	if e != nil {
		ids = append(ids, stripDeltaIDPrefix(e.ID))
		for _, mid := range e.Members {
			ids = append(ids, stripDeltaIDPrefix(mid))
		}
		if e.MergedInto != "" {
			ids = append(ids, stripDeltaIDPrefix(e.MergedInto))
		}
	}
	return ids
}

func tombstoneTextMatch(e *entry.Entry, ts entry.LineageTombstone, texts []string) bool {
	fp := norm.Q(ts.TextFingerprint)
	if e == nil || fp == "" {
		return false
	}
	textQ, shownQ := norm.Q(e.Text), norm.Q(e.Shown())
	if (textQ != "" && textQ == fp) || (shownQ != "" && shownQ == fp) {
		return true
	}
	for _, text := range texts {
		if tq := norm.Q(text); tq != "" && tq == fp {
			return true
		}
	}
	if ts.NearScope == "" || ts.NearScope != EntryObjectScope(e) {
		return false
	}
	return nearWrongText(fp, textQ) || (shownQ != textQ && nearWrongText(fp, shownQ))
}

func lineageMatches(e *entry.Entry, evidenceIDs, texts []string, ts entry.LineageTombstone, identity []string) bool {
	if ts.MatchesLineage("", identity) {
		return true
	}
	return ts.MatchesLineage(e.LedgerRef, evidenceIDs) || tombstoneTextMatch(e, ts, texts)
}

func matchingLineages(e *entry.Entry, id string, evidenceIDs, texts []string, tombstones []entry.LineageTombstone) []entry.LineageTombstone {
	identity := lineageIdentityIDs(e, id)
	var out []entry.LineageTombstone
	for _, ts := range tombstones {
		if lineageMatches(e, evidenceIDs, texts, ts, identity) {
			out = append(out, ts)
		}
	}
	return out
}

func lineageBlocked(e *entry.Entry, id string, evidenceIDs, texts []string, tombstones []entry.LineageTombstone) bool {
	if e == nil {
		return true
	}
	instant, localDay, released := entry.OwnerRelease(e)
	identity := lineageIdentityIDs(e, id)
	for _, ts := range tombstones {
		if ts.MatchesLineage("", identity) {
			return true
		}
		if !lineageMatches(e, evidenceIDs, texts, ts, identity) {
			continue
		}
		if !released || !releaseCovers(ts, instant, localDay) {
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
	keys := make(map[string]struct{})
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
			evidences, err := s.EntryEvidenceStrict(e)
			if err != nil {
				return nil, err
			}
			for _, ev := range evidences {
				keys[evidenceLocationKey(ev)] = struct{}{}
				if q := s.QuoteOf(ev); q != "" {
					keys[evidenceQuoteKey(ev, q)] = struct{}{}
				}
			}
		}
	}
	return keys, nil
}

func liveRestatementLanding(s *State, e *entry.Entry, excludeID string) *entry.Entry {
	if e == nil {
		return nil
	}
	ids := make([]string, 0, len(s.Entries))
	for id, cand := range s.Entries {
		if id == excludeID || cand == nil || !cand.Live() || norm.Q(cand.Text) != norm.Q(e.Text) ||
			cand.Facet != e.Facet || cand.Grain != e.Grain || cand.Person != e.Person ||
			entry.ToolErrorKey(cand) != entry.ToolErrorKey(e) {
			continue
		}
		if !IsCurrentLineageBlocked(cand, cand.ID, s.WrongLineages) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	return s.Entries[ids[0]]
}

func (s *State) LiveRestatement(e *entry.Entry, excludeID string) *entry.Entry {
	return liveRestatementLanding(s, e, excludeID)
}

func CheckOwnerRestatement(s *State, e *entry.Entry, id string, now time.Time, loc *time.Location) OwnerRestatementDecision {
	d := OwnerRestatementDecision{}
	if loc == nil {
		loc = time.UTC
	}
	matches := matchingLineages(e, id, nil, nil, s.WrongLineages)
	if len(matches) == 0 {
		return d
	}
	var keys map[string]struct{}
	for _, ev := range e.Evidence {
		parsed, err := time.Parse("2006-01-02", strings.TrimSpace(ev.Day))
		if err != nil || strings.TrimSpace(ev.Ref) == "" {
			continue
		}
		q := s.QuoteOf(ev)
		if q == "" || entry.IsRelayedOrNonDirectQuote(q) || !entry.IsVerifiedOwnerEvidenceResolved(ev, s.QuoteHint(ev.Ref), q, true) {
			continue
		}
		evDay := parsed.Format("2006-01-02")
		laterAll, sameDay := true, false
		for _, ts := range matches {
			markDay, ok := tombstoneMarkDay(ts, loc)
			if !ok || evDay < markDay {
				laterAll = false
				break
			}
			if evDay == markDay {
				sameDay = true
			}
		}
		if !laterAll {
			continue
		}
		if !sameDay {
			d.Evidence = append(d.Evidence, ev)
			continue
		}
		if keys == nil {
			var loadErr error
			keys, loadErr = s.lineageEvidenceKeys(matches)
			if loadErr != nil {
				log.Printf("enkeep-memory: wrong lineage evidence unavailable for %d marks: %v", len(matches), loadErr)
				d.Blocked = true
				return d
			}
		}
		if _, old := keys[evidenceLocationKey(ev)]; old {
			continue
		}
		if _, old := keys[evidenceQuoteKey(ev, q)]; old {
			continue
		}
		d.Evidence = append(d.Evidence, ev)
	}
	if len(d.Evidence) == 0 {
		d.Blocked = true
		return d
	}
	if target := liveRestatementLanding(s, e, ""); target != nil {
		d.TargetID = target.ID
		return d
	}
	d.ReleaseAt = now.UTC().Format(time.RFC3339Nano)
	d.ReleaseDay = now.In(loc).Format("2006-01-02")
	d.NewID = RestatementID(id, d.ReleaseAt, string(e.Grain))
	return d
}
