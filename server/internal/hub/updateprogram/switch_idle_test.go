package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func idleNodeInfo() proto.NodeInfo {
	return proto.NodeInfo{MachineUID: "node", Capabilities: []string{nodeproto.NativeIdle}}
}

type switchProbePeer struct {
	check func(map[string]string) map[string]any
}

func (p *switchProbePeer) Done() <-chan struct{} { return nil }
func (p *switchProbePeer) Call(_ context.Context, method string, params, out any) error {
	if method != nodeproto.MethodUpdateCheckIdle {
		return errors.New("unexpected RPC")
	}
	result := p.check(params.(map[string]string))
	if result == nil {
		return errors.New("timed out")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
func TestPlannedSwitchRequiresSameFleetAndNativeProof(t *testing.T) {
	for _, mode := range []string{"offline", "warm", "unknown", "missing", "timeout", "native-work", "reconnected", "new-machine", "late-work", "late-timeout", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			roster := []string{"box"}
			connected := time.Now()
			rows := []proto.Session{{SessionID: "s", Status: proto.StatusDone}}
			if mode == "unknown" {
				rows[0].State = proto.StateUnknown
			}
			peer := &switchProbePeer{check: func(p map[string]string) map[string]any {
				if p["machine_uid"] != "node" {
					return nil
				}
				if p["confirm"] == "" {
					switch mode {
					case "missing":
						return map[string]any{}
					case "timeout":
						return nil
					case "native-work":
						return map[string]any{"proof": ""}
					case "reconnected":
						connected = connected.Add(time.Second)
					case "new-machine":
						roster = append(roster, "other")
					}
					return map[string]any{"proof": "one-shot"}
				}
				if mode == "late-timeout" {
					return nil
				}
				if mode == "late-work" {
					rows[0].Status = proto.StatusWorking
				}
				return map[string]any{"held": p["confirm"] == "one-shot"}
			}}
			source := func(string) IdleSource {
				return NewIdleSource(peer, connected, "owner", MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: rows}, nil, mode != "offline", mode != "warm", true)
			}
			if err := CheckIdleRoster(time.Time{}, func() ([]string, error) { return roster, nil }, source, func() error { return nil }, true); (err == nil) != (mode == "quiet") {
				t.Fatalf("%s refusal=%v", mode, err)
			}
		})
	}
}

func TestPlannedSwitchPrecheckDoesNotHoldAdmission(t *testing.T) {
	checks := 0
	peer := &switchProbePeer{check: func(p map[string]string) map[string]any {
		checks++
		if p["confirm"] != "" {
			return nil
		}
		return map[string]any{"proof": "not-redeemed"}
	}}
	t0 := time.Now()
	source := func(string) IdleSource {
		return NewIdleSource(peer, t0, "owner", MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: []proto.Session{}}, nil, true, true, true)
	}
	if err := CheckIdleRoster(time.Time{}, func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, false); err != nil || checks != 1 {
		t.Fatalf("speculative precheck did %d reads with refusal %v", checks, err)
	}
}

func TestPlannedSwitchSeparatesUnknownAndEmptyFleet(t *testing.T) {
	for _, mode := range []string{"unreported", "disappeared", "joined", "busy", "empty"} {
		t.Run(mode, func(t *testing.T) {
			reads := 0
			roster := func() ([]string, error) {
				reads++
				if mode == "unreported" || reads > 1 && mode == "disappeared" {
					return nil, IdleRefusal("", "device_roster_unavailable")
				}
				if mode == "joined" && reads > 1 {
					return []string{"new"}, nil
				}
				return []string{}, nil
			}
			busy := func() error {
				if mode == "busy" {
					return IdleRefusal("box", "conversation_turn")
				}
				return nil
			}
			err := CheckIdleRoster(time.Time{}, roster, func(string) IdleSource { return IdleSource{} }, busy, true)
			if (err == nil) != (mode == "empty") {
				t.Errorf("refusal=%v", err)
			}
		})
	}
}

