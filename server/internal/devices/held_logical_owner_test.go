package devices

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices/heldstore"
)

type heldLogicalMem struct {
	*heldMem
	conv *db.LogicalConversation
}

func (s *heldLogicalMem) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if s.conv == nil {
		return nil, nil
	}
	if s.conv.MachineID == machine && s.conv.SessionID == session {
		return s.conv, nil
	}
	for _, seg := range s.conv.Segments {
		if seg.MachineID == machine && seg.SessionID == session {
			return s.conv, nil
		}
	}
	return nil, nil
}

func (s *heldLogicalMem) LogicalConversationsForSession(_ context.Context, session string) ([]db.LogicalConversation, error) {
	if s.conv == nil || s.conv.SessionID != session {
		return nil, nil
	}
	return []db.LogicalConversation{*s.conv}, nil
}

func TestHeldOwnerActionFindsARetiredSegmentSession(t *testing.T) {
	st := &heldLogicalMem{
		heldMem: newHeldMem(),
		conv: &db.LogicalConversation{
			MachineID: "server", SessionID: "side-chat",
			Segments: []logwire.Segment{
				{MachineID: "server", SessionID: "side-chat", State: "retired"},
				{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"},
				{MachineID: "linux", SessionID: "linux-chat", State: "active"},
			},
		},
	}
	d := newTestDevices(t)
	d.opts.Store = st
	d.opts.MachineAliases = map[string]string{"old-server": "server"}
	d.held.rows = map[string][]*heldRow{
		"mobile": {newHeldRow(heldstore.HeldOperation{MachineID: "mobile", SessionID: "mobile-chat", OpID: "failed-old", State: heldstore.HeldFailed})},
	}

	r, err := d.heldFindForOwner(t.Context(), "old-server", "side-chat", "failed-old", true)
	if err != nil || r == nil || r.MachineID != "mobile" || r.SessionID != "mobile-chat" {
		t.Fatalf("owner lookup = %+v, %v; want mobile/mobile-chat", r, err)
	}
}

// heldRootsMem serves several logical roots and implements the full live index used by owner lookup and routing.
type heldRootsMem struct {
	*heldMem
	convs []db.LogicalConversation
}

func (s *heldRootsMem) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range s.convs {
		c := &s.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return c, nil
			}
		}
	}
	return nil, nil
}

func (s *heldRootsMem) LogicalConversationsForSession(_ context.Context, session string) ([]db.LogicalConversation, error) {
	var out []db.LogicalConversation
	for _, c := range s.convs {
		if !c.Deleted && c.SessionID == session {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *heldRootsMem) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	out := make([]db.LogicalConversation, 0, len(s.convs))
	for _, c := range s.convs {
		if !c.Deleted {
			out = append(out, c)
		}
	}
	return out, nil
}

func seedLogicalHeld(t *testing.T, st *heldMem, machine, session, id string) heldstore.HeldOperation {
	t.Helper()
	call, _ := json.Marshal(map[string]any{
		"machine_id": machine,
		"method":     "session.send",
		"params":     map[string]any{"session_id": session, "client_msg_id": id, "text": "held " + id},
	})
	op, _, err := st.HoldOperation(t.Context(), heldstore.HeldOperation{
		Kind: heldstore.HeldKindMessage, MachineID: machine, SessionID: session, OpID: id, Lang: "en", Call: call,
	})
	if err != nil {
		t.Fatalf("hold %s/%s: %v", machine, session, err)
	}
	return op
}

func TestHeldTargetWithoutLogicalConversationKeepsStoredRoute(t *testing.T) {
	d := newTestDevices(t)
	d.opts.Store = &heldRootsMem{heldMem: newHeldMem()}
	row := &heldRow{HeldOperation: heldstore.HeldOperation{MachineID: "mobile", SessionID: "agent-chat"}}
	target, ok := d.heldTargetForRow(t.Context(), row)
	if !ok || target.MachineID != "mobile" || target.SessionID != "agent-chat" {
		t.Fatalf("target = %+v, %v; want the ordinary stored route", target, ok)
	}

	// A public id used by an unrelated ordinary Agent session must not inherit the logical root's active segment.
	d.opts.Store = &heldRootsMem{heldMem: newHeldMem(), convs: []db.LogicalConversation{{
		MachineID: "server", SessionID: "side-chat",
		Segments: []logwire.Segment{{MachineID: "linux", SessionID: "linux-chat", State: "active"}},
	}}}
	row = &heldRow{HeldOperation: heldstore.HeldOperation{MachineID: "laptop", SessionID: "side-chat"}}
	target, ok = d.heldTargetForRow(t.Context(), row)
	if !ok || target.MachineID != "laptop" || target.SessionID != "side-chat" {
		t.Fatalf("unrelated public-id target = %+v, %v; want laptop/side-chat", target, ok)
	}
}

func TestHeldAliasPairOwnedByAnotherRootFailsClosedBeforeBusy(t *testing.T) {
	base := newHeldMem()
	convA := db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat",
		Segments: []logwire.Segment{{MachineID: "new-box", SessionID: "shared-chat", State: "active"}},
	}
	convB := db.LogicalConversation{
		MachineID: "other", SessionID: "other-chat",
		Segments: []logwire.Segment{{MachineID: "old-box", SessionID: "shared-chat", State: "active"}},
	}
	st := &heldRootsMem{heldMem: base, convs: []db.LogicalConversation{convA, convB}}
	d := newTestDevices(t)
	d.opts.Store = st
	d.opts.MachineAliases = map[string]string{"old-box": "new-box"}
	seedLogicalHeld(t, base, "old-box", "shared-chat", "same-op")
	d.held.mu.Lock()
	d.held.loaded, d.held.failed = false, time.Time{}
	d.held.mu.Unlock()
	if !d.heldLoad(t.Context()) {
		t.Fatal("held row could not be loaded")
	}

	r, err := d.heldFindForOwner(t.Context(), "server", "side-chat", "same-op", true)
	if r != nil || err != nil {
		t.Fatalf("alias pair owned by another root = %+v, %v; want fail-closed nil", r, err)
	}
	for _, row := range d.held.rows["old-box"] {
		if row.OpID == "same-op" && row.busy {
			t.Fatal("the other root's row was marked busy before ownership validation")
		}
	}
}

