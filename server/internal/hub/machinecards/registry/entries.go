package registry

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/keptentry"
)

const MachineEntriesKey = "hub.machine_entries"
const MachineEntriesSeenEvery = 10 * time.Minute

const machineEntriesDelay = time.Second

type reportedMachines = ReportedMachines

type EntryHost[M any] interface {
	EntryStore() SettingsStore
	Logf(format string, args ...any)
	RosterHas(ctx context.Context, id string) (has, sure bool)
	HasManagerStore() bool
	EntryWritePermit(ctx context.Context, deferred func()) (release func(), proceed bool)
	GoEntrySave(fn func())
	MachineSeen(m M, now time.Time) (id, owner string, at time.Time, ok bool)
}

// loadMachineEntries reads what the managers last reported (startDevices). Unreadable: nothing until they report, and
// it is read again before the next write, which would otherwise drop the managers that did not report since. A failed
// read also leaves reportedRead false: an earlier partial/degraded snapshot is not safe to write back.
func (s *service[M, C]) LoadMachineEntries(ctx context.Context) error {
	h := s.host.(EntryHost[M])
	d := &s.devices
	d.reportedSave.Lock()
	defer d.reportedSave.Unlock()
	if h.EntryStore() == nil {
		return nil
	}
	kept, err := s.readMachineEntries(ctx)
	if err != nil {
		h.Logf("machines: what the managers last reported: %v", err)
		d.mu.Lock()
		d.reportedRead = false
		d.mu.Unlock()
		return err
	}
	d.mu.Lock()
	mergeReportedLocked(d, kept)
	d.reportedRead = true
	d.mu.Unlock()
	return nil
}

// readMachineEntries is what the setting holds, without the machines the hub hands no manager now and the managers the
// roster no longer has (dropped while the hub was stopped). An error is the database's: a value that does not read is
// logged and taken as none (a later build's, say), so it does not hold up every write after it.
func (s *service[M, C]) readMachineEntries(ctx context.Context) (reportedMachines, error) {
	h := s.host.(EntryHost[M])
	var raw json.RawMessage
	if _, err := h.EntryStore().Setting(ctx, MachineEntriesKey, &raw); err != nil {
		return nil, err
	}
	var kept reportedMachines
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &kept); err != nil {
			h.Logf("machines: what the managers last reported does not read, starting afresh: %v", err)
			kept = nil
		}
	}
	handed := map[string]bool{}
	for _, mc := range s.KnownEntries() {
		handed[mc.ID] = true
	}
	roster := h.HasManagerStore() // without one (tests) the roster is not known: none is dropped
	for owner, list := range kept {
		if has, sure := h.RosterHas(ctx, owner); roster && sure && !has {
			delete(kept, owner)
			continue
		}
		for mid := range list {
			if !handed[mid] {
				delete(list, mid)
			}
		}
	}
	return kept, nil
}

// mergeReportedLocked takes from kept what the hub has not heard since: the managers that did not report since (their
// own report is all they have), machine by machine (a move or a removal may have handed one of them an entry
// meanwhile), but the managers and machines removed since; d.mu is held.
func mergeReportedLocked[C comparable](d *deviceState[C], kept reportedMachines) {
	if d.reported == nil {
		d.reported = reportedMachines{}
	}
	for id, list := range kept {
		if d.reportedSince[id] || d.reportedForgot[id] {
			continue
		}
		for mid, e := range list {
			if d.entriesForgot[mid] {
				continue
			}
			if d.reported[id] == nil {
				d.reported[id] = map[string]reportedEntry{}
			}
			if _, has := d.reported[id][mid]; !has {
				d.reported[id][mid] = e
			}
		}
	}
}

// reportedEntryOf is machine mid as manager owner last reported it.
func (s *service[M, C]) ReportedEntryOf(owner, mid string) (reportedEntry, bool) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.reported[owner][mid]
	e.Cfg = slices.Clone(e.Cfg)
	return e, ok
}

