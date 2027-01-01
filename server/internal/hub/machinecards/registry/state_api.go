package registry

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
)

// ReservedOwner returns mid's durable pending owner reservation, if any.
func (s *service[M, C]) ReservedOwner(mid string) string { return s.devices.owners.Reservation(mid) }

// KeptOwner returns the manager whose own list keeps mid.
func (s *service[M, C]) KeptOwner(mid string) string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.kept[mid]
}

// KeptIDs returns an independent list of kept machine ids.
func (s *service[M, C]) KeptIDs() []string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.kept))
	for id := range d.kept {
		out = append(out, id)
	}
	return out
}

// KeptSnapshot returns an independent machine -> keeper copy.
func (s *service[M, C]) KeptSnapshot() map[string]string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneStrings(d.kept)
}

// LeftSnapshot returns an independent removed-from-keeper note copy.
func (s *service[M, C]) LeftSnapshot() map[string]string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneStrings(d.left)
}

// setKeptRecord publishes one kept/left record after its durable write.
func (s *service[M, C]) setKeptRecord(mid, owner string) {
	d := &s.devices
	d.mu.Lock()
	if d.kept == nil {
		d.kept = map[string]string{}
	}
	if owner == "" {
		delete(d.kept, mid)
	} else {
		d.kept[mid] = owner
	}
	d.mu.Unlock()
}
func (s *service[M, C]) setLeftRecord(mid, owner string) {
	d := &s.devices
	d.mu.Lock()
	if d.left == nil {
		d.left = map[string]string{}
	}
	if owner == "" {
		delete(d.left, mid)
	} else {
		d.left[mid] = owner
	}
	d.mu.Unlock()
}
func (s *service[M, C]) replaceKeptRecords(kept, left map[string]string) {
	d := &s.devices
	d.mu.Lock()
	d.kept = cloneStrings(kept)
	d.left = cloneStrings(left)
	d.mu.Unlock()
}
func (s *service[M, C]) KeptReadState() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.keptRead
}
func (s *service[M, C]) setKeptRead(v bool) {
	d := &s.devices
	d.mu.Lock()
	d.keptRead = v
	d.mu.Unlock()
}

// LeftOwner returns one removed-from-keeper note.
func (s *service[M, C]) LeftOwner(mid string) string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.left[mid]
}
func (s *service[M, C]) FleetReady() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fleetReady
}

// ConfigEntries returns independent live hub.json entries.
func (s *service[M, C]) ConfigEntries() []Entry {
	d := &s.devices
	d.mu.Lock()
	if d.started {
		out := append([]Entry(nil), d.entries...)
		d.mu.Unlock()
		return out
	}
	d.mu.Unlock()
	return append([]Entry(nil), s.host.InitialEntries()...)
}
func (s *service[M, C]) Started() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.started
}
func (s *service[M, C]) SetStarted(v bool) {
	d := &s.devices
	d.mu.Lock()
	d.started = v
	d.mu.Unlock()
}

// ConfigEntry returns the configured entry with id, applying the same
// pre-start hub.json fallback as ConfigEntries. The pointer is an independent
// copy and may be edited without publishing a partial state change.
func (s *service[M, C]) ConfigEntry(id string) *Entry {
	for _, mc := range s.ConfigEntries() {
		if mc.ID == id {
			copy := mc
			return &copy
		}
	}
	return nil
}

// ReplaceConfigEntries publishes the initial live entry set and started flag together.
func (s *service[M, C]) ReplaceConfigEntries(entries []Entry, started bool) {
	d := &s.devices
	d.mu.Lock()
	d.entries = append([]Entry(nil), entries...)
	d.started = started
	d.mu.Unlock()
}

// SetConfigEntries replaces only the staged entry list.
func (s *service[M, C]) SetConfigEntries(entries []Entry) {
	d := &s.devices
	d.mu.Lock()
	d.entries = append([]Entry(nil), entries...)
	d.mu.Unlock()
}
func (s *service[M, C]) AddedLiveEntries(configured []Entry) []Entry {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.started {
		return nil
	}
	var out []Entry
	for _, e := range d.entries {
		if !containsEntry(configured, e.ID) {
			out = append(out, e)
		}
	}
	return out
}
func containsEntry(list []Entry, id string) bool {
	for _, e := range list {
		if e.ID == id {
			return true
		}
	}
	return false
}

