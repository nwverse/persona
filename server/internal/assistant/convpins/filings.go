package convpins

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

// FilingsKey is the setting of the owner's filings: sessions under a direction (#11391), by archiveread.RuntimeListID of
// computer and session. A filing names its direction by the id the direction keeps (#52733); everything this file hands
// out names the conversation that leads it now.
const FilingsKey = "assistant.direction_sessions"

// FilingRemovedKeep is how long an entry taken out is kept for its Undo when its session is written no more.
const FilingRemovedKeep = 7 * 24 * time.Hour

var errFilingsUnread = errors.New("direction sessions could not be read")

// filing is one stored entry. An empty direction keeps the session on its own.
type filing struct {
	Direction string    `json:"direction"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	Title     string    `json:"title"`
	// Parent is the session a Codex sub-agent session ran under when it was filed (proto.Session.ParentSessionID), so
	// placement rule 1 can follow it while its computer does not list it.
	Parent string `json:"parent,omitempty"`
	// Was is the entry the write of this one replaced (nil: there was none), so that a write putting it back, the
	// Undo, restores it exactly (restorable). Kept one deep: a Was has no Was.
	Was *filing `json:"was,omitempty"`
	// RemovedAt: this entry was taken out then. Kept only so the Undo of that can put it back; it places nothing,
	// holds no place, and the session's next write replaces it (FilingRemovedKeep drops it after a week).
	RemovedAt *time.Time `json:"removed_at,omitempty"`
}

// live: the entry places the session (it was not taken out).
func (f filing) live() bool { return f.RemovedAt == nil }

// bare is the entry without what it keeps for an Undo.
func (f filing) bare() *filing {
	f.Was, f.RemovedAt = nil, nil
	return &f
}

// restorable is the entry a write may put back exactly at now, as the Undo of the session's last write: the one that
// write replaced, or the one it took out, while that is not past FilingRemovedKeep; nil when there is none (a first
// filing's Undo writes null instead).
func (f filing) restorable(now time.Time) *filing {
	switch {
	case !f.live() && now.Sub(*f.RemovedAt) > FilingRemovedKeep:
		return nil
	case !f.live():
		return f.bare()
	case f.Was != nil:
		return f.Was.bare()
	}
	return nil
}

// Filing is one session's place by the owner: under the conversation that leads its direction now, or on its own.
type Filing struct {
	key, lead string
	unled     bool
	entry     filing
}

// Lead is the conversation that leads the direction now; empty for a session on its own, and for one whose direction no
// conversation leads any more, which Unled tells apart.
func (f Filing) Lead() string   { return f.lead }
func (f Filing) Key() string    { return f.key } // the id its direction keeps, for what is stored by it
func (f Filing) Unled() bool    { return f.unled }
func (f Filing) Title() string  { return f.entry.Title }
func (f Filing) Parent() string { return f.entry.Parent }
func (f Filing) At() time.Time  { return f.entry.At }

// Shelf is the manager's copy of the book, read at its first use. The zero Shelf is ready.
type Shelf struct {
	mu     sync.Mutex
	loaded bool
	// m is by archiveread.RuntimeListID(machine, session). An entry made before its computer's id was absorbed by another
	// keeps the old id until the session's next write (entries).
	m map[string]*filing
}

// Reread has the next use read the stored book again, after a write that did not go through this Shelf.
func (b *Shelf) Reread() {
	b.mu.Lock()
	b.loaded = false
	b.mu.Unlock()
}

// Filings is the book for one request: the shelf, its store, and the seats that tell who leads each direction.
type Filings struct {
	shelf     *Shelf
	st        platform.Store
	canonical func(string) string
	seats     supervisionstore.Directory
	logf      func(string, ...any)
}

// Open is the shelf on its store and seats. canonical is a computer's id after any merge.
func (b *Shelf) Open(st platform.Store, canonical func(string) string, seats supervisionstore.Directory, logf func(string, ...any)) Filings {
	return Filings{shelf: b, st: st, canonical: canonical, seats: seats, logf: logf}
}

func (b Filings) load(ctx context.Context) error {
	s := b.shelf
	if s.loaded {
		return nil
	}
	m := map[string]*filing{}
	if b.st != nil {
		if _, err := b.st.Setting(ctx, FilingsKey, &m); err != nil {
			b.logf("load direction sessions: %v", err)
			return errFilingsUnread
		}
	}
	if m == nil {
		m = map[string]*filing{}
	}
	s.m, s.loaded = m, true
	return nil
}

func (b Filings) records(ctx context.Context) (map[string]filing, error) {
	b.shelf.mu.Lock()
	defer b.shelf.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return nil, err
	}
	return DirectionRecordsCopy(b.shelf.m), nil
}

// All are the live filings by canonical computer and session. It fails when the book or the seats cannot be read: a
// filing is never shown under the id of its direction.
func (b Filings) All(ctx context.Context) (map[[2]string]Filing, error) {
	ids, err := b.seats.Identities(ctx, nil)
	if err != nil {
		return nil, err
	}
	return b.Under(ctx, ids)
}

// Under is All with the identities a request has read already.
func (b Filings) Under(ctx context.Context, ids supervisionstore.Identities) (map[[2]string]Filing, error) {
	records, err := b.records(ctx)
	if err != nil {
		return nil, err
	}
	return filed(records, b.canonical, ids), nil
}

func filed(records map[string]filing, canonical func(string) string, ids supervisionstore.Identities) map[[2]string]Filing {
	out := map[[2]string]Filing{}
	for k, e := range entries(records, canonical) {
		if !e.live() {
			continue
		}
		lead, ok := ids.Filed(e.Direction)
		out[k] = Filing{key: ids.Stored(e.Direction), lead: lead, unled: !ok, entry: e.filing}
	}
	return out
}

// entry is one of the book's entries and the key it is kept under.
type entry struct {
	key string
	filing
}

// entries are the book's entries by canonical computer and session, one each. A session filed under a computer id
// another computer has absorbed since has its entry under the old id, and a move from before this rule could leave a
// second one under the new id: the newest is the session's (the canonical key's on a tie), and its next write keeps
// only that one, under the canonical id.
func entries(records map[string]filing, canonical func(string) string) map[[2]string]entry {
	out := make(map[[2]string]entry, len(records))
	for key, record := range records {
		var tuple [2]string
		if json.Unmarshal([]byte(key), &tuple) != nil {
			continue
		}
		k := [2]string{canonical(tuple[0]), tuple[1]}
		if had, ok := out[k]; ok && !DirectionNewerEntry(key, record.At, had.key, had.At, archiveread.RuntimeListID(k[0], k[1])) {
			continue
		}
		out[k] = entry{key: key, filing: record}
	}
	return out
}

// Draft is one write while it is decided, from the book as it is under the lock.
type Draft struct {
	records   map[string]filing
	canonical func(string) string
	ids       supervisionstore.Identities
	key       [2]string
	now       time.Time
	target    *string // the key of the direction the session is to go under, "" for on its own; nil takes the entry out
	current   *filing // the session's live entry, nil for none
	restore   *filing // what an Undo of the session's last write would put back, nil for none
	next      *filing // what the decision puts
}

func draft(records map[string]filing, canonical func(string) string, ids supervisionstore.Identities, key [2]string, target *string, now time.Time) *Draft {
	d := &Draft{records: records, canonical: canonical, ids: ids, key: key, now: now}
	if target != nil {
		fixed := ids.Fixed(*target)
		d.target = &fixed
	}
	if e, ok := entries(records, canonical)[key]; ok {
		d.restore = e.restorable(now)
		if e.live() {
			d.current = &e.filing
		}
	}
	return d
}

// Placed: the session has an entry now.
func (d *Draft) Placed() bool { return d.current != nil }

// Undo: the write puts back exactly the entry the session's last write replaced or took out.
func (d *Draft) Undo() bool {
	return d.restore != nil && d.target != nil && d.restore.Direction == *d.target
}

// Kept is the title and parent the session keeps when its computer does not list it: as it was filed.
func (d *Draft) Kept() (title, parent string) {
	if d.Undo() {
		return d.restore.Title, d.restore.Parent
	}
	if d.current == nil {
		return "", ""
	}
	return d.current.Title, d.current.Parent
}

// Moves: the write changes where the session is.
func (d *Draft) Moves() bool {
	if d.current == nil || d.target == nil {
		return (d.current == nil) != (d.target == nil)
	}
	return d.current.Direction != *d.target
}

// All are the live filings as the write finds them.
func (d *Draft) All() map[[2]string]Filing { return filed(d.records, d.canonical, d.ids) }

// Put files the session as by asks; an Undo puts back what it restores instead.
func (d *Draft) Put(by, title, parent string) {
	if d.Undo() {
		d.next = d.restore
		return
	}
	d.next = &filing{Direction: *d.target, By: by, At: d.now, Title: title, Parent: parent}
}

// plan is the book's change: the entry to keep under key, in place of those under drop. write is false when the entry
// stands as it is. The entry written keeps the one it replaces as its Was; an entry taken out stays, marked removed, for
// its Undo. An unchanged placement still writes when the session's entry is not only under its canonical key: the entry
// stays, under that key alone.
func (d *Draft) plan() (key string, keep *filing, drop []string, write bool) {
	key, drop = archiveread.RuntimeListID(d.key[0], d.key[1]), DirectionFilingKeys(d.records, d.key, d.canonical)
	switch {
	case d.Moves() && d.target != nil:
		keep = d.next.bare()
		if d.current != nil {
			keep.Was = d.current.bare()
		}
	case d.Moves(): // taken out: kept, marked, for its Undo
		keep = d.current.bare()
		keep.RemovedAt = &d.now
	case len(drop) == 0 || len(drop) == 1 && drop[0] == key:
		return key, nil, drop, false
	default:
		e := entries(d.records, d.canonical)[d.key].filing
		keep = &e
	}
	return key, keep, drop, true
}

// FilingReply is a write's answer: the conversations that lead the direction the book holds the session under now and
// held it under before (null: no entry), and whether that changed.
type FilingReply struct {
	direction, previous *string
	changed             bool
}

func (d *Draft) reply() FilingReply {
	lead := func(key string) *string {
		conversation, _ := d.ids.Filed(key)
		return &conversation
	}
	out := FilingReply{changed: d.Moves()}
	if d.target != nil {
		out.direction = lead(*d.target)
	}
	if d.current != nil {
		out.previous = lead(d.current.Direction)
	}
	return out
}

func (r FilingReply) Changed() bool { return r.changed }

func (r FilingReply) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Direction *string `json:"direction"`
		Previous  *string `json:"previous"`
		Changed   bool    `json:"changed"`
	}{r.direction, r.previous, r.changed})
}

// FilingLook lists computers for the limit's count. While frozen it asks none and notes those it lacks.
type FilingLook interface {
	Freeze()
	Thaw()
	MissingMachines() []string
	List(ctx context.Context, machine string)
}

// filingTries is how many times a write lets the book's lock go to ask a computer the book named meanwhile.
const filingTries = 4

// WriteFiling decides the filing of session key and saves it, both under the book's lock and from the book as it is
// then, so two writes never decide from a book the other changed. ids were read before it: nothing that answers the
// write is read once the write is saved. target is a direction by any of its names, "" for on its own, or nil to take the
// entry out, which decide is not asked about. decide refuses the write or puts it. The computers are never asked under
// the lock: decide counts with look as asked before it, and when the book names a computer not asked yet, the lock is let
// go, that computer asked, and the write decided again (after filingTries it counts with what it has, its stored parents
// for the rest). Copy-on-write keeps a failed save invisible even before the next lazy reload, which it also forces, as
// the other settings books do.
func WriteFiling[Refusal any](ctx context.Context, b Filings, ids supervisionstore.Identities, key [2]string, target *string,
	look FilingLook, decide func(*Draft) (*Refusal, error)) (FilingReply, *Refusal, error) {
	if b.st == nil {
		return FilingReply{}, nil, errors.New("no database")
	}
	for try := 1; ; try++ {
		reply, refusal, missing, err := writeFilingOnce(ctx, b, ids, key, target, look, decide, try < filingTries)
		if len(missing) == 0 {
			return reply, refusal, err
		}
		look.Thaw()
		for _, machine := range missing {
			look.List(ctx, machine)
		}
	}
}

// writeFilingOnce answers what is missing, having written nothing, while again allows another try.
func writeFilingOnce[Refusal any](ctx context.Context, b Filings, ids supervisionstore.Identities, key [2]string, target *string,
	look FilingLook, decide func(*Draft) (*Refusal, error), again bool) (_ FilingReply, _ *Refusal, missing []string, _ error) {
	now := time.Now().UTC()
	b.shelf.mu.Lock()
	defer b.shelf.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return FilingReply{}, nil, nil, err
	}
	d := draft(DirectionRecordsCopy(b.shelf.m), b.canonical, ids, key, target, now)
	if target != nil {
		look.Freeze()
		refusal, err := decide(d)
		if missing := look.MissingMachines(); len(missing) > 0 && again {
			return FilingReply{}, nil, missing, nil
		}
		if err != nil || refusal != nil {
			return FilingReply{}, refusal, nil, err
		}
	}
	at, keep, drop, write := d.plan()
	if !write {
		return d.reply(), nil, nil, nil
	}
	m := maps.Clone(b.shelf.m)
	for _, key := range drop {
		delete(m, key)
	}
	maps.DeleteFunc(m, func(_ string, f *filing) bool { // entries taken out long ago: their Undo is past
		return f != nil && f.RemovedAt != nil && now.Sub(*f.RemovedAt) > FilingRemovedKeep
	})
	m[at] = keep
	if err := b.save(ctx, m); err != nil {
		return FilingReply{}, nil, nil, err
	}
	return d.reply(), nil, nil, nil
}

func (b Filings) save(ctx context.Context, m map[string]*filing) error {
	if err := b.st.PutSetting(ctx, FilingsKey, m); err != nil {
		b.shelf.loaded = false
		return err
	}
	b.shelf.m = m
	return nil
}

// Drop removes a session's entries, under every id of its computer, and says whether there were any.
func (b Filings) Drop(ctx context.Context, machine, session string) (bool, error) {
	if b.st == nil {
		return false, errors.New("no database")
	}
	b.shelf.mu.Lock()
	defer b.shelf.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return false, err
	}
	keys := DirectionFilingKeys(DirectionRecordsCopy(b.shelf.m), [2]string{b.canonical(machine), session}, b.canonical)
	if len(keys) == 0 {
		return false, nil
	}
	m := maps.Clone(b.shelf.m)
	for _, key := range keys {
		delete(m, key)
	}
	return true, b.save(ctx, m)
}