func TestPlannedSwitchRequiresAdvertisedIdleProbe(t *testing.T) {
	info := idleNodeInfo()
	info.Capabilities = []string{nodeproto.NodeUpdateIdle, nodeproto.SessionHost}
	peer := &switchProbePeer{check: func(map[string]string) map[string]any {
		t.Error("sent a new RPC to an older node")
		return nil
	}}
	source := func(string) IdleSource {
		return NewIdleSource(peer, time.Time{}, "owner", MachineActivity{ID: "box", Info: info, Sessions: []proto.Session{}}, nil, true, true, true)
	}
	if err := CheckIdleRoster(time.Time{}, func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, true); err == nil ||
		err.Error() != "device \"box\": native_idle_unsupported" {
		t.Errorf("legacy readiness refusal=%v", err)
	}
}

// #47641: restart-interrupted rows attested with RestartGone settle both NewIdleSource and appendBlockers,
// including after manager decoration projects empty node state to StateUnknown; legacy rows without RestartGone
// remain conservatively blocked.
func TestPlannedSwitchRestartGone(t *testing.T) {
	settled := func(state string, change func(*proto.Session)) proto.Session {
		s := proto.Session{SessionID: "s", Status: proto.StatusInterrupted, State: state}
		s.SetRestartGone(true)
		if change != nil {
			change(&s)
		}
		return s
	}
	for _, tc := range []struct {
		name  string
		row   proto.Session
		cards map[[2]string][2]int
		busy  bool
	}{
		{"raw restart_gone", settled("", nil), nil, false},
		{"manager-projected unknown restart_gone", settled(proto.StateUnknown, nil), nil, false},
		{"assistant restart_gone", settled(proto.StateUnknown, func(s *proto.Session) { s.Assistant = true }), nil, false},
		{"archived restart_gone", settled(proto.StateUnknown, func(s *proto.Session) { s.Archived = true }), nil, false},
		{"unwaited card on restart_gone", settled(proto.StateNeedsYou, func(s *proto.Session) { s.PendingInteractions = 1 }),
			map[[2]string][2]int{{"box", "s"}: {1, 1}}, false},
		{"waited card on restart_gone", settled(proto.StateNeedsYou, func(s *proto.Session) { s.PendingInteractions = 1 }),
			map[[2]string][2]int{{"box", "s"}: {1, 0}}, true},
		{"legacy raw interrupted without restart_gone", proto.Session{SessionID: "s", Status: proto.StatusInterrupted}, nil, true},
		{"legacy manager-projected interrupted without restart_gone", proto.Session{SessionID: "s", Status: proto.StatusInterrupted, State: proto.StateUnknown}, nil, true},
		{"restart_gone with queued input", settled(proto.StateUnknown, func(s *proto.Session) { s.Queued = []string{"next"} }), nil, true},
		{"restart_gone with starting", settled(proto.StateUnknown, func(s *proto.Session) { s.Starting = true }), nil, true},
		{"restart_gone with background", settled(proto.StateUnknown, func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "b1"}} }), nil, true},
		{"restart_gone with running subagent", settled(proto.StateUnknown, func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} }), nil, true},
		{"restart_gone with running compaction", settled(proto.StateUnknown, func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} }), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []proto.Session{tc.row}
			peer := &switchProbePeer{check: func(map[string]string) map[string]any { return nil }}
			source := NewIdleSource(peer, time.Time{}, "owner", MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: rows}, tc.cards, true, true, true)
			if busy := source.refusal == "session_busy_or_unknown"; busy != tc.busy {
				t.Errorf("NewIdleSource refusal=%q, want busy=%t", source.refusal, tc.busy)
			}
			if !tc.busy && source.refusal != "" {
				t.Errorf("unexpected refusal=%q", source.refusal)
			}
			listed := (MachineActivity{ID: "box", Name: "Box", Sessions: rows}).appendBlockers(nil, tc.cards, "")
			if (len(listed) != 0) != tc.busy {
				t.Errorf("appendBlockers=%+v, want busy=%t", listed, tc.busy)
			}
		})
	}
}

