package taskapp

import (
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestExternalNewWorkReservesNoTodoForSupervisor(t *testing.T) {
	now := time.Now()
	dir := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "direction"}
	for _, route := range []w.ExternalDeliveryRoute{w.ExternalDeliveryAuto, w.ExternalDeliverySupervisorFirst} {
		policy := w.ExternalPolicy{DeliveryRoute: &route, NewItemPolicy: new(w.ExternalNewItemPolicy("auto_todo"))}
		candidate := NewExternalCandidate(dir, "", "", "active", policy, true, false, now)
		sel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{candidate}, nil, now, false)
		work := w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "event"}}
		plan, err := ExternalPlanFromVerdict(work, sel, "new", nil, nil)
		if err != nil || plan.Owner == nil || plan.Owner.Scope != dir || plan.Ask {
			t.Fatalf("plan=%+v err=%v", plan, err)
		}
		review := route == w.ExternalDeliverySupervisorFirst
		if plan.Owner.AutoTodo == review || (plan.Owner.Target == dir) != review {
			t.Fatalf("route=%q owner=%+v", route, plan.Owner)
		}
	}
}

func TestExternalNewWorkPolicyAndAmbiguityMatrix(t *testing.T) {
	now := time.Now()
	dirA := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-a"}
	dirB := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-b"}
	fyiDir := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-fyi"}
	pol := func(route w.ExternalDeliveryRoute, nip *w.ExternalNewItemPolicy) w.ExternalPolicy {
		return w.ExternalPolicy{DeliveryRoute: &route, NewItemPolicy: nip}
	}
	ask := new(w.ExternalNewItemPolicy("ask_owner"))
	auto := new(w.ExternalNewItemPolicy("auto_todo"))
	unknown := new(w.ExternalNewItemPolicy("custom_unknown"))

	cases := []struct {
		name      string
		cands     []ExternalCandidate
		work      w.ExternalInboxWork
		wantAsk   bool
		wantOwner *w.ExternalInboxTarget
		wantAuto  bool
	}{
		{
			name:      "unique direct auto_todo creates auto_todo target",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0"}},
			wantOwner: &dirA,
			wantAuto:  true,
		},
		{
			name:      "unique auto_todo + supervisor_first routes to supervisor without auto_todo",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, auto), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0b"}},
			wantOwner: &dirA,
		},
		{
			name:    "unique auto_todo + supervisor_first with shared cursor falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, auto), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev0c", SharedCursor: true}},
			wantAsk: true,
		},
		{
			name:      "unique ask_owner + supervisor_first routes to supervisor without auto_todo",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev1"}},
			wantOwner: &dirA,
		},
		{
			name:      "unique nil policy + supervisor_first defaults to ask_owner screening",
			cands:     []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, nil), true, false, now)},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev2"}},
			wantOwner: &dirA,
		},
		{
			name:    "unique ask_owner + supervisor_first with shared cursor falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3", SharedCursor: true}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + supervisor_first with manual task falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3b", ManualTask: "todo_manual"}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + supervisor_first with watch only falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3c", WatchOnly: true}},
			wantAsk: true,
		},
		{
			name:    "unknown policy + supervisor_first falls back to ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, unknown), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev3d"}},
			wantAsk: true,
		},
		{
			name:    "unique ask_owner + auto route preserves ask",
			cands:   []ExternalCandidate{NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now)},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev4"}},
			wantAsk: true,
		},
		{
			name: "unique supervisor_first owner plus fyi direction routes to owner",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(fyiDir, "", "", "active", pol(w.ExternalDeliveryAuto, ask), false, false, now),
			},
			work:      w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev5"}},
			wantOwner: &dirA,
		},
		{
			name: "two supervisor_first ask_owner directions are ambiguous",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev6"}},
			wantAsk: true,
		},
		{
			name: "mixed auto_todo and ask_owner directions are ambiguous (order A,B)",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev7"}},
			wantAsk: true,
		},
		{
			name: "mixed auto_todo and ask_owner directions are ambiguous (order B,A)",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliverySupervisorFirst, ask), true, false, now),
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev8"}},
			wantAsk: true,
		},
		{
			name: "mixed direct auto_todo and direct ask_owner directions are ambiguous",
			cands: []ExternalCandidate{
				NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
				NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now),
			},
			work:    w.ExternalInboxWork{ExternalInboxEvent: w.ExternalInboxEvent{Key: "ev9"}},
			wantAsk: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sel := NewExternalSelection(w.ExternalRef{}, tc.cands, nil, now, false)
			plan, err := ExternalPlanFromVerdict(tc.work, sel, "new", nil, nil)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if plan.Ask != tc.wantAsk {
				t.Fatalf("plan.Ask=%v want=%v (plan=%+v)", plan.Ask, tc.wantAsk, plan)
			}
			if tc.wantOwner == nil {
				if plan.Owner != nil {
					t.Fatalf("expected nil owner, got %+v", plan.Owner)
				}
				return
			}
			if plan.Owner == nil || plan.Owner.Scope != *tc.wantOwner || plan.Owner.AutoTodo != tc.wantAuto {
				t.Fatalf("unexpected owner: %+v want scope=%+v auto=%v", plan.Owner, *tc.wantOwner, tc.wantAuto)
			}
			if tc.wantAuto && plan.Owner.Target.Kind != w.ExternalTargetTodo {
				t.Fatalf("expected auto_todo target kind todo, got %+v", plan.Owner.Target)
			}
		})
	}

	// Resumed AutoTodo delivery must be rejected by DeliveryTime if a second owning direction appears.
	autoOwner := w.ExternalInboxDelivery{
		Target:   w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo_ev0"},
		Scope:    dirA,
		AutoTodo: true,
	}
	uniqueSel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{
		NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
	}, nil, now, false)
	if _, ok := uniqueSel.DeliveryTime(autoOwner, true); !ok {
		t.Fatal("expected unique auto_todo direction to be allowed")
	}
	ambiguousSel := NewExternalSelection(w.ExternalRef{}, []ExternalCandidate{
		NewExternalCandidate(dirA, "", "", "active", pol(w.ExternalDeliveryAuto, auto), true, false, now),
		NewExternalCandidate(dirB, "", "", "active", pol(w.ExternalDeliveryAuto, ask), true, false, now),
	}, nil, now, false)
	if _, ok := ambiguousSel.DeliveryTime(autoOwner, true); ok {
		t.Fatal("expected DeliveryTime to reject resumed AutoTodo when a second owning direction exists")
	}
}

