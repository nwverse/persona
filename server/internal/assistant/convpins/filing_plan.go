package convpins

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// DirectionRemovedKeep is how long an entry taken out is kept for its Undo when its session is written no more.
const DirectionRemovedKeep = 7 * 24 * time.Hour

type directionFiling struct {
	Direction string    `json:"direction"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	Title     string    `json:"title"`
	// Parent is the session a Codex sub-agent session ran under when it was filed (proto.Session.ParentSessionID), so
	// placement rule 1 can follow it while its computer does not list it.
	Parent string `json:"parent,omitempty"`
	// Was is the entry the write of this one replaced (nil: there was none), so that a write putting it back, the
	// Undo, restores it exactly (restoreOf). Kept one deep: a Was has no Was.
	Was *directionFiling `json:"was,omitempty"`
	// RemovedAt: this entry was taken out then. Kept only so the Undo of that can put it back; it places nothing,
	// holds no place, and the session's next write replaces it (directionRemovedKeep drops it after a week).
	RemovedAt *time.Time `json:"removed_at,omitempty"`
}

// DirectionFiling is the stored owner filing for one session. The record stays unexported; this alias lets the root
// package keep its historical name and literal shape without adding an application exported-field record.
type DirectionFiling = directionFiling

// Live reports whether the entry places the session (it was not taken out).
func (f directionFiling) Live() bool { return f.RemovedAt == nil }

// Bare returns the entry without what it keeps for an Undo.
func (f directionFiling) Bare() DirectionFiling {
	f.Was, f.RemovedAt = nil, nil
	return f
}

// RestoreFiling is the entry a write may put back exactly at now, as the Undo of the session's last write: the one
// that write replaced, or the one it took out, while that is not past DirectionRemovedKeep; nil when there is none (a
// first filing's Undo writes null instead).
func RestoreFiling(e DirectionFiling, ok bool, now time.Time) *DirectionFiling {
	switch {
	case !ok:
		return nil
	case !e.Live() && now.Sub(*e.RemovedAt) > DirectionRemovedKeep:
		return nil
	case !e.Live():
		r := e.Bare()
		return &r
	case e.Was != nil:
		r := e.Was.Bare()
		return &r
	}
	return nil
}

type directionFilingResult struct {
	Direction *string `json:"direction"`
	Previous  *string `json:"previous"`
	Changed   bool    `json:"changed"`
}

// DirectionFilingResult is the write's answer: what the book holds for the session now and held before (null: no
// entry), and whether that changed.
type DirectionFilingResult = directionFilingResult

type directionEntry struct {
	Key string
	DirectionFiling
}

// DirectionEntry is one book entry and the key it is kept under.
type DirectionEntry = directionEntry

// Filing returns the entry's stored filing value.
func (e DirectionEntry) Filing() DirectionFiling { return e.DirectionFiling }

type directionFilingWrite struct {
	Out   DirectionFilingResult
	Write bool
	Drop  []string
	Key   string
	Keep  *DirectionFiling
}

// DirectionFilingWrite is the planned book mutation for one filing write.
type DirectionFilingWrite = directionFilingWrite

// Entries are the book's entries by canonical computer and session, one each. A session filed under a computer id
// another computer has absorbed since has its entry under the old id, and a move from before this rule could leave a
// second one under the new id: the newest is the session's (the canonical key's on a tie), and its next write keeps
// only that one, under the canonical id (fileDirectionSession).
func Entries(records map[string]DirectionFiling, canonical func(string) string) map[[2]string]DirectionEntry {
	out := make(map[[2]string]DirectionEntry, len(records))
	for key, record := range records {
		var tuple [2]string
		if json.Unmarshal([]byte(key), &tuple) != nil {
			continue
		}
		k := [2]string{canonical(tuple[0]), tuple[1]}
		e := DirectionEntry{Key: key, DirectionFiling: record}
		if had, ok := out[k]; ok && !newer(e, had, archiveread.RuntimeListID(k[0], k[1])) {
			continue
		}
		out[k] = e
	}
	return out
}

func newer(a, b DirectionEntry, canonical string) bool {
	return DirectionNewerEntry(a.Key, a.At, b.Key, b.At, canonical)
}

// PlanFiling plans writing next for session k (nil takes its entry out). The entry written keeps the one it replaces
// as its Was; an entry taken out stays, marked removed, for its Undo. An unchanged placement still writes when the
// session's entry is not only under its canonical key: the entry stays, under that key alone.
func PlanFiling(records map[string]DirectionFiling, k [2]string, next *DirectionFiling, now time.Time,
	canonical func(string) string) DirectionFilingWrite {
	p := DirectionFilingWrite{
		Drop: DirectionFilingKeys(records, k, canonical),
		Key:  archiveread.RuntimeListID(k[0], k[1]),
	}
	var current *DirectionFiling // the session's entry, nil: none (or one taken out)
	e, ok := Entries(records, canonical)[k]
	if ok && e.Live() {
		current = &e.DirectionFiling
		p.Out.Previous = &e.Direction
	}
	if next != nil {
		p.Out.Direction = &next.Direction
	}
	p.Out.Changed = (current == nil) != (next == nil) || current != nil && next != nil && current.Direction != next.Direction
	switch {
	case p.Out.Changed && next != nil:
		keep := *next
		keep.RemovedAt, keep.Was = nil, nil
		if current != nil {
			was := current.Bare()
			keep.Was = &was
		}
		p.Keep = &keep
	case p.Out.Changed: // taken out: kept, marked, for its Undo
		removed := current.Bare()
		removed.RemovedAt = &now
		p.Keep = &removed
	case len(p.Drop) == 0 || len(p.Drop) == 1 && p.Drop[0] == p.Key:
		return p
	default:
		keep := e.DirectionFiling
		p.Keep = &keep
	}
	p.Write = true
	return p
}

// Lead returns the current conversation leading fixed direction id. It does no I/O and returns "" for an empty id or
// an identity snapshot that does not resolve the direction.
func Lead(ids supervisionstore.Identities, fixed string) string {
	if fixed == "" {
		return ""
	}
	lead, _ := ids.Lead(directionidadapt.Restore(directionidadapt.Record{ID: fixed}))
	return lead
}

// MapLeadResult presents the fixed ids in a filing result as the lead conversations placement keys on.
func MapLeadResult(out DirectionFilingResult, ids supervisionstore.Identities) DirectionFilingResult {
	if out.Direction != nil {
		lead := Lead(ids, *out.Direction)
		out.Direction = &lead
	}
	if out.Previous != nil {
		lead := Lead(ids, *out.Previous)
		out.Previous = &lead
	}
	return out
}

// RecordsForLeads presents stored fixed ids as the lead conversations placement keys on. A mapping failure is returned
// by the root's identity read; this function does no I/O. An entry whose direction has no current lead becomes "", so
// placement skips it.
func RecordsForLeads(records map[string]DirectionFiling, ids supervisionstore.Identities) map[string]DirectionFiling {
	out := make(map[string]DirectionFiling, len(records))
	for key, record := range records {
		out[key] = record
	}
	for key, e := range out {
		if e.Direction == "" {
			continue
		}
		stored := e.Direction
		d := ids.Of(stored)
		if directionidadapt.Store(d).ID == "" {
			// Unknown direction: do not let it render under a conversation id.
			e.Direction = ""
			out[key] = e
			continue
		}
		fixed := directionidadapt.Store(d).ID
		lead, leadOK := ids.Lead(d)
		// A legacy conversation-keyed row is authoritative only while that conversation is the current lead. An old
		// lead A left behind after the handoff must not collapse onto B's bucket together with B's own row; fixed-id
		// rows (what current releases write) always map through their lead.
		if stored != fixed && (!leadOK || lead != stored) {
			e.Direction = ""
		} else if leadOK {
			e.Direction = lead
		} else {
			e.Direction = ""
		}
		out[key] = e
	}
	return out
}
