package node

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPluginChannelStartReceiptSurvivesLostManagerReply(t *testing.T) {
	var book channelStartBook
	var starts atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	start := func(ctx context.Context, _ json.RawMessage) (any, error) {
		starts.Add(1)
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-finish:
			return "runtime-assigned-session", nil
		}
	}
	probe, err := book.call(t.Context(), json.RawMessage(`{}`), start)
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(assistantwire.ChannelStartRequest{
		Epoch: probe.(assistantwire.ChannelStartResult).Epoch,
		ID:    newUUID(), Params: json.RawMessage(`{"text":"first message"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	old := make(chan error, 1)
	go func() {
		_, err := book.call(ctx, request, start)
		old <- err
	}()
	<-started
	disconnect()
	close(finish)
	got, err := book.call(t.Context(), request, start)
	if err != nil || got != "runtime-assigned-session" || starts.Load() != 1 {
		t.Fatalf("replayed result = %v, calls = %d, error = %v", got, starts.Load(), err)
	}
	if err := <-old; err != nil {
		t.Fatal(err)
	}
	var replacement channelStartBook
	_, err = replacement.call(t.Context(), request, start)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeChannelStartEpoch || starts.Load() != 1 {
		t.Fatalf("another node epoch accepted a stale start: %v", err)
	}
}
