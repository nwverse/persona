package trust

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards/trust/truststore"
)

var errWrite = errors.New("write failed")

type fixture struct {
	t      *testing.T
	state  State
	events []string
	fail   string
}

func (f *fixture) event(name string) error {
	f.t.Helper()
	if !f.state.mu.TryLock() {
		f.t.Fatalf("%s inside state lock", name)
	}
	f.state.mu.Unlock()
	if !f.state.change.TryLock() {
		f.t.Fatalf("%s inside change lock", name)
	}
	f.state.change.Unlock()
	f.events = append(f.events, name)
	if name == f.fail {
		return errWrite
	}
	return nil
}
func (f *fixture) service() Service[int, int] {
	return New[int, int](Access{state: &f.state}, nil, f, f, f, "")
}
func (f *fixture) check(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.events, want) {
		f.t.Fatalf("events %v, want %v", f.events, want)
	}
}
func (f *fixture) PendingMachines(context.Context) ([]truststore.PendingMachine, error) {
	return nil, f.event("load")
}
func (f *fixture) SetMachinePending(context.Context, string, string) error { return f.event("pending") }
func (f *fixture) ConfirmMachine(_ context.Context, id string) (bool, error) {
	if !f.state.Pending(id) {
		f.t.Fatal("cleared before confirmation reached the store")
	}
	return true, f.event("confirm")
}
func (f *fixture) ForgetMachineTrust(ctx context.Context, id string) error {
	if ctx.Err() != nil || !f.state.Pending(id) {
		f.t.Fatal("cleanup cancelled or local state cleared early")
	}
	return f.event("forget")
}
func (f *fixture) RevokeMachineCredentials(context.Context, string) ([]string, error) {
	return []string{"link"}, f.event("revoke")
}
func (f *fixture) AddMachineAudit(_ context.Context, _, action, _ string, _ json.RawMessage) error {
	return f.event("audit " + action)
}
func (f *fixture) RetireShareMachine(context.Context, string) error { return f.event("retire") }
func (f *fixture) CloseCredential(id string)                        { _ = f.event("close " + id) }
func (f *fixture) DevicesConfigChanged()                            { _ = f.event("config") }
func (f *fixture) BroadcastMachines()                               { _ = f.event("broadcast") }
func (f *fixture) Logf(string, ...any)                              {}

func TestRegisterBeforePublicationAndCompensate(t *testing.T) {
	for name, fail := range map[string]string{"pending": "pending", "publish": "publish", "forget": "forget", "success": ""} {
		t.Run(name, func(t *testing.T) {
			f := &fixture{t: t, fail: fail}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := f.service().registerAndPublish(ctx, "new", "phone", func() error {
				if !f.state.Pending("new") || !f.state.Untrusted("new") {
					t.Fatal("published before pending")
				}
				cancel()
				if fail == "forget" {
					_ = f.event("publish")
					return errWrite
				}
				return f.event("publish")
			})
			if (fail == "" && err != nil) || (fail != "" && !errors.Is(err, errWrite)) || f.state.Pending("new") != (fail == "") {
				t.Fatalf("err=%v pending=%v", err, f.state.PendingIDs())
			}
			switch fail {
			case "pending":
				f.check("pending")
			case "":
				f.check("pending", "config", "audit pending", "broadcast", "publish")
			default:
				f.check("pending", "config", "audit pending", "broadcast", "publish", "forget", "config")
			}
		})
	}
}

func TestConfirmationWaitsForStore(t *testing.T) {
	f := &fixture{t: t, fail: "confirm"}
	f.state.mark("id", time.Now())
	s := f.service()
	if ok, err := s.Confirm(t.Context(), "id", "phone"); ok || !errors.Is(err, errWrite) || !f.state.Untrusted("id") {
		t.Fatalf("failed confirmation %v, %v", ok, err)
	}
	f.check("confirm")
	f.fail = ""
	if ok, err := s.Confirm(t.Context(), "id", "phone"); !ok || err != nil || f.state.Untrusted("id") {
		t.Fatalf("retry %v, %v", ok, err)
	}
	f.check("confirm", "confirm", "config", "audit confirm", "broadcast")
}

type slowConfirmation struct {
	*fixture
	ready, release chan struct{}
}

func (f slowConfirmation) ConfirmMachine(ctx context.Context, id string) (bool, error) {
	close(f.ready)
	<-f.release
	return f.fixture.ConfirmMachine(ctx, id)
}

func TestConfirmationOrdersRejectionAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fixture{t: t}
		s := f.service()
		slow := slowConfirmation{f, make(chan struct{}), make(chan struct{})}
		s.store = slow
		f.state.mark("id", time.Now().Add(-pendingFor))
		ctx := t.Context()
		go func() {
			if ok, err := s.Confirm(ctx, "id", "phone"); !ok || err != nil {
				t.Errorf("confirmation %v, %v", ok, err)
			}
		}()
		<-slow.ready
		var rejected error
		var permitted, released bool
		go func() { rejected = s.Reject(ctx, "id", "phone", "reject") }()
		go s.Sweep(ctx, time.Now(), func() func() { permitted = true; return func() { released = true } })
		synctest.Wait()
		if !permitted || released || !f.state.Pending("id") || f.state.Leaving("id") || rejected != nil {
			t.Fatal("rejection or expiry overtook the pending write")
		}
		close(slow.release)
		synctest.Wait()
		if !errors.Is(rejected, ErrNotPending) || !released || f.state.Untrusted("id") {
			t.Fatalf("already confirmed: reject=%v released=%v", rejected, released)
		}
		f.check("confirm", "config", "audit confirm", "broadcast")
	})
}

func TestStaleReportCannotClearLaterDeparture(t *testing.T) {
	f := &fixture{t: t}
	f.state.MarkLeaving("id")
	f.state.FleetLeft(func(id string) bool {
		_ = f.event("report")
		f.state.ClearLeaving(id)
		f.state.MarkLeaving(id)
		return false
	})
	f.check("report")
	if !f.state.Untrusted("id") {
		t.Fatal("stale report readmitted the computer")
	}
}