// The manager keeps relayed messages and delivers them after a restart, so the ones shown in a row hold no switch back
// (#42059). The runtime's own queue still does, with or without relayed messages behind it.
func TestPlannedSwitchIgnoresOnlyRelayedQueue(t *testing.T) {
	const kept, typed = "from another conversation", "typed ahead"
	idle := func(queued []string, relayed uint16) proto.Session {
		return proto.Session{SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle, Queued: queued, QueuedRelayed: relayed}
	}
	with := func(change func(*proto.Session)) proto.Session {
		s := idle([]string{kept}, 1)
		change(&s)
		return s
	}
	for _, tc := range []struct {
		name string
		row  proto.Session
		busy bool
	}{
		{"one relayed", idle([]string{kept}, 1), false},
		{"several relayed", idle([]string{kept, kept}, 2), false},
		{"archived", with(func(s *proto.Session) { s.Archived = true }), false},
		{"offline", with(func(s *proto.Session) { s.Status, s.State = proto.StatusOffline, proto.StateOffline }), false},
		{"own input", idle([]string{typed}, 0), true},
		{"own input before relayed", idle([]string{typed, kept}, 1), true},
		{"count beyond the queue", idle([]string{kept}, 2), false},
		{"turn running", with(func(s *proto.Session) { s.Status, s.State = proto.StatusWorking, proto.StateWorking }), true},
		{"background work", with(func(s *proto.Session) { s.BackgroundWorking = true }), true},
		{"card", with(func(s *proto.Session) { s.State, s.PendingInteractions = proto.StateNeedsYou, 1 }), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []proto.Session{tc.row}
			queued := len(tc.row.Queued)
			peer := &switchProbePeer{check: func(map[string]string) map[string]any { return nil }}
			source := NewIdleSource(peer, time.Time{}, "owner", MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: rows}, nil, true, true, true)
			if busy := source.refusal == "session_busy_or_unknown"; busy != tc.busy {
				t.Errorf("idle check refusal %q, want busy=%t", source.refusal, tc.busy)
			}
			listed := (MachineActivity{ID: "box", Name: "Box", Sessions: rows}).appendBlockers(nil, nil, "")
			if (len(listed) != 0) != tc.busy {
				t.Errorf("busy list %+v, want busy=%t", listed, tc.busy)
			}
			if len(rows[0].Queued) != queued || rows[0].QueuedRelayed != tc.row.QueuedRelayed {
				t.Errorf("the check changed the kept row: %+v", rows[0])
			}
		})
	}
}

