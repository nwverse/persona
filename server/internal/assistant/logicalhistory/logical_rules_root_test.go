//go:build !assistant_shard || assistant_fleet

package logicalhistory_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	return logicalhistory.LogicalNodeOperation(c, operation)
}

func logicalHandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	return logicalhistory.HandoffExecution(row, c, items)
}

func logicalNotTaken(err error) bool { return logicalhistory.LogicalNotTaken(err) }

func TestLogicalOperationReceiptIsScopedToConversation(t *testing.T) {
	first := &db.LogicalConversation{MachineID: "m", SessionID: "first"}
	second := &db.LogicalConversation{MachineID: "m", SessionID: "second"}
	if logicalNodeOperation(first, "same-id") == logicalNodeOperation(second, "same-id") {
		t.Fatal("two conversations shared a physical start receipt")
	}
	if logicalNodeOperation(first, "same-id") != logicalNodeOperation(first, "same-id") {
		t.Fatal("receipt changed after restart")
	}
}

func TestLogicalHandoffExecution(t *testing.T) {
	items := []proto.Item{{Role: "assistant", Kind: proto.KindText, Model: "model-alpha"}}
	c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 1}
	launcher, model := logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "primary-launcher"}, c, items)
	if launcher != "primary-launcher" || model != "model-alpha" {
		t.Fatalf("execution = (%q, %q), want (primary-launcher, model-alpha)", launcher, model)
	}

	// For an epoch-1 session the persisted row model is authoritative over a trailing transcript model.
	_, model = logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "agy", Model: "gemini-helium-high"}, c, items)
	if model != "gemini-helium-high" {
		t.Fatalf("handoff model = %q, want persisted row model gemini-helium-high", model)
	}

	// The early tail probe reads only the generic trailing-tool-handoff page.
	if got := logicalhistory.EarlyHandoffTailLimit(proto.Session{Launcher: "agy", Model: "gemini-helium-high"}, c); got != 0 {
		t.Fatalf("ordinary row needs no tail probe, got %d", got)
	}
	if got := logicalhistory.EarlyHandoffTailLimit(proto.Session{Launcher: "claude", TurnErrorAfterWork: true}, c); got != 40 {
		t.Fatalf("trailing tool handoff needs a 40-item tail, got %d", got)
	}
}

func TestLogicalPhysicalDeliveryRequiresPositiveRefusalEvidence(t *testing.T) {
	for _, tc := range []struct {
		err     error
		refused bool
	}{
		{errors.New("connection lost after physical dispatch"), false},
		{&rpc.Error{Message: "the process is gone after physical dispatch"}, false},
		{context.DeadlineExceeded, false},
		{rpc.ErrClosed, false},
		{apierr.ErrOffline, true},
		{rpc.ErrNotSent, true},
		{&rpc.Error{Code: "assistant_supervision_runtime", Message: "policy refused", Data: json.RawMessage(`{"delivered":"none"}`)}, true},
	} {
		if got := logicalNotTaken(tc.err); got != tc.refused {
			t.Fatalf("%v: refused=%v want=%v", tc.err, got, tc.refused)
		}
	}
}
