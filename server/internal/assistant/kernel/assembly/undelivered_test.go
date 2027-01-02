package assembly_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Health-disabled gate is an optional Host interface in undelivered, so the compiler does not require it. This
// drives KeepUndelivered through the real assembly Host: the port must reach that assertion and refuse the keep before
// any conversation, settings or store question.
func TestUndeliveredConversationDisabledPort(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMachine, gotSession string
	component := assembly.NewUndelivered(base, base, nil, assembly.UndeliveredPorts{
		ClaimSupervisorSettleLocked: func(undelivered.KeptMessage) func(context.Context) { return func(context.Context) {} },
		ConversationAvailable:       func(context.Context, string, string) error { return nil },
		ConversationDisabled: func(_ context.Context, machine, session string) bool {
			gotMachine, gotSession = machine, session
			return true
		},
		DrainQueued:              func(string, string) {},
		MarkSupervisorSettleKept: func(assistantwire.SessionRef, string, time.Time) {},
		MessageParams: func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
			return p.Params, nil
		},
		ReapSupervisorSettles: func(time.Time) {},
		WithOwnerRelayLater: func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
			return func(bool) {}, nil
		},
	})
	_, err := component.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"client_msg_id": "msg-1", "text": "hello"},
	})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeBadRequest || rpcErr.Message != "health module is disabled" {
		t.Fatalf("KeepUndelivered error = %v, want bad_request health module is disabled", err)
	}
	if gotMachine != "server" || gotSession != "conv1" {
		t.Fatalf("ConversationDisabled saw %q/%q, want server/conv1", gotMachine, gotSession)
	}
}
