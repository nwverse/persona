package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
					return (channelpace.DispatchState{}).DispatchSend(run, false, func() error {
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
	err := state.DispatchSend(run, false, send, save, seen)
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
		t.Fatalf("expected pending lookup, got %v", err)
	}
	saved.CheckSince = time.Time{}
	if err := json.Unmarshal(checkpoint, &saved); err != nil {
		t.Fatal(err)
	}
	state = channelpace.RestoreDispatch(saved.CheckSince, saved.RenewStart)
	if err := state.DispatchSend(run, true, send, save, seen); err != nil || sends != 1 || reads != 2 {
		t.Fatalf("after restore: sends=%d reads=%d error=%v", sends, reads, err)
	}
}

func TestDispatchSendCallTimeoutStillCheckpointsOnParentCtx(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
		parentCtx := t.Context()
		callCtx, cancel := context.WithTimeout(parentCtx, 3*time.Minute)
		defer cancel()
		var persisted channelpace.DispatchState
		sends, reads := 0, 0
		send := func() error {
			sends++
			<-callCtx.Done()
			return callCtx.Err()
		}
		save := func(next channelpace.DispatchState) error {
			if callCtx.Err() == nil {
				t.Fatal("expected callCtx to be expired")
			}
			saveCtx, saveCancel := context.WithTimeout(parentCtx, 10*time.Second)
			defer saveCancel()
			if saveCtx.Err() != nil {
				return saveCtx.Err()
			}
			persisted = next
			return nil
		}
		seen := func(proto.SessionEchoParams) bool {
			probeCtx, probeCancel := context.WithTimeout(parentCtx, 10*time.Second)
			defer probeCancel()
			if probeCtx.Err() != nil {
				t.Fatalf("probeCtx expired: %v", probeCtx.Err())
			}
			reads++
			return reads == 2
		}
		err := (channelpace.DispatchState{}).DispatchSend(run, false, send, save, seen)
		if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
			t.Fatalf("expected retry after timeout checkpoint, got %v", err)
		}
		checkSince, _ := persisted.Checkpoint()
		if checkSince.IsZero() {
			t.Fatal("check_since was not persisted after call timeout")
		}
		// Retry using the persisted state must only probe echo and never call send again.
		if err := persisted.DispatchSend(run, true, send, save, seen); err != nil || sends != 1 || reads != 2 {
			t.Fatalf("retry after timeout: err=%v sends=%d reads=%d", err, sends, reads)
		}
	})
}

func TestAdmissionStartRenewsOnlyDefiniteRefusal(t *testing.T) {
	var state channelpace.DispatchState
	saves, leases := 0, 0
	save := func(next channelpace.DispatchState) error { state = next; saves++; return nil }
	renew := func() error { leases++; return nil }
	lang := func() i18n.Lang { return i18n.En }
	start := func() (proto.Session, error) { return proto.Session{}, &rpc.Error{Code: "machine_offline"} }
	_, err := state.DispatchStart(time.Now(), true, false, renew, start, save, lang)
	_, renewStart := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || !renewStart {
		t.Fatalf("lost refusal: %v", err)
	}
	// After definite refusal, the next attempt renews the lease first.
	// When that start is in doubt with a valid epoch, it retries the SAME lease without renewing.
	_, err = state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		if _, renew := state.Checkpoint(); renew || saves != 2 || leases != 1 {
			t.Fatal("replacement lease was not committed first")
		}
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	_, renewAfter := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || renewAfter || leases != 1 {
		t.Fatalf("in-doubt start with epoch must retry same lease without renewing: err=%v renew=%v leases=%d", err, renewAfter, leases)
	}
	// Subsequent retry on the same lease retrieves the cached receipt.
	sess, err := state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		return proto.Session{SessionID: "sess-1", MachineID: "worker"}, nil
	}, save, lang)
	if err != nil || sess.SessionID != "sess-1" || leases != 1 {
		t.Fatalf("lease receipt retrieval failed: sess=%+v err=%v leases=%d", sess, err, leases)
	}
}

