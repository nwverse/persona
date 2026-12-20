package hub

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type switchProbePeer struct {
	nodeCaller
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
	pub := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, pub, "release")
	for _, mode := range []string{"offline", "warm", "unknown", "missing", "timeout", "native-work", "reconnected", "new-machine", "late-work", "late-timeout", "quiet"} {
		t.Run(mode, func(t *testing.T) {
			m.mu.Lock()
			m.info.MachineUID = "node"
			m.listedOnce = true
			m.online = mode != "offline"
			m.connectedAt = time.Now()
			m.warmUntil = time.Time{}
			if mode == "warm" {
				m.warmUntil = time.Now().Add(time.Minute)
			}
			m.sessions = []proto.Session{{SessionID: "s", Status: proto.StatusDone}}
			if mode == "unknown" {
				m.sessions[0].State = proto.StateUnknown
			}
			m.peer = &switchProbePeer{check: func(p map[string]string) map[string]any {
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
						m.mu.Lock()
						m.connectedAt = m.connectedAt.Add(time.Second)
						m.mu.Unlock()
					case "new-machine":
						other := newMachine(h, MachineConfig{ID: "added"})
						h.fleet.mu.Lock()
						h.machines = append(h.machines, other)
						h.fleet.mu.Unlock()
					}
					return map[string]any{"proof": "one-shot"}
				}
				if mode == "late-timeout" {
					return nil
				}
				if mode == "late-work" {
					setSessions(m, proto.Session{SessionID: "s", Status: proto.StatusWorking})
				}
				return map[string]any{"held": p["confirm"] == "one-shot"}
			}}
			m.mu.Unlock()
			if mode == "new-machine" {
				defer func() { h.fleet.mu.Lock(); h.machines = h.machines[:len(h.machines)-1]; h.fleet.mu.Unlock() }()
			}
			if got := h.verifyIdleRelease(); got != (mode == "quiet") {
				t.Fatalf("%s authorized=%t", mode, got)
			}
		})
	}
}
