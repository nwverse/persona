package startflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartIdempotencyPruningPreservesUncertaintyAndSessionIdentity(t *testing.T) {
	dir := t.TempDir()
	var store startreceipt.Store
	now := time.Now()
	old := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - 2*time.Hour))
	unseen := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - time.Hour))
	oldPath := filepath.Join(dir, startreceipt.DirName, string(old))
	if err := os.MkdirAll(filepath.Dir(oldPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Begin(t.Context(), dir, proto.NewStartIdempotencyKey(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired reservation still exists: %v", err)
	}
	restarted := NewReceipts(&State{}, new(startreceipt.Store), dir, recordtest.New(nil), Commit{})
	statusFor := func(params proto.StartStatusParams) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		status, err := restarted.Status(t.Context(), raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(status)
	}
	_, err := statusFor(proto.StartStatusParams{IdempotencyKey: old})
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != proto.CodeStartOutcomeUnknown {
		t.Fatalf("pruned reservation no longer proves absence: %v", err)
	}
	raw, err := statusFor(proto.StartStatusParams{IdempotencyKey: unseen})
	var status proto.StartStatus
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusUnknown || !status.RetrySafe {
		t.Fatalf("unseen key should still be distinguishable from the pruned key: %s, %v", raw, err)
	}
	fresh := proto.NewStartIdempotencyKey(now)
	raw, err = statusFor(proto.StartStatusParams{IdempotencyKey: fresh})
	status = proto.StartStatus{}
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
		t.Fatalf("a fresh key can still dispatch: %s, %v", raw, err)
	}
	recordtest.Put(restarted.records, "original-session", recordtest.Row{StartOpID: string(old)})
	raw, err = statusFor(proto.StartStatusParams{IdempotencyKey: old})
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusStarted || status.SessionID != "original-session" {
		t.Fatalf("persisted session no longer identifies the pruned operation: %s, %v", raw, err)
	}
}

func TestStartStatusRequiresOpID(t *testing.T) {
	var receipts Receipts
	_, err := receipts.Status(context.Background(), json.RawMessage(`{}`))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "invalid_params" {
		t.Fatalf("expected invalid_params, got %v", err)
	}
}
