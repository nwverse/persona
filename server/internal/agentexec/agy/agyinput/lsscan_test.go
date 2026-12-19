package agyinput_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
)

// A walk its context stops is no reading: the caller gets the context's error, not a scan that found no command.
func TestScanProcessTreeReportsAnExpiredContext(t *testing.T) {
	children := map[int][]int{10: {11}}
	env := func(int) map[string]string { return map[string]string{} }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := agyinput.ScanProcessTreeAt(ctx, []int{10}, children, env, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled walk: err = %v, want context.Canceled", err)
	}
	if _, err := agyinput.ScanProcessTreeAt(context.Background(), []int{10}, children, env, time.Now()); err != nil {
		t.Fatalf("finished walk: err = %v", err)
	}
}