func TestAdmissionStartInDoubtTerminals(t *testing.T) {
	lang := func() i18n.Lang { return i18n.En }
	save := func(channelpace.DispatchState) error { return nil }
	renew := func() error { t.Fatal("must not renew lease"); return nil }

	// 1. Expired epoch (CodeChannelStartEpoch) terminates immediately with Unconfirmed.
	_, err := (channelpace.DispatchState{}).DispatchStart(time.Now(), true, false, renew, func() (proto.Session, error) {
		return proto.Session{}, &rpc.Error{Code: assistantwire.CodeChannelStartEpoch}
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("expired epoch err=%v, want Unconfirmed", err)
	}

	// 2. Legacy node without epoch terminates immediately with Unconfirmed on DeliveryInDoubt.
	_, err = (channelpace.DispatchState{}).DispatchStart(time.Now(), false, false, renew, func() (proto.Session, error) {
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("no-epoch in-doubt err=%v, want Unconfirmed", err)
	}

	// 3. Past channel.QueuedMost terminates with Unconfirmed even with epoch.
	_, err = (channelpace.DispatchState{}).DispatchStart(time.Now().Add(-channel.QueuedMost-time.Second), true, true, renew, func() (proto.Session, error) {
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("expired QueuedMost err=%v, want Unconfirmed", err)
	}

	// 4. Replay of in-flight start encountering transient offline keeps renewStart=false.
	var state channelpace.DispatchState
	_, err = state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		return proto.Session{}, &rpc.Error{Code: "machine_offline"}
	}, func(next channelpace.DispatchState) error {
		state = next
		t.Fatal("in-flight replay must not save renewStart=true")
		return nil
	}, lang)
	_, renewStart := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || renewStart {
		t.Fatalf("in-flight transient err=%v renewStart=%v, want Retry and renewStart=false", err, renewStart)
	}
}

func TestDispatchSendReplayChecksEchoOnFailure(t *testing.T) {
	run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
	var state channelpace.DispatchState
	sends, reads := 0, 0
	err := state.DispatchSend(run, true, func() error {
		sends++
		return &rpc.Error{Code: "client_msg_id_reused"}
	}, func(channelpace.DispatchState) error {
		t.Fatal("should not save checkSince when echo already confirms delivery")
		return nil
	}, func(p proto.SessionEchoParams) bool {
		reads++
		return p.SessionID == "conversation" && p.ClientMsgID == "input"
	})
	if err != nil || sends != 1 || reads != 1 {
		t.Fatalf("replay echo confirmation failed: err=%v sends=%d reads=%d", err, sends, reads)
	}
}

func TestRetryPreparationAndObserveSince(t *testing.T) {
	var observed time.Time
	since := channelpace.ObserveSince(&observed, time.Time{})
	if since.IsZero() || !since.Equal(observed) {
		t.Fatalf("zero accepted_at did not fall back to first observation: since=%v observed=%v", since, observed)
	}
	for _, err := range []error{
		context.DeadlineExceeded,
		io.EOF,
		&rpc.Error{Code: "node_restarting"},
		&rpc.Error{Code: "machine_offline"},
	} {
		got := channelpace.RetryPreparation(err, since)
		if _, ok := errors.AsType[*channelpace.Retry](got); !ok {
			t.Errorf("RetryPreparation(%v) = %v, want Retry", err, got)
		}
	}
	if got := channelpace.RetryPreparation(context.Canceled, since); !errors.Is(got, context.Canceled) {
		t.Errorf("RetryPreparation(Canceled) = %v, want Canceled", got)
	}
	if _, ok := errors.AsType[*channelpace.Retry](channelpace.RetryPreparation(context.Canceled, since)); ok {
		t.Error("RetryPreparation must not wrap context.Canceled as Retry")
	}
}

func TestDeliveryLoopWakeDoesNotAdvanceBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recovery channelpace.Recovery
		loop := recovery.NewDeliveryLoop()
		var times []time.Time
		start := time.Now()
		deliver := func(context.Context) error {
			loop.Watch("worker")
			times = append(times, time.Now())
			if len(times) < 3 {
				return errors.New("still warming")
			}
			return nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			loop.Run(t.Context(), nil, deliver, nil, func(error) {})
		}()
		synctest.Wait()
		if len(times) != 1 {
			t.Fatalf("attempt 1 count = %d", len(times))
		}
		// Wake via NodeRecovered after 1s; next wait must stay at 5s (not 10s).
		<-time.After(time.Second)
		recovery.NodeRecovered("alias", "worker")
		synctest.Wait()
		if len(times) != 2 {
			t.Fatalf("attempt 2 count = %d", len(times))
		}
		<-time.After(5 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatalf("backoff jumped past 5s after wake: elapsed=%v attempts=%d", time.Since(start), len(times))
		}
		if len(times) != 3 || times[2].Sub(times[1]) != 5*time.Second {
			t.Fatalf("wait after wake = %v, want 5s", times[2].Sub(times[1]))
		}
	})
}