// AbsorbedSnapshot returns alias -> canonical ids.
func (s *service[M, C]) AbsorbedSnapshot() map[string]string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneStrings(d.absorbed)
}
func (s *service[M, C]) SetAbsorbed(v map[string]string) {
	d := &s.devices
	d.mu.Lock()
	d.absorbed = cloneStrings(v)
	d.mu.Unlock()
}
func (s *service[M, C]) ReachSnapshot() map[string]map[string]devicewire.RecMachine {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]map[string]devicewire.RecMachine{}
	for owner, list := range d.recEntries {
		out[owner] = map[string]devicewire.RecMachine{}
		for _, e := range list {
			out[owner][e.ID] = e
		}
	}
	return out
}

func (s *service[M, C]) OwnListHeld(owner string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ownListHeld[owner]
}
func (s *service[M, C]) SetOwnListHeld(owner string, v bool) {
	d := &s.devices
	d.mu.Lock()
	if d.ownListHeld == nil {
		d.ownListHeld = map[string]bool{}
	}
	d.ownListHeld[owner] = v
	d.mu.Unlock()
}

// LastNamedState returns the report-name set and whether one was recorded.
func (s *service[M, C]) LastNamedState(owner string) (map[string]bool, bool) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	named, ok := d.lastNamed[owner]
	return cloneBools(named), ok
}
func (s *service[M, C]) SetLastNamed(owner string, v map[string]bool) {
	d := &s.devices
	d.mu.Lock()
	if d.lastNamed == nil {
		d.lastNamed = map[string]map[string]bool{}
	}
	d.lastNamed[owner] = cloneBools(v)
	d.mu.Unlock()
}
func (s *service[M, C]) ReportedReadState() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reportedRead
}
func (s *service[M, C]) SetReportedRead(v bool) {
	d := &s.devices
	d.mu.Lock()
	d.reportedRead = v
	d.mu.Unlock()
}
func (s *service[M, C]) WarmUntil() time.Time {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.warmUntil
}
func (s *service[M, C]) SetWarmUntil(v time.Time) {
	d := &s.devices
	d.mu.Lock()
	d.warmUntil = v
	d.mu.Unlock()
}
func (s *service[M, C]) SetFleetReady(v bool) {
	d := &s.devices
	d.mu.Lock()
	d.fleetReady = v
	d.mu.Unlock()
}

func (s *service[M, C]) UpOpen(owner string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.upOpen[owner]
}
func (s *service[M, C]) Fresh(owner string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fresh[owner]
}
func (s *service[M, C]) Conns(owner string) int64 { return s.DeviceGeneration(owner) }

// ReplaceConnectionGenerations publishes test connection generations.
func (s *service[M, C]) ReplaceConnectionGenerations(conns map[string]int64) {
	d := &s.devices
	d.mu.Lock()
	d.conns = make(map[string]int64, len(conns))
	for owner, generation := range conns {
		d.conns[owner] = generation
	}
	d.mu.Unlock()
}

// ManagerReportState returns the atomic readiness/report bookkeeping pair.
func (s *service[M, C]) ManagerReportState(owner string) (open, reported bool) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.upOpen[owner], d.reportedSince[owner]
}

func (s *service[M, C]) ConfigDue() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.due
}
func (s *service[M, C]) NodeUpdateDueFlag() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.nodeUpdateDue
}
func (s *service[M, C]) ReportedDeferredFlag() bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reportedDeferred
}

// MachineEntriesSettled waits for the serialized report save and reports
// whether another write is still due.
func (s *service[M, C]) MachineEntriesSettled() bool {
	d := &s.devices
	d.reportedSave.Lock()
	defer d.reportedSave.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.reportedDue
}

func (s *service[M, C]) TransportOwner(id string) string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.transportOwners[id]
}

// AssignmentSource supplies the stored table and the roster used to filter it.
// The bool reports whether the hub uses a custom carrier.
type AssignmentSource interface {
	OwnerStore() assignment.Store
	OwnerRoster() (assignment.Roster, bool)
}

// AssignedIDs returns a copy of the explicitly assigned machine IDs.
func (s *service[M, C]) AssignedIDs() []string { return s.devices.owners.MachineIDs() }

// LoadOwners serializes a startup restore with ownership changes.
func (s *service[M, C]) LoadOwners(ctx context.Context, source AssignmentSource) error {
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	return s.loadOwners(ctx, source)
}

