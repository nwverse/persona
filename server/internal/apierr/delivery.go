package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrDeviceInventoryUnavailable marks a failed lookup before a target was selected.
var ErrDeviceInventoryUnavailable = errors.New("device inventory unavailable")

// DeliveryFailure determines what the owner of a failed send may do next.
// Reuse the session receipt states so every consumer uses the same vocabulary.
type DeliveryFailure = proto.SessionDeliveryState

const (
	DeliveryPermanentRefusal    = proto.SessionDeliveryRejected
	DeliveryNotReachedTransient = proto.SessionDeliveryNotSent
	DeliveryInDoubt             = proto.SessionDeliveryUnknown
)

// ClassifyDeliveryError is for failed writes. Only a proven temporary refusal
// permits another attempt. An ambiguous receipt permits read-only lookup.
func ClassifyDeliveryError(err error) DeliveryFailure {
	var completed interface{ SessionWriteCompleted() bool }
	if errors.Is(err, rpc.ErrDropped) || errors.As(err, &completed) && completed.SessionWriteCompleted() {
		return DeliveryInDoubt
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		var receipt proto.SessionSendReceipt
		if len(re.Data) > 0 && json.Unmarshal(re.Data, &receipt) != nil ||
			receipt.Delivered != "" && receipt.Delivered != "none" ||
			receipt.OK || receipt.Queued || receipt.Held || receipt.Waits || receipt.Compact || receipt.Compacted || receipt.Duplicate {
			return DeliveryInDoubt
		}
		switch re.Code {
		case assistantwire.CodeChannelSendInDoubt, assistantwire.CodeChannelStartEpoch, assistantwire.CodeDeliveryUnknown,
			proto.CodeStartOutcomeUnknown, proto.CodeEchoUnconfirmed:
			return DeliveryInDoubt
		case devicewire.CodeNodeClosed, devicewire.CodeDeadline:
			if receipt.Delivered != "none" {
				return DeliveryInDoubt
			}
		case devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting, devicewire.CodeNoDevice,
			assistantwire.CodeAssistantOffline, assistantwire.CodeTryAgain, "stale_connection", "hub_stopping":
			return DeliveryNotReachedTransient
		}
		if IsNodeBusyRefusal(re.Code) {
			return DeliveryNotReachedTransient
		}
		if re.Code != "" {
			return DeliveryPermanentRefusal
		}
	}
	switch {
	case errors.Is(err, rpc.ErrMessageTooLarge):
		return DeliveryPermanentRefusal
	case errors.Is(err, ErrOffline), errors.Is(err, ErrDeviceInventoryUnavailable), errors.Is(err, rpc.ErrNotSent), errors.Is(err, rpc.ErrSuspended):
		return DeliveryNotReachedTransient
	case errors.Is(err, rpc.ErrClosed), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return DeliveryInDoubt
	}
	// Older relays preserve only the canonical transport message.
	if err != nil {
		switch err.Error() {
		case rpc.ErrClosed.Error(), context.DeadlineExceeded.Error(), context.Canceled.Error(), io.EOF.Error():
			return DeliveryInDoubt
		case "not connected to the hub", "hub stopping", ErrOffline.Error(), ErrReconnecting.Error(), rpc.ErrSuspended.Error():
			return DeliveryNotReachedTransient
		}
	}
	return DeliveryPermanentRefusal
}
