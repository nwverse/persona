package trust

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Use the real registry and disk editor. Only manager communication and
// the store are test doubles. Unexpected registry effects fail the test.
type unusedPorts struct {
	registry.Host[*proto.Machine, string]
	registry.MoveHost[*proto.Machine]
	registry.KeptHost[*proto.Machine]
	registry.EntryHost[*proto.Machine]
	registry.KeptRecoveryHost[*proto.Machine]
}
type roster struct {
	unusedPorts
	f *fixture
}

func (r roster) OwnerRoster() (assignment.Roster, bool) { return nil, false }
func (r roster) FleetClientsRefresh()                   {}
func (r roster) BroadcastMachines()                     { r.f.BroadcastMachines() }
func (r roster) KeeperRemove(_ context.Context, owner, id string) error {
	if owner != "manager" || !r.f.state.Leaving(id) || !r.f.state.Pending(id) {
		r.f.t.Fatalf("before keeper removal: owner=%s pending=%v leaving=%v", owner, r.f.state.Pending(id), r.f.state.Leaving(id))
	}
	return r.f.event("keeper")
}
func (r roster) CarrierManager() string                         { return "manager" }
func (r roster) ConnectionManager(c string) string              { return c }
func (r roster) InitialEntries() []registry.Entry               { return nil }
func (r roster) HubIdentity() (string, string)                  { return "hub", "hub" }
func (r roster) MachineID(m *proto.Machine) string              { return m.ID }
func (r roster) MachineKind(m *proto.Machine) string            { return m.Kind }
func (r roster) MachineSnapshot(m *proto.Machine) proto.Machine { return *m }
func (r roster) MachineOwnerOrCarrier(*proto.Machine) string    { return r.CarrierManager() }
func (r roster) WithMachineTrust(m *proto.Machine, kind string) {
	r.f.state.Decorate(m, kind, testLang)
}
func (r roster) MachineLeaving(id string) bool                             { return r.f.state.Leaving(id) }
func (r roster) ClearLeaving(id string)                                    { r.f.state.ClearLeaving(id) }
func (r roster) DevicesConfigChanged()                                     { r.f.DevicesConfigChanged() }
func (r roster) MeshTouch()                                                {}
func (r roster) Logf(string, ...any)                                       {}
func (r roster) KeepsList(string) bool                                     { return false }
func (r roster) ManagerConnected(string) bool                              { return true }
func (r roster) OwnsList(string) bool                                      { return false }
func (r roster) EntryStore() registry.SettingsStore                        { return nil }
func (r roster) OwnerStore() assignment.Store                              { return nil }
func (r roster) RetireShareMachine(context.Context, string) error          { return nil }
func (r roster) DiskMachines() []registry.Entry                            { return nil }
func (r roster) ManagerStatus(context.Context, string) (bool, bool, error) { return true, false, nil }
func (r roster) KeeperAway(error) bool                                     { return false }
func testLang() i18n.Lang                                                  { return i18n.Default }