// Property test for the planned-switch relayed-queue invariant (#42059).
// Oracles are derived independently from the generated counts and state rather
// than mirroring the implementation's slice expression.
func TestRapidPlannedSwitchRelayedQueueInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ownCount := rapid.IntRange(0, 8).Draw(t, "ownCount")
		relayedCount := rapid.IntRange(0, 8).Draw(t, "relayedCount")
		total := ownCount + relayedCount

		var queued []string
		if total > 0 {
			queued = make([]string, 0, total)
			for i := range ownCount {
				queued = append(queued, fmt.Sprintf("own-%d", i))
			}
			for i := range relayedCount {
				queued = append(queued, fmt.Sprintf("relayed-%d", i))
			}
		} else if rapid.Bool().Draw(t, "emptyNonNil") {
			queued = []string{}
		}

		var queuedRelayed uint16
		var wantQueueBlocks bool
		mode := rapid.SampledFrom([]string{"exact", "less", "equal", "beyond"}).Draw(t, "relayedMode")
		switch mode {
		case "exact":
			queuedRelayed = uint16(relayedCount)
			wantQueueBlocks = ownCount > 0
		case "less":
			if total == 0 {
				queuedRelayed = 0
				wantQueueBlocks = false
			} else {
				queuedRelayed = uint16(rapid.IntRange(0, total-1).Draw(t, "lessRelayed"))
				wantQueueBlocks = true
			}
		case "equal":
			queuedRelayed = uint16(total)
			wantQueueBlocks = false
		case "beyond":
			if rapid.Bool().Draw(t, "maxUint16") {
				queuedRelayed = math.MaxUint16
			} else {
				queuedRelayed = uint16(total + rapid.IntRange(1, 8).Draw(t, "extraRelayed"))
			}
			wantQueueBlocks = false
		}

		scenario := rapid.SampledFrom([]string{
			"idle",
			"done",
			"unread",
			"archived",
			"offline",
			"offline_archived",
			"unwaited_card",
			"working",
			"starting",
			"background",
			"waiting_card",
			"compacting",
		}).Draw(t, "scenario")

		row := proto.Session{
			SessionID:     "s",
			Status:        proto.StatusDone,
			State:         proto.StateIdle,
			Queued:        queued,
			QueuedRelayed: queuedRelayed,
		}
		var cards map[[2]string][2]int
		otherBlocker := false
		switch scenario {
		case "idle":
			row.Status, row.State = proto.StatusIdle, proto.StateIdle
		case "done":
			row.Status, row.State = proto.StatusDone, proto.StateIdle
		case "unread":
			row.Status, row.State = proto.StatusDone, proto.StateUnread
		case "archived":
			row.Archived = true
		case "offline":
			row.Status, row.State = proto.StatusOffline, proto.StateOffline
		case "offline_archived":
			row.Status, row.State, row.Archived = proto.StatusOffline, proto.StateOffline, true
		case "unwaited_card":
			row.State, row.PendingInteractions = proto.StateNeedsYou, 1
			cards = map[[2]string][2]int{{"box", "s"}: {1, 1}}
		case "working":
			row.Status, row.State = proto.StatusWorking, proto.StateWorking
			otherBlocker = true
		case "starting":
			row.Starting = true
			otherBlocker = true
		case "background":
			row.BackgroundWorking = true
			otherBlocker = true
		case "waiting_card":
			row.State, row.PendingInteractions = proto.StateNeedsYou, 1
			cards = map[[2]string][2]int{{"box", "s"}: {1, 0}}
			otherBlocker = true
		case "compacting":
			row.Compaction = &proto.Compaction{State: proto.CompactionRunning}
			otherBlocker = true
		}

		wantBusy := otherBlocker || wantQueueBlocks
		beforeQueued := slices.Clone(row.Queued)
		beforeLen := len(row.Queued)
		beforeState := row.State
		beforePending := row.PendingInteractions
		rows := []proto.Session{row}
		peer := &switchProbePeer{check: func(map[string]string) map[string]any { return nil }}

		source := NewIdleSource(peer, time.Time{}, "owner", MachineActivity{ID: "box", Info: idleNodeInfo(), Sessions: rows}, cards, true, true, true)
		if busy := source.refusal == "session_busy_or_unknown"; busy != wantBusy {
			t.Fatalf("scenario=%s mode=%s own=%d relayed=%d queuedRelayed=%d: NewIdleSource refusal=%q, want busy=%t",
				scenario, mode, ownCount, relayedCount, queuedRelayed, source.refusal, wantBusy)
		}
		if !wantBusy && source.refusal != "" {
			t.Fatalf("scenario=%s mode=%s: unexpected non-empty refusal %q", scenario, mode, source.refusal)
		}

		listed := (MachineActivity{ID: "box", Name: "Box", Sessions: rows}).appendBlockers(nil, cards, "")
		if (len(listed) != 0) != wantBusy {
			t.Fatalf("scenario=%s mode=%s own=%d relayed=%d queuedRelayed=%d: appendBlockers=%+v, want busy=%t",
				scenario, mode, ownCount, relayedCount, queuedRelayed, listed, wantBusy)
		}

		if len(rows[0].Queued) != beforeLen || !slices.Equal(rows[0].Queued, beforeQueued) ||
			rows[0].QueuedRelayed != queuedRelayed || rows[0].State != beforeState ||
			rows[0].PendingInteractions != beforePending {
			t.Fatalf("entry points mutated caller row: got queued=%q relayed=%d state=%q pending=%d, want queued=%q relayed=%d state=%q pending=%d",
				rows[0].Queued, rows[0].QueuedRelayed, rows[0].State, rows[0].PendingInteractions,
				beforeQueued, queuedRelayed, beforeState, beforePending)
		}
	})
}

