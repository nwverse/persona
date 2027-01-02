package push

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// sendFailure tells a start that never reached APNs (never sent, or refused with a status) from one nobody answered.
func TestSendFailureOutcome(t *testing.T) {
	refused := &relayRefusal{status: http.StatusUnprocessableEntity, msg: "apns 400", reason: "BadDeviceToken"}
	for _, tc := range []struct {
		name string
		err  error
		want Result
	}{
		{"registration changed", errRegistrationChanged, ResultRefused},
		{"request not made", fmt.Errorf("%w: %v", errNotSent, errors.New("bad URL")), ResultRefused},
		{"relay status", refused, ResultRefused},
		{"relay status after retries", fmt.Errorf("%w (%d tries)", refused, 3), ResultRefused},
		{"grant renewal failed", fmt.Errorf("%w; renewing the grant: %v", &relayRefusal{status: http.StatusUnauthorized}, errors.New("register: 500")), ResultRefused},
		{"no answer", fmt.Errorf("%w (%d tries)", errors.New("i/o timeout"), 3), ResultUnknown},
	} {
		if got := sendFailure(tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
