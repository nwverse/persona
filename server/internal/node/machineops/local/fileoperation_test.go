package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOperationRegistryLifecycleAndValidation(t *testing.T) {
	var reg OperationRegistry

	if _, err := reg.Start("", "copy"); err == nil {
		t.Fatal("empty operation id must fail")
	}
	if _, err := reg.Start(strings.Repeat("a", 129), "copy"); err == nil {
		t.Fatal("129-byte operation id must fail")
	}

	rep, err := reg.Start("op-1", "copy")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := reg.Start("op-1", "copy"); err == nil {
		t.Fatal("duplicate operation id must fail")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeExists {
			t.Fatalf("duplicate err = %v, want CodeExists", err)
		}
	}

	rep.Totals(3, 120)
	rep.Bytes(40)
	rep.FileDone()
	op, ok := reg.Get("op-1")
	if !ok || op.State != proto.FileOperationRunning || op.FilesTotal != 3 || op.BytesTotal != 120 || op.BytesDone != 40 || op.FilesDone != 1 {
		t.Fatalf("running op = %+v (ok=%v)", op, ok)
	}

	rep.Finish(nil)
	op, ok = reg.Get("op-1")
	if !ok || op.State != proto.FileOperationDone {
		t.Fatalf("done op = %+v (ok=%v)", op, ok)
	}

	// Cancelled and failed terminal states.
	rep2, err := reg.Start("op-cancel", "zip")
	if err != nil {
		t.Fatal(err)
	}
	rep2.Finish(context.Canceled)
	if op, _ := reg.Get("op-cancel"); op.State != proto.FileOperationCancelled {
		t.Fatalf("cancelled op = %+v", op)
	}

	rep3, err := reg.Start("op-fail", "zip")
	if err != nil {
		t.Fatal(err)
	}
	rep3.Finish(errors.New("disk full"))
	if op, _ := reg.Get("op-fail"); op.State != proto.FileOperationFailed {
		t.Fatalf("failed op = %+v", op)
	}

	// Nil reporter is a safe no-op.
	var nilRep *OperationReporter
	nilRep.Totals(1, 1)
	nilRep.Bytes(1)
	nilRep.FileDone()
	nilRep.Finish(nil)

	// Expired settled operations are swept on the next Start while running ones stay.
	reg.mu.Lock()
	reg.entries["op-1"].updated = time.Now().Add(-fileOperationKeep - time.Second)
	reg.mu.Unlock()
	if _, err := reg.Start("op-fresh", "copy"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("op-1"); ok {
		t.Fatal("expired settled operation should have been pruned")
	}
}
