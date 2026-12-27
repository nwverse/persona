package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDeliveryFailures(t *testing.T) {
	for _, code := range []string{"node_restarting", "node_reconnecting", "machine_offline", "no_device", "assistant_offline", "busy", "conversation_busy", "compacting", "runtime_away", "handover"} {
		for data, want := range map[string]DeliveryFailure{
			"": DeliveryNotReachedTransient, `{"delivered":"none"}`: DeliveryNotReachedTransient,
			`{"delivered":"unknown"}`: DeliveryInDoubt, `{"delivered":"yes"}`: DeliveryInDoubt,
			`{"queued":true}`: DeliveryInDoubt, `{"delivered":false}`: DeliveryInDoubt,
		} {
			err := &rpc.Error{Code: code, Data: json.RawMessage(data)}
			if got := ClassifyDeliveryError(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%s %s: got %v, want %v", code, data, got, want)
			}
		}
	}
	for want, cases := range map[DeliveryFailure][]error{
		DeliveryNotReachedTransient: {ErrOffline, ErrReconnecting, rpc.ErrSuspended, rpc.NotSent(context.DeadlineExceeded)},
		DeliveryInDoubt:             {context.DeadlineExceeded, io.EOF, rpc.NotSent(rpc.ErrDropped), errors.Join(&rpc.Error{Code: "busy"}, rpc.ErrDropped), &rpc.Error{Code: "channel_send_in_doubt"}, &rpc.Error{Code: "channel_start_epoch_changed"}},
		DeliveryPermanentRefusal:    {rpc.NotSent(rpc.ErrMessageTooLarge), &rpc.Error{Code: "conversation_deleted"}, &rpc.Error{Code: "client_msg_id_reused"}, &rpc.Error{Code: "forbidden"}, errors.New("HTTP 409")},
	} {
		for _, err := range cases {
			if got := ClassifyDeliveryError(err); got != want {
				t.Errorf("%#v: got %v, want %v", err, got, want)
			}
		}
	}
}