func TestHeldDeletedRootStopsRetryButAllowsDelete(t *testing.T) {
	base := newHeldMem()
	conv := db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat", Deleted: true,
		Segments: []logwire.Segment{
			{MachineID: "server", SessionID: "side-chat", State: "retired"},
			{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"},
		},
	}
	st := &heldRootsMem{heldMem: base, convs: []db.LogicalConversation{conv}}
	d := newTestDevices(t)
	d.opts.Store = st
	seedLogicalHeld(t, base, "mobile", "mobile-chat", "deleted-root")
	d.held.mu.Lock()
	d.held.loaded, d.held.failed = false, time.Time{}
	d.held.mu.Unlock()
	if !d.heldLoad(t.Context()) {
		t.Fatal("held row could not be loaded")
	}
	row := &heldRow{HeldOperation: heldstore.HeldOperation{MachineID: "mobile", SessionID: "mobile-chat"}}
	if target, ok := d.heldTargetForRow(t.Context(), row); ok {
		t.Fatalf("deleted root produced delivery target %+v", target)
	}
	if found, err := d.heldRetry(t.Context(), "server", "side-chat", "deleted-root"); found || err != nil {
		t.Fatalf("Retry on deleted root = %v, %v; want no action", found, err)
	}
	for _, row := range d.held.rows["mobile"] {
		if row.OpID == "deleted-root" && row.busy {
			t.Fatal("Retry marked a deleted-root row busy")
		}
	}
	if found, err := d.heldDelete(t.Context(), "server", "side-chat", "deleted-root"); !found || err != nil {
		t.Fatalf("Delete cleanup on deleted root = %v, %v", found, err)
	}
	if rows := base.all(); len(rows) != 0 {
		t.Fatalf("deleted-root row remains after Delete: %+v", rows)
	}
}