func TestExternalReviewReservationRequiresCurrentScopedMove(t *testing.T) {
	now := time.Now()
	ref := w.ExternalRef{Provider: "push", Container: w.ExternalRefNode{Kind: "source", ID: "push"}}
	policy := w.ExternalPolicy{Mode: new(w.ExternalForwardMode("realtime")), ActionRole: new(w.ExternalActionRole("owner")), DeliveryRoute: new(w.ExternalDeliverySupervisorFirst)}
	routes := ExternalRoutes{config: w.ExternalRoutingConfiguration{
		Lookup:   w.ExternalBindingLookup{Matches: []w.ExternalBindingMatch{{ExternalRef: ref, BindingID: "binding", TargetKind: "direction", TargetID: "review"}}},
		Bindings: []w.ExternalBinding{{ID: "binding", ExternalBindingInput: w.ExternalBindingInput{ExternalRef: ref, TargetKind: "direction", TargetID: "review", Policy: policy}}},
	}}
	for _, tc := range []struct {
		name          string
		watch, shared bool
		cursor, asked string
		want          bool
	}{
		{"current", false, false, "move", "", true},
		{"watch only", true, false, "move", "", false},
		{"shared", false, true, "move", "", false},
		{"stale", false, false, "old", "", false},
		{"answered", false, false, "move", "event", false},
	} {
		event := w.ExternalInboxEvent{Key: "event", Cursor: tc.cursor, Ref: ref, Path: []w.ExternalRef{ref}, WatchOnly: tc.watch, SharedCursor: tc.shared}
		key, at := routes.SupervisorReview([]w.ExternalInboxEvent{event}, "move", tc.asked, now)
		if (key == "event") != tc.want || tc.want && !at.Equal(now) {
			t.Fatalf("%s: key %q at %v", tc.name, key, at)
		}
	}
}
