package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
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
				return NewIdleSource(peer, connected, idleNodeInfo(), "owner", "box", rows, nil, mode != "offline", mode != "warm")
			}
			if err := CheckIdleRoster(func() ([]string, error) { return roster, nil }, source, func() error { return nil }, true); (err == nil) != (mode == "quiet") {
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
		return NewIdleSource(peer, t0, idleNodeInfo(), "owner", "box", []proto.Session{}, nil, true, true)
	}
	if err := CheckIdleRoster(func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, false); err != nil || checks != 1 {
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
			err := CheckIdleRoster(roster, func(string) IdleSource { return IdleSource{} }, busy, true)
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
		return NewIdleSource(peer, time.Time{}, info, "owner", "box", []proto.Session{}, nil, true, true)
	}
	if err := CheckIdleRoster(func() ([]string, error) { return []string{"box"}, nil }, source, func() error { return nil }, true); err == nil ||
		err.Error() != "device \"box\": native_idle_unsupported" {
		t.Errorf("legacy readiness refusal=%v", err)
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
			source := NewIdleSource(peer, time.Time{}, idleNodeInfo(), "owner", "box", rows, nil, true, true)
			if busy := source.refusal == "session_busy_or_unknown"; busy != tc.busy {
				t.Errorf("idle check refusal %q, want busy=%t", source.refusal, tc.busy)
			}
			listed := AppendSwitchBlockers(nil, "box", "Box", rows, nil, func(proto.Session) string { return "title" })
			if (len(listed) != 0) != tc.busy {
				t.Errorf("busy list %+v, want busy=%t", listed, tc.busy)
			}
			if len(rows[0].Queued) != queued || rows[0].QueuedRelayed != tc.row.QueuedRelayed {
				t.Errorf("the check changed the kept row: %+v", rows[0])
			}
		})
	}
}

func TestPlannedSwitchQueueRelayedProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		own := rapid.SliceOfN(rapid.String(), 0, 6).Draw(t, "own")
		relayed := rapid.SliceOfN(rapid.String(), 0, 6).Draw(t, "relayed")
		queued := append(slices.Clone(own), relayed...)
		before := slices.Clone(queued)
		rows := []proto.Session{{SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
			Queued: queued, QueuedRelayed: uint16(len(relayed))}}
		wantBusy := len(own) > 0
		peer := &switchProbePeer{}
		source := NewIdleSource(peer, time.Time{}, idleNodeInfo(), "owner", "box", rows, nil, true, true)
		if busy := source.refusal == "session_busy_or_unknown"; busy != wantBusy {
			t.Fatalf("idle check refusal %q, want busy=%t", source.refusal, wantBusy)
		}
		listed := AppendSwitchBlockers(nil, "box", "Box", rows, nil, func(proto.Session) string { return "title" })
		if busy := len(listed) != 0; busy != wantBusy {
			t.Fatalf("busy list %+v, want busy=%t", listed, wantBusy)
		}
		if len(rows[0].Queued) != len(before) || !slices.Equal(rows[0].Queued, before) ||
			rows[0].QueuedRelayed != uint16(len(relayed)) {
			t.Fatalf("the check changed the kept row: %+v", rows[0])
		}
	})
}