func TestHeldRetryClaimsAndDeliversOnTheActiveSegment(t *testing.T) {
	base := newHeldMem()
	conv := &db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat",
		Segments: []logwire.Segment{
			{MachineID: "server", SessionID: "side-chat", State: "retired"},
			{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"},
			{MachineID: "linux", SessionID: "linux-chat", State: "active"},
		},
	}
	st := &heldRootsMem{heldMem: base, convs: []db.LogicalConversation{*conv}}
	d, _ := heldDevicesConfigured(t, base, time.Hour, nil, func(d *Devices) {
		d.opts.Store = st
	})
	op := seedLogicalHeld(t, base, "mobile", "mobile-chat", "cross-segment")
	if ok, err := base.SettleHeldOperation(t.Context(), op.Seq, heldstore.HeldWaiting, heldstore.HeldFailed, heldstore.HeldRefused, "retired computer"); err != nil || !ok {
		t.Fatalf("fail the original try: ok=%v err=%v", ok, err)
	}
	d.held.mu.Lock()
	d.held.loaded, d.held.failed = false, time.Time{}
	d.held.mu.Unlock()
	if !d.heldLoad(t.Context()) {
		t.Fatal("held row could not be loaded")
	}

	n := &heldNode{}
	n.mu.Lock()
	n.listed = []string{"linux-chat"}
	n.mu.Unlock()
	up := make(chan struct{})
	laterMachine(t, d, "linux", "Linux", n, up)
	close(up)

	found, err := d.heldRetry(t.Context(), "server", "side-chat", "cross-segment")
	if !found || err != nil {
		t.Fatalf("Retry = %v, %v", found, err)
	}
	eventually(t, 5*time.Second, "the retried held message reaches Linux", func() bool {
		return len(n.sent()) == 1 && len(base.all()) == 0
	})
	sent := n.sends[0]
	if sent["session_id"] != "linux-chat" || sent["client_msg_id"] != "cross-segment" {
		t.Fatalf("node received %+v, want linux-chat and the same op id", sent)
	}
	d.held.mu.Lock()
	_, stillStored := d.held.rows["mobile"]
	d.held.mu.Unlock()
	if stillStored {
		t.Fatal("settlement did not remove the original mobile row")
	}
}

func TestHeldLookupCollisionFailsClosedForRetryAndDelete(t *testing.T) {
	base := newHeldMem()
	d := newTestDevices(t)
	convA := db.LogicalConversation{
		MachineID: "server", SessionID: "side-chat",
		Segments: []logwire.Segment{{MachineID: "mobile", SessionID: "mobile-chat", State: "retired"}},
	}
	convB := db.LogicalConversation{
		MachineID: "other", SessionID: "side-chat",
		Segments: []logwire.Segment{{MachineID: "other", SessionID: "side-chat", State: "active"}},
	}
	st := &heldRootsMem{heldMem: base, convs: []db.LogicalConversation{convA, convB}}
	d.opts.Store = st
	opA := seedLogicalHeld(t, base, "mobile", "mobile-chat", "same-op")
	opB := seedLogicalHeld(t, base, "other", "side-chat", "same-op")
	d.held.mu.Lock()
	d.held.loaded, d.held.failed = false, time.Time{}
	d.held.mu.Unlock()
	if !d.heldLoad(t.Context()) {
		t.Fatal("held rows could not be loaded")
	}

	for _, retry := range []bool{true, false} {
		var found bool
		var err error
		if retry {
			found, err = d.heldRetry(t.Context(), "", "side-chat", "same-op")
		} else {
			found, err = d.heldDelete(t.Context(), "", "side-chat", "same-op")
		}
		if found || err != nil {
			t.Fatalf("ambiguous action retry=%v: found=%v err=%v", retry, found, err)
		}
		for _, key := range []heldSessionKey{{"mobile", "mobile-chat"}, {"other", "side-chat"}} {
			for _, row := range d.held.rows[key.machine] {
				if row.SessionID == key.session && row.OpID == "same-op" && row.busy {
					t.Fatalf("ambiguous action marked %s/%s busy", key.machine, key.session)
				}
			}
		}
	}
	if rows := base.all(); len(rows) != 2 {
		t.Fatalf("ambiguous Retry/Delete changed the store: %+v", rows)
	}

	// A machine hint selects A's root; only A's row is deleted, B's same-named operation survives.
	found, err := d.heldDelete(t.Context(), "server", "side-chat", "same-op")
	if !found || err != nil {
		t.Fatalf("scoped Delete = %v, %v", found, err)
	}
	if _, ok, err := base.HeldOperationOf(t.Context(), heldstore.HeldKindMessage, "mobile", "mobile-chat", "same-op"); err != nil || ok {
		t.Fatalf("A row still present: found=%v err=%v", ok, err)
	}
	if got, ok, err := base.HeldOperationOf(t.Context(), heldstore.HeldKindMessage, "other", "side-chat", "same-op"); err != nil || !ok || got.Seq != opB.Seq {
		t.Fatalf("B row was touched: %+v found=%v err=%v (A seq %d)", got, ok, err, opA.Seq)
	}
}
