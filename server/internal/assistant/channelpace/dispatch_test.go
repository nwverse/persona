package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAdmissionNodeRecovery(t *testing.T) {
	for _, code := range []string{"node_restarting", "machine_offline", "busy"} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var recovery channelpace.Recovery
				loop := recovery.NewDeliveryLoop()
				run := channel.Run{MachineID: "worker", SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
				attempts := 0
				deliver := func(context.Context) error {
					loop.Watch(run.MachineID)
					return (channelpace.DispatchState{}).DispatchSend(run, func() error {
						attempts++
						if attempts == 1 {
							return &rpc.Error{Code: code}
						}
						return nil
					}, nil, nil)
				}
				prev := make(chan struct{})
				done := make(chan struct{})
				go func() {
					defer close(done)
					loop.Run(t.Context(), prev, deliver, nil, func(err error) {
						if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
							t.Errorf("terminal failure: %v", err)
						}
					})
				}()
				synctest.Wait()
				if attempts != 0 {
					t.Fatal("overtook predecessor")
				}
				close(prev)
				synctest.Wait()
				recovery.NodeRecovered("other")
				synctest.Wait()
				if attempts != 1 {
					t.Fatalf("attempts before recovery = %d", attempts)
				}
				recovery.NodeRecovered("worker")
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("matching reconnect did not interrupt backoff")
				}
				if attempts != 2 || time.Since(run.Started) != 0 {
					t.Fatalf("attempts = %d, elapsed = %v", attempts, time.Since(run.Started))
				}
			})
		})
	}
}

func TestAdmissionUncertainCheckpointOnlyReadsEcho(t *testing.T) {
	run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
	var checkpoint []byte
	var saved struct {
		CheckSince time.Time `json:"check_since,omitzero"`
		RenewStart bool      `json:"renew_start,omitempty"`
	}
	save := func(state channelpace.DispatchState) error {
		var err error
		saved.CheckSince, saved.RenewStart = state.Checkpoint()
		checkpoint, err = json.Marshal(saved)
		return err
	}
	sends, reads := 0, 0
	send := func() error {
		sends++
		return &rpc.Error{Code: "node_restarting", Data: []byte(`{"delivered":"unknown"}`)}
	}
	seen := func(p proto.SessionEchoParams) bool {
		if p.SessionID != "conversation" || p.ClientMsgID != "input" {
			t.Fatal("wrong echo key")
		}
		reads++
		return reads == 2
	}
	var state channelpace.DispatchState
	err := state.DispatchSend(run, send, save, seen)
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
		t.Fatalf("expected pending lookup, got %v", err)
	}
	saved.CheckSince = time.Time{}
	if err := json.Unmarshal(checkpoint, &saved); err != nil {
		t.Fatal(err)
	}
	state = channelpace.RestoreDispatch(saved.CheckSince, saved.RenewStart)
	if err := state.DispatchSend(run, send, save, seen); err != nil || sends != 1 || reads != 2 {
		t.Fatalf("after restore: sends=%d reads=%d error=%v", sends, reads, err)
	}
}

func TestAdmissionStartRenewsOnlyDefiniteRefusal(t *testing.T) {
	var state channelpace.DispatchState
	saves, leases := 0, 0
	save := func(next channelpace.DispatchState) error { state = next; saves++; return nil }
	renew := func() error { leases++; return nil }
	lang := func() i18n.Lang { return i18n.En }
	start := func() (proto.Session, error) { return proto.Session{}, &rpc.Error{Code: "machine_offline"} }
	_, err := state.DispatchStart(time.Now(), false, renew, start, save, lang)
	_, renewStart := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || !renewStart {
		t.Fatalf("lost refusal: %v", err)
	}
	_, err = state.DispatchStart(time.Now(), false, renew, func() (proto.Session, error) {
		if _, renew := state.Checkpoint(); renew || saves != 2 || leases != 1 {
			t.Fatal("replacement lease was not committed first")
		}
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	if _, renew := state.Checkpoint(); !errors.Is(err, channelpace.Unconfirmed{}) || renew {
		t.Fatalf("ambiguous start: %v", err)
	}
}