// takeMachineEntriesFor keeps what manager owner reports of its own machines (applyDeviceReport): every entry it
// has, from the report's entries and, for one it connects, its state; an id the hub does not hand it is refused and
// logged the first time it names it.
func (s *service[M, C]) TakeMachineEntriesFor(owner string, generation int64, st devicewire.States) {
	h := s.host.(EntryHost[M])
	states := map[string]devicewire.State{}
	cfgs := map[string]json.RawMessage{}
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, s := range st.Machines {
		if id := s.Machine.ID; id != "" && !s.Derived { // a mesh member's machine is no entry of its own
			if _, ok := states[id]; !ok {
				states[id] = s
			}
			add(id)
		}
	}
	for _, e := range st.Entries {
		if _, ok := cfgs[e.ID]; !ok && e.ID != "" {
			cfgs[e.ID] = e.Cfg
		}
		add(e.ID)
	}
	handed := map[string]Entry{}
	for _, mc := range s.KnownEntries() { // hub.json's and those their managers keep (machines_kept.go)
		handed[mc.ID] = mc
	}
	next := map[string]reportedEntry{}
	var refused []string
	unrecorded := map[string]bool{} // refused, and no entry of anyone's: in owner's own list alone (machines_kept.go keepOwnListed)
	for _, id := range ids {
		mc, ok := handed[id]
		if !ok || s.EntryOwner(id) != owner {
			refused = append(refused, id)
			unrecorded[id] = !ok
			continue
		}
		src := cfgs[id]
		if keptentry.Of(src, id) == nil {
			src = states[id].Config
		}
		if keptentry.Of(src, id) == nil {
			src, _ = json.Marshal(mc)
		}
		e := reportedEntry{Cfg: keptentry.Of(src, id), Tailcat: keptentry.HasTailcat(src)}
		if s, ok := states[id]; ok {
			e.Info, e.LastSeen = s.Info, s.Machine.LastSeen
		}
		next[id] = e
	}

	d := &s.devices
	d.mu.Lock()
	if d.conns[owner] != generation || d.reportedForgot[owner] {
		d.mu.Unlock()
		return
	}
	prev := d.reported[owner]
	changed := prev == nil || len(prev) != len(next)
	for id, e := range next {
		p, had := prev[id]
		if e.Info.Hostname == "" && e.Info.Version == "" { // not described now (offline, absorbed): as last seen
			e.Info = p.Info
		}
		if p.LastSeen.After(e.LastSeen) {
			e.LastSeen = p.LastSeen
		}
		if !had || !sameReported(p, e) {
			changed = true
		}
		next[id] = e
	}
	if d.reported == nil {
		d.reported = reportedMachines{}
	}
	for mid, k := range d.kept { // a kept machine its report lacks (its list does not read): as last reported
		if k == owner {
			if _, has := next[mid]; !has {
				if p, had := prev[mid]; had {
					next[mid] = p
				}
			}
		}
	}
	d.reported[owner] = next
	if d.reportedSince == nil {
		d.reportedSince = map[string]bool{}
	}
	d.reportedSince[owner] = true
	due := changed || time.Since(d.reportedSaved) > MachineEntriesSeenEvery
	was := d.refused[owner]
	now := map[string]bool{}
	var fresh []string
	for _, id := range refused {
		now[id] = true
		if !was[id] {
			fresh = append(fresh, id)
		}
	}
	if d.refused == nil {
		d.refused = map[string]map[string]bool{}
	}
	d.refused[owner] = now
	d.mu.Unlock()
	for _, id := range fresh {
		if unrecorded[id] {
			h.Logf("machines: [%s] %s's report names it, but the hub has no record of it (it is in that manager's own list alone): not kept", id, owner)
			continue
		}
		h.Logf("machines: [%s] %s's report names it, but it is not that manager's machine now (moved or removed): not kept", id, owner)
	}
	if due {
		s.MachineEntriesChanged()
	}
}

