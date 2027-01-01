package registry

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type reportTestHost struct {
	Host[string, *busConnStub]
	knownCalls int
	known      func(id string) bool
}

func (h *reportTestHost) HasKnownEntry(id string) bool {
	h.knownCalls++
	return h.known(id)
}
func (h *reportTestHost) CarrierManager() string { return "carrier" }
func (h *reportTestHost) ConfigNameKind(id, name, kind string, derived bool) (string, string) {
	return name, kind
}
func (h *reportTestHost) NewReportMachine(s devicewire.State) string { return s.Machine.ID }
func (h *reportTestHost) UpdateReportMachine(owner string, m string, s devicewire.State, name, kind string, now time.Time, current func() bool) (ReportMachineUpdate, bool) {
	return ReportMachineUpdate{}, true
}
func (h *reportTestHost) MarkReportMachineGone(m string, owner string, current func() bool) (ResourceCloser, bool) {
	return nil, false
}
func (h *reportTestHost) MachineManaged(m string) bool                          { return true }
func (h *reportTestHost) MachineOwnerOrCarrier(m string) string                 { return "other-manager" }
func (h *reportTestHost) MachineID(m string) string                             { return m }
func (h *reportTestHost) ManagerReadChanged()                                   {}
func (h *reportTestHost) OwnsList(owner string) bool                            { return false }
func (h *reportTestHost) FleetLeft(keep func(id string) bool)                   {}
func (h *reportTestHost) WatchAgain(order []string)                             {}
func (h *reportTestHost) ConnectionEndedIf(m, why string, current func() bool)  {}
func (h *reportTestHost) OfflineReason() string                                 { return "offline" }
func (h *reportTestHost) BroadcastMachines()                                    {}
func (h *reportTestHost) SessionsChanged(m string)                              {}
func (h *reportTestHost) FSWatchReconnected(m string, fresh bool)               {}
func (h *reportTestHost) DevicesConfigChanged()                                 {}
func (h *reportTestHost) EntryStore() SettingsStore                             { return nil }
func (h *reportTestHost) Logf(format string, args ...any)                       {}
func (h *reportTestHost) KnownEntries() []Entry                                 { return nil }
func (h *reportTestHost) RosterHas(ctx context.Context, id string) (bool, bool) { return true, true }
func (h *reportTestHost) HasManagerStore() bool                                 { return false }
func (h *reportTestHost) EntryWritePermit(ctx context.Context, deferred func()) (func(), bool) {
	return func() {}, true
}
func (h *reportTestHost) GoEntrySave(fn func()) {}
func (h *reportTestHost) MachineSeen(m string, now time.Time) (id, owner string, at time.Time, ok bool) {
	return "", "", time.Time{}, false
}

// TestReportKnownEntryReadIsStableAcrossConcurrentAdd reproduces the old
// two-read bypass: the first lookup says unknown, a concurrent add makes the
// same id known to another owner, and the second lookup used to admit it.
func TestReportKnownEntryReadIsStableAcrossConcurrentAdd(t *testing.T) {
	h := &reportTestHost{}
	s := New[string, *busConnStub](h)
	calls := 0
	h.known = func(id string) bool {
		calls++
		if calls == 1 {
			return false
		}
		// Simulate the concurrent durable/config add between the two old reads.
		s.setKeptRecord(id, "other-manager")
		return true
	}
	s.ReplaceConfigEntries(nil, true)
	s.devices.conns = map[string]int64{"manager-a": 1}
	st := devicewire.States{Machines: []devicewire.State{{Machine: proto.Machine{ID: "box"}}}}
	s.ApplyDeviceReport("manager-a", 1, st, h)
	if got := s.MachineByID("box"); got != "" {
		t.Fatalf("non-owner report admitted %q through changing known reads", got)
	}
	if calls != 1 {
		t.Fatalf("HasKnownEntry called %d times for one report machine, want exactly one", calls)
	}
}
