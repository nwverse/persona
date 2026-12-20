package updateprogram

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
				if mode == "offline" || mode == "warm" {
					return IdleSource{}
				}
				return NewIdleSource(peer, connected, "node", "owner", rows)
			}
			if got := VerifyIdleRoster(func() []string { return roster }, source, func() bool { return false }, true); got != (mode == "quiet") {
				t.Fatalf("%s authorized=%t", mode, got)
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
	source := func(string) IdleSource { return NewIdleSource(peer, t0, "node", "owner", []proto.Session{}) }
	if !VerifyIdleRoster(func() []string { return []string{"box"} }, source, func() bool { return false }, false) || checks != 1 {
		t.Fatal("a speculative precheck must inspect once without reserving")
	}
}