func TestResidentWorkDoesNotNeedNativeIdleForHubRestart(t *testing.T) {
	for _, capability := range []string{nodeproto.SessionHost, nodeproto.NodeResume} {
		for _, local := range []bool{true, false} {
			info := idleNodeInfo()
			info.Protocol = nodeproto.Version
			info.Capabilities = append(info.Capabilities, capability)
			m := MachineActivity{ID: "box", Info: info, Local: local, Sessions: []proto.Session{
				{SessionID: "turn", Status: proto.StatusWorking, Queued: []string{"ahead"}},
				{SessionID: "question", Status: proto.StatusBlocked, State: proto.StateNeedsYou},
			}}
			if rows := ActivityBusy(BusyFleet{Machines: []MachineActivity{m}}); len(rows) != 0 {
				t.Fatal(rows)
			}
			peer := &switchProbePeer{check: func(map[string]string) map[string]any { t.Error("asked a resident to drain"); return nil }}
			source := func(string) IdleSource { return NewIdleSource(peer, time.Time{}, "owner", m, nil, true, true, true) }
			for _, reserve := range []bool{false, true} {
				if err := CheckIdleRoster(time.Now().Add(time.Second), func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, reserve); err != nil {
					t.Fatal(err)
				}
			}
			if strict := NewIdleSource(peer, time.Time{}, "owner", m, nil, true, true, false); strict.refusal != "session_busy_or_unknown" {
				t.Fatal("controlled switch did not require idle sessions")
			}
		}
	}
}

type silentNode struct{ limit time.Time }

func (*silentNode) Done() <-chan struct{} { return nil }
func (n *silentNode) Call(ctx context.Context, _ string, _ any, _ any) error {
	n.limit, _ = ctx.Deadline()
	<-ctx.Done()
	return ctx.Err()
}

func TestNativeProofCannotOutliveRemainingGrace(t *testing.T) {
	var u Coordinator
	peer := &silentNode{}
	until := time.Now().Add(100 * time.Millisecond)
	err := u.idleCheck(until, func(deadline time.Time) error {
		return CheckIdleRoster(deadline, func() ([]int, error) { return []int{1}, nil }, func(int) IdleSource { return IdleSource{device: "slow", peer: peer, uid: "slow"} }, func() error { return nil }, true)
	})
	if err != nil || !peer.limit.Equal(until) || u.ForceRequested() {
		t.Fatalf("native deadline %v, want %v, refusal %v", peer.limit, until, err)
	}
}

type deadlineActivity struct {
	Activity
	items []BusyItem
}

func (a deadlineActivity) Busy() []BusyItem { return a.items }

// The ordinary update switch names the non-resident computer while its shared deadline is still ahead, and stops
// waiting once that deadline is over.
func TestHandoverDeadlineNamesBusyComputerThenReleases(t *testing.T) {
	items := []BusyItem{{MachineID: "studio", Machine: "Studio", Code: BusyConversationTurn}}
	u := &coordinator{FrontWait: NewFrontWait(nil, nil)}
	u.hub = HubPorts{Activity: deadlineActivity{items: items}}
	within := func(until time.Time) error {
		var blocked error
		_, _ = u.FrontWait.Handover(until, func() error {
			blocked = u.CanHandoverIdle(false)
			return nil
		})
		return blocked
	}

	err := within(time.Now().Add(time.Minute))
	device, reason, ok := IdleRefusalParts(err)
	if !ok || device != "studio" || reason != BusyConversationTurn {
		t.Fatalf("before the deadline blocked=%v (%q,%q,%v), want studio/%s", err, device, reason, ok, BusyConversationTurn)
	}
	if err := within(time.Now().Add(-time.Second)); err != nil {
		t.Fatalf("after the deadline the switch was released: %v", err)
	}
}

func TestUncertainSessionsShareOneComputerReason(t *testing.T) {
	m := MachineActivity{ID: "box", Sessions: []proto.Session{
		{SessionID: "working", Status: proto.StatusWorking},
		{SessionID: "unknown", State: proto.StateUnknown},
		{SessionID: "question", Status: proto.StatusIdle, State: proto.StateNeedsYou},
	}, Archived: []proto.Session{{SessionID: "unconfirmed"}}}
	got := ActivityBusy(BusyFleet{Machines: []MachineActivity{m}})
	if len(got) != 3 || got[0].SessionID != "working" || got[1].SessionID != "question" || got[2].MachineID != "box" || got[2].SessionID != "" || got[2].Code != BusyOther || got[2].Title == "" {
		t.Fatalf("restart blockers: %+v", got)
	}
}
