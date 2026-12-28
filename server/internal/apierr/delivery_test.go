package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type completedWriteErr struct{}

func (completedWriteErr) Error() string               { return "write completed" }
func (completedWriteErr) SessionWriteCompleted() bool { return true }

func TestDeliveryFailures(t *testing.T) {
	for _, code := range []string{"node_restarting", "node_reconnecting", "machine_offline", "no_device", "assistant_offline", "busy", "conversation_busy", "compacting", "runtime_away", "handover"} {
		for data, want := range map[string]DeliveryFailure{
			"":                        DeliveryNotReachedTransient,
			`{"delivered":"none"}`:    DeliveryNotReachedTransient,
			`{"delivered":"unknown"}`: DeliveryInDoubt,
			`{"delivered":"yes"}`:     DeliveryInDoubt,
			`{"queued":true}`:         DeliveryInDoubt,
			`{"delivered":false}`:     DeliveryInDoubt,
			`{"delivered":null}`:      DeliveryInDoubt,
			`{"delivered":1}`:         DeliveryInDoubt,
		} {
			err := &rpc.Error{Code: code, Data: json.RawMessage(data)}
			if got := ClassifyDeliveryError(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%s %s: got %v, want %v", code, data, got, want)
			}
		}
	}
	for _, code := range []string{devicewire.CodeDeadline, devicewire.CodeNodeClosed} {
		for data, want := range map[string]DeliveryFailure{
			"":                                       DeliveryInDoubt,
			`{}`:                                     DeliveryInDoubt,
			`{"delivered":null}`:                     DeliveryInDoubt,
			`{"delivered":1}`:                        DeliveryInDoubt,
			`{"delivered":"unknown"}`:                DeliveryInDoubt,
			`{"delivered":"none"}`:                   DeliveryNotReachedTransient,
			`{"delivered":"none","retryable":true}`:  DeliveryNotReachedTransient,
			`{"delivered":"none","retryable":false}`: DeliveryPermanentRefusal,
			`{"delivered":"none","queued":true}`:     DeliveryInDoubt,
		} {
			err := &rpc.Error{Code: code, Data: json.RawMessage(data)}
			if got := ClassifyDeliveryError(err); got != want {
				t.Errorf("%s %s: got %v, want %v", code, data, got, want)
			}
		}
	}
	for want, cases := range map[DeliveryFailure][]error{
		DeliveryNotReachedTransient: {
			ErrOffline, ErrReconnecting, fmt.Errorf("wrapped: %w", ErrReconnecting), rpc.ErrSuspended,
			rpc.NotSent(context.DeadlineExceeded),
			rpc.NotSent(&rpc.Error{Code: rpc.CodeLimitExceeded, Data: json.RawMessage(`{"delivered":"none","not_dispatched":true}`)}),
			rpc.NotSent(&rpc.Error{Code: "custom_refusal"}),
		},
		DeliveryInDoubt: {
			context.DeadlineExceeded, io.EOF, rpc.NotSent(rpc.ErrDropped),
			rpc.NotSent(completedWriteErr{}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"unknown"}`)}),
			rpc.NotSent(&rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":null}`)}),
			errors.Join(&rpc.Error{Code: "busy"}, rpc.ErrDropped),
			&rpc.Error{Code: "channel_send_in_doubt"},
			&rpc.Error{Code: "channel_start_epoch_changed"},
		},
		DeliveryPermanentRefusal: {
			rpc.NotSent(rpc.ErrMessageTooLarge),
			&rpc.Error{Code: "conversation_deleted"}, &rpc.Error{Code: "client_msg_id_reused"},
			&rpc.Error{Code: "forbidden"}, errors.New("HTTP 409"),
		},
	} {
		for _, err := range cases {
			if got := ClassifyDeliveryError(err); got != want {
				t.Errorf("%#v: got %v, want %v", err, got, want)
			}
		}
	}
}

func TestRestartingAndHeldNotWritten(t *testing.T) {
	for data, want := range map[string]bool{
		"": true, `{"delivered":"none"}`: true,
		`{"delivered":"yes"}`: false, `{"delivered":"unknown"}`: false,
		`{"queued":true}`: false, `{"delivered":null}`: false,
	} {
		err := &rpc.Error{Code: nodeproto.CodeRestarting, Data: json.RawMessage(data)}
		if IsRestartingRefusal(err) != want || IsHeldNotWritten(err) != want {
			t.Errorf("restart %s: restarting=%v held=%v, want %v", data, IsRestartingRefusal(err), IsHeldNotWritten(err), want)
		}
	}
	if IsHeldNotWritten(&rpc.Error{Code: "busy"}) {
		t.Error("busy refusal must not be treated as held-not-written")
	}
	if IsHeldNotWritten(rpc.ErrNotWritten) || IsHeldNotWritten(rpc.ErrClosed) || IsHeldNotWritten(rpc.NotSent(rpc.ErrDropped)) {
		t.Error("ambiguous transport error must not be treated as held-not-written")
	}
	if !IsHeldNotWritten(ErrOffline) || !IsHeldNotWritten(rpc.NotSent(rpc.ErrClosed)) || !IsHeldNotWritten(rpc.ErrSuspended) {
		t.Error("offline/not-sent/suspended must be eligible for holding")
	}
}
