package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestChannelOutcomeOnlyExplicitRefusalCanRelease(t *testing.T) {
	unknown := &rpc.Error{Code: "echo_unconfirmed", Data: json.RawMessage(`{"delivered":"unknown"}`)}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"ack", nil, db.SendStateDelivered},
		{"not_sent", rpc.NotSent(context.DeadlineExceeded), ""},
		{"not_written", rpc.ErrNotWritten, ""},
		{"refused", &rpc.Error{Code: "not_delivered", Data: json.RawMessage(`{"delivered":"none"}`)}, ""},
		{"dialog", &rpc.Error{Code: "dialog_open"}, ""},
		{"connection", errors.New("connection ended"), db.SendStateUnknown},
		{"deadline", context.DeadlineExceeded, db.SendStateUnknown},
		{"dropped", rpc.NotSent(rpc.ErrDropped), db.SendStateUnknown},
		{"lost_reply", unknown, db.SendStateUnknown},
		{"ambiguous", rpc.NotSent(unknown), db.SendStateUnknown},
		{"no_evidence", &rpc.Error{Code: "echo_unconfirmed"}, db.SendStateUnknown},
		{"bad_receipt", &rpc.Error{Data: json.RawMessage(`{"delivered":false}`)}, db.SendStateUnknown},
		{"accepted", &rpc.Error{Data: json.RawMessage(`{"delivered":"later"}`)}, db.SendStateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelOutcome(tc.err); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