func machines(t *testing.T, entries ...registry.Entry) (*fixture, Enrollment[*proto.Machine, string]) {
	t.Helper()
	f := &fixture{t: t}
	host := roster{f: f}
	reg := registry.New[*proto.Machine, string](host)
	reg.ReplaceConfigEntries(entries, true)
	for _, e := range entries {
		reg.AddRosterMachine(e.ID, &proto.Machine{ID: e.ID, Name: e.Name, Kind: e.Kind})
	}
	dir := t.TempDir()
	if entries == nil {
		entries = []registry.Entry{}
	}
	raw, err := json.Marshal(map[string]any{"machines": entries, "future_field": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	a := NewAccess(&f.state, &machineremove.RevokeBook{}, func(wireids.MachineID) devicewire.NodeUID { return "" })
	return f, New(a, reg, f, f, f, dir).Enrollment(host)
}

func names(s Enrollment[*proto.Machine, string]) Naming[*proto.Machine, string] {
	return s.trust.Naming(func(m *proto.Machine, name string) { m.Name = name }, func(context.Context, string) (bool, error) { return false, nil }, nil)
}

func listedName(s Enrollment[*proto.Machine, string], id string) string {
	for _, m := range s.trust.reg.MachineList() {
		if m.ID == id {
			return m.Name
		}
	}
	return ""
}

func TestKeeperFailureRestoresDeparture(t *testing.T) {
	f, s := machines(t)
	if err := s.trust.reg.ChangeKept(t.Context(), "id", "manager"); err != nil {
		t.Fatal(err)
	}
	f.state.mark("id", time.Now())
	f.fail = "keeper"
	err := s.trust.Reject(t.Context(), "id", "phone", "reject")
	if !errors.Is(err, errWrite) || f.state.Leaving("id") || !f.state.Pending("id") || s.trust.reg.KeptOwner("id") != "manager" {
		t.Fatalf("keeper failure lost the pending machine: %v", err)
	}
	f.check("keeper")
}

func TestRejectedEntryFailureAndRetry(t *testing.T) {
	for _, fail := range []string{"entry", "revoke", "forget"} {
		t.Run(fail, func(t *testing.T) {
			const id = "pending"
			f, s := machines(t, registry.Entry{ID: id, Kind: "link"})
			f.state.mark(id, time.Now())
			path := filepath.Join(s.trust.dir, "hub.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if fail == "entry" {
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			f.fail = fail
			err = s.trust.Reject(t.Context(), id, "phone", "reject")
			if err == nil || !f.state.Pending(id) || !s.trust.access.Blocked(id) {
				t.Fatalf("failure %v did not retain the pending block", err)
			}
			if fail == "entry" {
				f.check()
				if f.state.Leaving(id) || s.trust.reg.ConfigEntry(id) == nil {
					t.Fatal("entry failure did not roll back leaving")
				}
				if err := os.WriteFile(path, before, 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, errWrite) || !f.state.Leaving(id) || s.trust.reg.ConfigEntry(id) != nil {
					t.Fatalf("after deletion: %v", err)
				}
				if fail == "revoke" {
					f.check("config", "retire", "revoke")
				} else {
					f.check("config", "retire", "revoke", "close link", "forget")
				}
			}
			f.fail = ""
			f.events = nil
			if err := s.trust.Reject(t.Context(), id, "phone", "reject"); err != nil {
				t.Fatal(err)
			}
			want := []string{"retire", "revoke", "close link", "forget", "config", "audit reject", "broadcast"}
			if fail == "entry" {
				want = append([]string{"config"}, want...)
			}
			f.check(want...)
			if f.state.Pending(id) || !s.trust.access.Blocked(id) {
				t.Fatal("rejected machine returned while still reported")
			}
			f.state.FleetLeft(func(string) bool { return false })
			if f.state.Leaving(id) {
				t.Fatal("departure survived the manager report")
			}
		})
	}
}

func TestRenameRequiresOwnerAndTrustedIdentity(t *testing.T) {
	f, s := machines(t, registry.Entry{ID: "pc", Kind: "link", Name: "Desk"})
	n := names(s)
	deny := func(manager, code string) {
		t.Helper()
		_, err := n.RenameFromLink(t.Context(), manager, devicewire.Rename{MachineID: "pc", Name: "Mine"}, testLang)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != code {
			t.Fatalf("%s: got %v, want %s", manager, err, code)
		}
		if s.trust.reg.KnownEntry("pc").Name != "Desk" {
			t.Fatal("unauthorized rename")
		}
	}
	deny("other", devicewire.CodeNoDevice)
	f.fail = "load"
	if s.trust.Load(t.Context()) {
		t.Fatal("unreadable store")
	}
	deny("manager", devicewire.RenameCodePending)
	f.fail = ""
	if !s.trust.Load(t.Context()) {
		t.Fatal("could not recover")
	}
	f.state.MarkLeaving("pc")
	deny("manager", devicewire.RenameCodePending)
	f.state.ClearLeaving("pc")
	s.trust.access.book.Add(machineremove.RevocationRecord{MachineID: "pc"})
	deny("manager", "machine_revoked")
}

func TestPendingLimitAndAge(t *testing.T) {
	f, s := machines(t)
	now := time.Now()
	f.state.mark("old", now.Add(-24*time.Hour))
	f.state.mark("new", now.Add(-24*time.Hour+time.Nanosecond))
	f.state.mark("earlier", now.Add(-25*time.Hour))
	if got := f.state.due(now); !slices.Equal(got, []string{"earlier", "old"}) {
		t.Fatalf("due=%v", got)
	}
	_, _, err := s.ComputerFor(t.Context(), "", &httpauth.MachineAddRequest{ID: "fourth"}, true, "phone")
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Status() != 429 || refusal.Code() != "too_many_pending" {
		t.Fatalf("fourth computer: %v", err)
	}
	f.check()
	f.fail = "load"
	if s.trust.Load(t.Context()) || len(f.state.due(now)) != 0 || !s.trust.access.Blocked("another") {
		t.Fatal("expiry or access while unknown")
	}
}

// The admin page adds through the same function: confirmed (no trust row), in hub.json and the manager's.
func TestAdminAddUsesTheSameFunction(t *testing.T) {
	f, s := machines(t, registry.Entry{ID: "onb-own", Name: "Own", Kind: "link"})
	mc := registry.Entry{ID: "onb-b", Kind: httpauth.KindLink, Icon: "weird"}
	if err := s.Add(&mc, "admin"); err != nil {
		t.Fatal(err)
	}
	if mc.Name != "onb-b" || mc.Icon != "laptop" || s.trust.reg.ConfigEntry("onb-b") == nil || f.state.Pending("onb-b") {
		t.Fatalf("added %+v", mc)
	}
	b, _ := os.ReadFile(filepath.Join(s.trust.dir, "hub.json"))
	if !strings.Contains(string(b), `"onb-b"`) {
		t.Fatal("not in hub.json")
	}
	if err := s.Add(&mc, "admin"); err == nil || !strings.Contains(err.Error(), "已经有") {
		t.Fatalf("again: %v", err)
	}
}

// A computer that pairs with no name of its own is named after its system, once; a name it was given is kept.
func TestPairedComputerNamedAfterItsSystem(t *testing.T) {
	_, s := machines(t, registry.Entry{ID: "ren-a", Name: "A", Kind: "link", Icon: "desktop"}, registry.Entry{ID: "ren-b", Kind: "link"})
	n := names(s)
	n.NameAfterSystem(context.Background(), "ren-b", " 87K-itx ")
	n.NameAfterSystem(context.Background(), "ren-a", "Other")
	if listedName(s, "ren-b") != "87K-itx" || listedName(s, "ren-a") != "A" {
		t.Fatalf("ren-b %q ren-a %q", listedName(s, "ren-b"), listedName(s, "ren-a"))
	}
	n.NameAfterSystem(context.Background(), "ren-b", "Later")
	if listedName(s, "ren-b") != "87K-itx" {
		t.Fatal("named after its system again")
	}
}
