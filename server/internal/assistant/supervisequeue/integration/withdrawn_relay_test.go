//go:build !windows

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Scope the receiver's refusal to its original identity, including across restarts.
type withdrawnHub struct {
	*setupTestHub
	failure error
}

func (h *withdrawnHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceAssistantSend {
		var input struct {
			OnceID  string `json:"once_id"`
			Session string `json:"session_id"`
		}
		if err := json.Unmarshal(call.Params, &input); err != nil {
			return nil, err
		}
		if input.Session == "target" {
			var err error
			if input.OnceID == "relay-first" {
				err = h.failure
			}
			h.setFail(input.Session, err)
		}
	}
	return h.setupTestHub.DeviceCall(ctx, call)
}

func TestWithdrawnRelayReceipt(t *testing.T) {
	js, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for the runtime fixture")
	}
	for _, scenario := range []string{"waiting", "running", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, js, "testdata/withdrawn-relay.mjs", dir, scenario)
			cmd.Env = []string{"HOME=" + dir, "PERSONA_HOME=" + dir, "PATH=/usr/bin:/bin"}
			out, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					t.Log(string(exit.Stderr))
				}
				t.Fatal(err)
			}
			var receipt rpc.Error
			if err := json.Unmarshal(out, &receipt); err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			var deliveries sessionexec.Deliveries
			_, failure := deliveries.OnceQueued("relay-first", func() (sessionexec.QueueReceipt, error) { return sessionexec.QueueReceipt{}, &receipt })
			if scenario == "waiting" {
				if receipt.Code != "input_dismissed" || !sessionexec.ConfirmedNotDelivered(failure) {
					t.Errorf("waiting receipt = %s", out)
				}
			} else if receipt.Code != "cancelled" || !sessionexec.MaybeDelivered(failure) {
				t.Fatalf("uncertain receipt = %s", out)
			}
			if scenario != "waiting" {
				var coded *rpc.Error
				var data struct{ Withdrawn bool }
				if !errors.As(failure, &coded) || json.Unmarshal(coded.Data, &data) != nil || !data.Withdrawn {
					t.Fatalf("withdrawal not identifiable after node classification: %s", out)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				st := newSetupTestStore()
				hub := &withdrawnHub{newSetupTestHub(newFakeClock(time.Now())), failure}
				hub.sessions = []proto.Session{{SessionID: "target", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, {SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
				at := time.Now().UTC().Add(-time.Hour)
				head := map[string]any{"from": "sender", "tool": "conversation_send", "text": "status check", "at": at, "once_id": "relay-first", "tried_at": at, "doubted_at": at, "looks": 2}
				next := map[string]any{"from": "other", "tool": "conversation_send", "text": "next", "at": time.Now().UTC(), "once_id": "relay-next"}
				st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"target": {head, next}}})
				start := func() *assistant.Service {
					return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
				}
				refresh := func(s *assistant.Service) {
					s.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
					synctest.Wait()
				}
				svc := start()
				refresh(svc)
				if scenario != "waiting" {
					defer svc.Close()
					q := savedQueueHeads(st, "target")
					if len(q) != 2 || len(hub.deliveredTo("sender")) != 0 || len(savedQueueHeads(st, "sender")) != 0 {
						t.Fatalf("uncertainty retired a message or notified the sender: %v", q)
					}
					return
				}
				refresh(svc)
				svc.Close()
				restarted := start()
				defer restarted.Close()
				refresh(restarted)
				<-time.After(time.Minute)
				refresh(restarted)
				notices := hub.deliveredTo("sender")
				if len(notices) != 1 || !strings.Contains(notices[0].Text, "status check") || !strings.Contains(notices[0].Text, "not delivered") {
					t.Fatalf("sender notices = %v", notices)
				}
				if got := hub.deliveredTo("target"); len(got) != 1 || got[0].OnceID != "relay-next" || hub.attemptCount("target") != 2 || len(savedQueueHeads(st, "target")) != 0 {
					t.Fatalf("unexpected sends %v, attempts %v", got, hub.attemptsFor("target"))
				}
			})
		})
	}
}
