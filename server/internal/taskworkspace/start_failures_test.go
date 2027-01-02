package taskworkspace

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartFailedForSureRequiresNoDeliveryAndNoKeptTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "transport error", err: errors.New("connection lost")},
		{name: "missing delivery evidence", err: &rpc.Error{Code: "start_refused"}},
		{name: "unknown delivery", err: &rpc.Error{Data: []byte(`{"delivered":"unknown"}`)}},
		{name: "malformed evidence", err: &rpc.Error{Data: []byte(`{`)}},
		{name: "refused before dispatch", err: &rpc.Error{Data: []byte(`{"delivered":"none"}`)}, want: true},
		{name: "kept pane", err: &rpc.Error{Data: []byte(`{"delivered":"none","pane":"pane-1"}`)}},
		{name: "kept until", err: &rpc.Error{Data: []byte(`{"delivered":"none","kept_until":"2026-12-31T00:00:00Z"}`)}},
		{name: "unreadable kept detail follows original refusal evidence", err: &rpc.Error{Data: []byte(`{"delivered":"none","pane":7}`)}, want: true},
		{name: "wrapped refusal", err: fmt.Errorf("start: %w", &rpc.Error{Data: []byte(`{"delivered":"none"}`)}), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StartFailedForSure(tc.err); got != tc.want {
				t.Fatalf("StartFailedForSure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
