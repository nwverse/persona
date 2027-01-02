package agyinput

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/rpc"
)

// outsideRefusalCode is the code of the refusal err carries, "" when it carries none.
func outsideRefusalCode(err error) string {
	var coded *rpc.Error
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

// A call that went out and got no answer may have reached agy: it is said as maybe delivered, so the echo record stays
// and nothing resends it; any other failure is a refusal with nothing delivered.
func TestAgyOutsideErrorSaysWhatMayHaveArrived(t *testing.T) {
	if err := DeliveryError(ErrUnconfirmed); !sessionexec.MaybeDelivered(err) {
		t.Fatalf("no answer: %v", err)
	}
	if err := DeliveryError(errors.New("HTTP 401, unauthenticated")); outsideRefusalCode(err) != termflow.NotDelivered || sessionexec.MaybeDelivered(err) {
		t.Fatalf("a refused call: %v", err)
	}
}