// sameReported: a and b differ at most in when the machine was last seen.
func sameReported(a, b reportedEntry) bool {
	a.LastSeen, b.LastSeen = time.Time{}, time.Time{}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// seedMachineEntry is what the hub shows of a machine it just put to manager o (machines_kept.go), until o reports it.
func (s *service[M, C]) SeedMachineEntry(o, mid string, entry json.RawMessage) {
	cfg := keptentry.Of(entry, mid)
	if cfg == nil {
		return
	}
	d := &s.devices
	d.mu.Lock()
	if d.reported == nil {
		d.reported = reportedMachines{}
	}
	if d.reported[o] == nil {
		d.reported[o] = map[string]reportedEntry{}
	}
	e := d.reported[o][mid]
	e.Cfg, e.Tailcat = cfg, keptentry.HasTailcat(entry)
	d.reported[o][mid] = e
	d.mu.Unlock()
	s.MachineEntriesChanged()
}

// forgetMachineEntry drops machine mid from what the managers reported: its entry was removed.
func (s *service[M, C]) forgetMachineEntry(mid string) {
	d := &s.devices
	d.mu.Lock()
	if d.entriesForgot == nil {
		d.entriesForgot = map[string]bool{}
	}
	d.entriesForgot[mid] = true
	for _, list := range d.reported {
		delete(list, mid)
	}
	d.mu.Unlock()
	s.MachineEntriesChanged()
}

// handMachineEntry moves what manager from last reported of machine mid to manager to, which carries it now: shown
// as last reported until to reports it, a restart meanwhile included.
func (s *service[M, C]) handMachineEntry(mid, from, to string) {
	d := &s.devices
	d.mu.Lock()
	e, ok := d.reported[from][mid]
	if ok {
		delete(d.reported[from], mid)
		if d.reported[to] == nil {
			d.reported[to] = map[string]reportedEntry{}
		}
		if _, has := d.reported[to][mid]; !has {
			d.reported[to][mid] = e
		}
	}
	d.mu.Unlock()
	if ok {
		s.MachineEntriesChanged()
	}
}

// forgetMachineEntries drops what manager id reported: it was removed from the roster. Its machines, back with the
// carrier (releaseMachines), keep what it reported of them until the carrier reports them.
func (s *service[M, C]) ForgetMachineEntries(id string) {
	d := &s.devices
	d.mu.Lock()
	var mids []string
	for mid := range d.reported[id] {
		mids = append(mids, mid)
	}
	d.mu.Unlock()
	owners := map[string]string{}
	for _, mid := range mids {
		owners[mid] = s.EntryOwner(mid)
	}
	d.mu.Lock()
	for mid, e := range d.reported[id] {
		o := owners[mid]
		if o == "" || o == id {
			continue
		}
		if d.reported[o] == nil {
			d.reported[o] = map[string]reportedEntry{}
		}
		if _, has := d.reported[o][mid]; !has {
			d.reported[o][mid] = e
		}
	}
	if d.reportedForgot == nil {
		d.reportedForgot = map[string]bool{}
	}
	d.reportedForgot[id] = true
	delete(d.reported, id)
	delete(d.refused, id)
	delete(d.recEntries, id)
	d.mu.Unlock()
	s.MachineEntriesChanged()
}

// machineEntriesChanged writes what the managers reported a moment from now: one write for a burst of reports.
func (s *service[M, C]) MachineEntriesChanged() {
	h := s.host.(EntryHost[M])
	if h.EntryStore() == nil {
		return
	}
	d := &s.devices
	d.mu.Lock()
	if d.reportedDue {
		d.mu.Unlock()
		return
	}
	d.reportedDue = true
	d.mu.Unlock()
	time.AfterFunc(machineEntriesDelay, func() {
		d.reportedSave.Lock() // due until it writes: a report meanwhile is in this write
		defer d.reportedSave.Unlock()
		d.mu.Lock()
		d.reportedDue = false
		d.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s.writeMachineEntries(ctx)
	})
}

// saveMachineEntries writes what the managers reported, each machine last seen as the hub saw it last (the session
// lists it got since a report count too). One write at a time, each with what is there as it starts. While the
// setting has not been read (that failed at start) it is read first, so the managers that did not report since stay;
// still unreadable, nothing is written.
func (s *service[M, C]) SaveMachineEntries(ctx context.Context) {
	h := s.host.(EntryHost[M])
	if h.EntryStore() == nil {
		return
	}
	d := &s.devices
	d.reportedSave.Lock()
	defer d.reportedSave.Unlock()
	// A handover can time out while a background write holds the lock. Do not start another write when it is released.
	if ctx.Err() != nil {
		return
	}
	s.writeMachineEntries(ctx)
}

// writeMachineEntries is saveMachineEntries with d.reportedSave held.
func (s *service[M, C]) writeMachineEntries(ctx context.Context) {
	h := s.host.(EntryHost[M])
	d := &s.devices
	release, proceed := h.EntryWritePermit(ctx, func() {
		d.mu.Lock()
		d.reportedDeferred = true
		d.mu.Unlock()
	})
	if !proceed {
		return
	}
	defer release()
	d.mu.Lock()
	if !d.keptRead {
		// An entries read with the kept list unknown filtered those machines out. Never write that partial map back;
		// the trust loop or the next kept-list recovery schedules the write after both records are known.
		d.reportedSaved = time.Now()
		d.mu.Unlock()
		return
	}
	read := d.reportedRead
	d.mu.Unlock()
	if !read {
		kept, err := s.readMachineEntries(ctx)
		if err != nil {
			h.Logf("machines: what the managers last reported, not written: %v", err)
			d.mu.Lock()
			d.reportedSaved = time.Now() // tried again with the next change, not with every report
			d.mu.Unlock()
			return
		}
		d.mu.Lock()
		mergeReportedLocked(d, kept)
		d.reportedRead = true
		d.mu.Unlock()
	}
	type seenBy struct {
		owner string
		at    time.Time
	}
	seen := map[string]seenBy{}
	now := time.Now().UTC()
	for _, m := range s.MachinesNow() {
		if id, owner, at, ok := h.MachineSeen(m, now); ok {
			seen[id] = seenBy{owner, at}
		}
	}
	d.mu.Lock()
	out := make(reportedMachines, len(d.reported))
	for owner, list := range d.reported {
		kept := make(map[string]reportedEntry, len(list))
		for mid, e := range list {
			if s, ok := seen[mid]; ok && s.owner == owner && s.at.After(e.LastSeen) {
				e.LastSeen = s.at
				list[mid] = e
			}
			kept[mid] = e
		}
		out[owner] = kept
	}
	d.mu.Unlock()
	err := h.EntryStore().PutSetting(ctx, MachineEntriesKey, out)
	if err != nil {
		// Tried again with the next change, or MachineEntriesSeenEvery on: not with every report meanwhile.
		h.Logf("machines: what the managers last reported, not written: %v", err)
	}
	d.mu.Lock()
	d.reportedSaved = time.Now()
	d.mu.Unlock()
}

// resumeMachineEntries writes machine entries whose save was deferred by a
// snapshot's pause (quiesce.go).
func (s *service[M, C]) ResumeMachineEntries() {
	h := s.host.(EntryHost[M])
	if h.EntryStore() == nil {
		return
	}
	d := &s.devices
	d.mu.Lock()
	deferred := d.reportedDeferred
	d.reportedDeferred = false
	d.mu.Unlock()
	if !deferred {
		return
	}
	h.GoEntrySave(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s.SaveMachineEntries(ctx)
	})
}