func (s *service[M, C]) loadOwners(ctx context.Context, source AssignmentSource) error {
	roster, custom := source.OwnerRoster()
	cleanupErr, readErr := s.devices.owners.Restore(ctx, source.OwnerStore(), custom, roster)
	if readErr != nil {
		s.moveHost().Logf("managers: which manager carries which machine: %v", readErr)
		return readErr
	}
	if cleanupErr != nil {
		s.moveHost().Logf("managers: which manager carries which machine: %v", cleanupErr)
	}
	return nil
}

func cloneStrings(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
func cloneBools(in map[string]bool) map[string]bool {
	if in == nil {
		return nil
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ReviewMachineIDs returns the union used by review ownership filtering.
func (s *service[M, C]) ReviewMachineIDs() []string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := map[string]struct{}{}
	for _, mc := range d.entries {
		seen[mc.ID] = struct{}{}
	}
	for _, mid := range s.AssignedIDs() {
		seen[mid] = struct{}{}
	}
	for mid := range d.kept {
		seen[mid] = struct{}{}
	}
	for mid := range d.transportOwners {
		seen[mid] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return out
}

// QueueConfig coalesces manager config pushes.
func (s *service[M, C]) QueueConfig(checkNodes bool, after func(checkNodes bool)) {
	d := &s.devices
	d.mu.Lock()
	d.nodeUpdateDue = d.nodeUpdateDue || checkNodes
	if d.due {
		d.mu.Unlock()
		return
	}
	d.due = true
	d.mu.Unlock()
	time.AfterFunc(200*time.Millisecond, func() {
		d.mu.Lock()
		d.due = false
		check := d.nodeUpdateDue
		d.nodeUpdateDue = false
		d.mu.Unlock()
		after(check)
	})
}

// WaitReadiness decides whether a call may wait for owner's first report.
func (s *service[M, C]) WaitReadiness(owner string, now time.Time) (wait bool, up <-chan struct{}, until time.Time) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.upOpen[owner] {
		return false, nil, time.Time{}
	}
	if d.reportedSince[owner] || !now.Before(d.warmUntil) {
		return false, nil, time.Time{}
	}
	return true, reportUpChanLocked(d, owner), d.warmUntil
}

// WithNodeFeatures takes a fresh policy reading on each turn. A queued push
// cannot overwrite a later change with a snapshot taken before it got the lock.
func (s *service[M, C]) WithNodeFeatures(parent context.Context, read func(context.Context) (features, disabled []string, ok bool), send func(context.Context, []string)) {
	d := &s.devices
	d.nodeFeaturesMu.Lock()
	defer d.nodeFeaturesMu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	features, disabled, ok := read(ctx)
	if !ok || slices.Equal(d.nodeFeaturesDisabled, disabled) {
		return
	}
	d.nodeFeaturesDisabled = slices.Clone(disabled)
	send(ctx, features)
}

// EditConfigEntry publishes the edited value without lending out the live slot.
func (s *service[M, C]) EditConfigEntry(id string, edit func(*Entry)) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.entries {
		if d.entries[i].ID == id {
			entry := d.entries[i]
			edit(&entry)
			d.entries[i] = entry
		}
	}
}

// MarkKeeperWarnedOld says whether the warning was already recorded.
func (s *service[M, C]) MarkKeeperWarnedOld(id string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.warnedOld == nil {
		d.warnedOld = map[string]bool{}
	}
	said := d.warnedOld[id]
	d.warnedOld[id] = true
	return said
}

// AbsorbedTarget resolves one absorbed alias.
func (s *service[M, C]) AbsorbedTarget(id string) string {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.absorbed[id]
}

// StagedEntries returns an independent copy of the entries published to managers.
// Unlike ConfigEntries it does not apply the pre-start fallback to hub.json.
func (s *service[M, C]) StagedEntries() []Entry {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Entry(nil), d.entries...)
}

// SentBytes returns an independent copy of the last config sent to owner.
func (s *service[M, C]) SentBytes(owner string) []byte {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]byte(nil), d.sent[owner]...)
}

// ReplaceUpOpen replaces the manager readiness set.
func (s *service[M, C]) ReplaceUpOpen(open map[string]bool) {
	d := &s.devices
	d.mu.Lock()
	d.upOpen = cloneBools(open)
	d.mu.Unlock()
}

