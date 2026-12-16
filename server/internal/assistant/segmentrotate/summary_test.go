package segmentrotate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestLogicalSummaryIsOneBoundedCall(t *testing.T) {
	timeout := time.Minute
	calls := 0
	out, err := WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{Text: "fake summary"}, nil
	})
	if err != nil || calls != 1 || out.Text != "fake summary" {
		t.Fatalf("summary: %+v %v", out, err)
	}
	// A paused model is never waited out: the pause comes back after the one call.
	calls = 0
	_, err = WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		calls++
		return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelPaused, Message: "fake quota pause", Data: json.RawMessage(`{"until":"2099-01-01T00:00:00Z"}`)}
	})
	var re *rpc.Error
	if calls != 1 || !errors.As(err, &re) || re.Code != assistantwire.CodeModelPaused {
		t.Fatalf("a paused model must end the wait after one call: calls=%d err=%v", calls, err)
	}
	// A call that never answers, and ignores its context, is given up at the timeout.
	timeout = 50 * time.Millisecond
	block := make(chan struct{})
	defer close(block)
	began := time.Now()
	_, err = WaitSummary(t.Context(), timeout, func(context.Context) (assistantwire.ModelCompleteResult, error) {
		<-block
		return assistantwire.ModelCompleteResult{}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 5*time.Second {
		t.Fatalf("a hung summary call must end at its timeout: %v after %s", err, time.Since(began))
	}
}

func TestRecoveryPointersReserveReceipts(t *testing.T) {
	var items []OpenTodoPointer
	for range 80 {
		items = append(items, NewOpenTodoPointer("todo", strings.Repeat("a", 100), "open", "", time.Time{}))
	}
	for _, set := range [][]OpenTodoPointer{nil, items} {
		got := FormatRecoveryPointers("en", set, "pending")
		if !strings.HasPrefix(got, "pending") || len(got) > OpenTodosMaxBytes || len(set) > 0 && !strings.Contains(got, "todo") {
			t.Fatal(got)
		}
	}
}