// ReplaceOwnListHeld replaces the managers reporting an owned list.
func (s *service[M, C]) ReplaceOwnListHeld(held map[string]bool) {
	d := &s.devices
	d.mu.Lock()
	d.ownListHeld = cloneBools(held)
	d.mu.Unlock()
}

// ReplaceLastNamed replaces all manager report-name sets.
func (s *service[M, C]) ReplaceLastNamed(named map[string]map[string]bool) {
	d := &s.devices
	d.mu.Lock()
	d.lastNamed = make(map[string]map[string]bool, len(named))
	for owner, ids := range named {
		d.lastNamed[owner] = cloneBools(ids)
	}
	d.mu.Unlock()
}

// HasUpChannel reports whether owner has a readiness channel.
func (s *service[M, C]) HasUpChannel(owner string) bool {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.up[owner] != nil
}

// ReplaceFresh replaces the new-connection generation set.
func (s *service[M, C]) ReplaceFresh(fresh map[string]bool) {
	d := &s.devices
	d.mu.Lock()
	d.fresh = cloneBools(fresh)
	d.mu.Unlock()
}

// ReportedSnapshot returns an independent manager -> machine report copy.
func (s *service[M, C]) ReportedSnapshot() ReportedMachines {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneReports(d.reported)
}

func cloneReports(reports ReportedMachines) ReportedMachines {
	out := make(ReportedMachines, len(reports))
	for owner, machines := range reports {
		out[owner] = make(map[string]ReportedEntry, len(machines))
		for id, entry := range machines {
			entry.Cfg = append(json.RawMessage(nil), entry.Cfg...)
			out[owner][id] = entry
		}
	}
	return out
}

// ReplaceReported publishes recovered reported-machine state and its read flag.
func (s *service[M, C]) ReplaceReported(reported ReportedMachines, read bool) {
	d := &s.devices
	d.mu.Lock()
	d.reported = cloneReports(reported)
	d.reportedRead = read
	d.mu.Unlock()
}

// PutMachine publishes one id -> runtime machine entry.
func (s *service[M, C]) PutMachine(id string, m M) {
	s.fleet.mu.Lock()
	if s.fleet.byID == nil {
		s.fleet.byID = map[string]M{}
	}
	s.fleet.byID[id] = m
	s.fleet.mu.Unlock()
}
func (s *service[M, C]) RemoveMachineID(id string) {
	s.fleet.mu.Lock()
	delete(s.fleet.byID, id)
	s.fleet.mu.Unlock()
}
func (s *service[M, C]) ReplaceRosterIndex(index map[string]M) {
	s.fleet.mu.Lock()
	s.fleet.byID = cloneIndex(index)
	s.fleet.mu.Unlock()
}
func (s *service[M, C]) ReplaceRosterOrder(order []M) {
	s.fleet.mu.Lock()
	s.fleet.machines = slices.Clone(order)
	s.fleet.mu.Unlock()
}
func (s *service[M, C]) ReplaceRoster(order []M, index map[string]M) {
	s.fleet.mu.Lock()
	s.fleet.machines = slices.Clone(order)
	s.fleet.byID = cloneIndex(index)
	s.fleet.mu.Unlock()
}
func (s *service[M, C]) AddMachines(machines ...M) {
	s.fleet.mu.Lock()
	s.fleet.machines = append(s.fleet.machines, machines...)
	s.fleet.mu.Unlock()
}

// SetRosterMachine replaces a single-machine roster generation atomically.
func (s *service[M, C]) SetRosterMachine(id string, m M) {
	s.fleet.mu.Lock()
	s.fleet.machines = []M{m}
	clear(s.fleet.byID)
	if s.fleet.byID == nil {
		s.fleet.byID = map[string]M{}
	}
	s.fleet.byID[id] = m
	s.fleet.mu.Unlock()
}

// AddRosterMachine appends m and publishes its id in one roster transaction.
func (s *service[M, C]) AddRosterMachine(id string, m M) {
	s.fleet.mu.Lock()
	s.fleet.machines = append(s.fleet.machines, m)
	if s.fleet.byID == nil {
		s.fleet.byID = map[string]M{}
	}
	s.fleet.byID[id] = m
	s.fleet.mu.Unlock()
}
