//go:build unix

package assistant

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// Unlike urgentProc's cancellation timeout, both A and B can be moved.
type movableUrgent struct{ urgentProc }

func (p movableUrgent) Cancel(ctx context.Context, id string) (bool, error) {
	return p.expectedProc.Cancel(ctx, id)
}

func TestClaudeQueueEditDuringReport(t *testing.T) {
	base := filepath.Join(t.TempDir(), "inputs.json")
	q := failureQueue("A", "B")
	q.path = tuisubmit.QueuePath(base)
	stage := func(id string) {
		t.Helper()
		c, err := stageChange(t.Context(), q, "s", []W122QueueItem{NewW122QueueItem(id, id, nil, false, nil)})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.finish([]string{id}); err != nil {
			t.Fatal(err)
		}
	}
	stage("old")
	calls := 0
	_, err := tuisubmit.FlushInputReports(t.Context(), base, func(ctx context.Context, r devicewire.ModelInputReport) error {
		if r.ClientMsgID != "old" {
			t.Fatalf("unexpected report %+v", r)
		}
		// Keep the RPC outstanding until the edits and new staging finish.
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var deliveries sessionexec.Deliveries
		for range 2 {
			err := deliveries.OnceReplacing("U", nil, func() error {
				calls++
				defer q.W122WritesTake("s")()
				proc := movableUrgent{urgentProc{expectedProc{q: q.expectedQueue}}}
				return W122QueueWriteUrgent(q, ctx, proc, "U")
			})
			if err != nil || !slices.Equal(q.ids(), []string{"U", "A", "B"}) {
				t.Errorf("queue %v, calls %d, uncertain %v: %v", q.ids(), calls, sessionexec.MaybeDelivered(err), err)
			}
		}
		if _, err := W122QueueEdit(q, ctx, "s", []int{0, 2, 1}, nil); err != nil || !slices.Equal(q.ids(), []string{"U", "B", "A"}) {
			t.Fatalf("reorder during report: %v, %v", q.ids(), err)
		}
		stage("next")
		stage("old") // a later attempt under the same delivery ID
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("report %v, urgent writes %d", err, calls)
	}
	checkQueueReports(t, base, "next", "old")
}

type singleWriteFailure struct{ *failedQueue }

func (q singleWriteFailure) W122WriteAgain(ctx context.Context, raw any, item W122QueueItem) error {
	if item.ID() == "A" && !q.failed {
		q.failed = true
		return errors.New("one failed write")
	}
	return q.expectedQueue.W122WriteAgain(ctx, raw, item)
}

func TestClaudeQueueContinuesAfterOneWriteFailure(t *testing.T) {
	for _, mode := range []string{"urgent", "reorder"} {
		t.Run(mode, func(t *testing.T) {
			urgent := mode == "urgent"
			base := filepath.Join(t.TempDir(), "inputs.json")
			q := singleWriteFailure{failureQueue("A", "C")}
			q.path = tuisubmit.QueuePath(base)
			var err error
			want := []string{"U", "C"}
			if urgent {
				unlock := q.W122WritesTake("s")
				err = W122QueueWriteUrgent(q, t.Context(), urgentProc{expectedProc{q: q.expectedQueue}}, "U")
				unlock()
			} else {
				slices.Reverse(q.queue)
				_, err = W122QueueEdit(q, t.Context(), "s", []int{1, 0}, nil)
				want = []string{"C"}
			}
			if err == nil || UrgentAccepted(err) != urgent || !slices.Equal(q.ids(), want) {
				t.Errorf("urgent %v: queue %v, error %v", urgent, q.ids(), err)
			}
			checkQueueReports(t, base, "A")
		})
	}
}

func TestClaudeQueueExitBeforeReportAck(t *testing.T) {
	const child = "PERSONA_TEST_QUEUE_REPORT_EXIT"
	if base := os.Getenv(child); base != "" {
		_, err := tuisubmit.FlushInputReports(t.Context(), base, func(_ context.Context, r devicewire.ModelInputReport) error {
			if r.ClientMsgID == "A" && r.State == devicewire.ModelInputUnconfirmed {
				os.Exit(19) // Report sent, local acknowledgement not committed.
			}
			return errors.New("unexpected report")
		})
		t.Fatalf("did not exit during report: %v", err)
	}
	base := filepath.Join(t.TempDir(), "inputs.json")
	q := failureQueue("A")
	q.path = tuisubmit.QueuePath(base)
	q.failAt = "A"
	if err := q.urgent(t.Context()); !UrgentAccepted(err) {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestClaudeQueueExitBeforeReportAck$")
	cmd.Env = []string{child + "=" + base}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 19 {
		t.Fatalf("child %v: %s", err, out)
	}
	j, retry, _, err := tuisubmit.PrepareInputJournal(t.Context(), q.path)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	if len(retry) != 0 {
		t.Fatalf("replayed %d messages", len(retry))
	}
	checkQueueReports(t, base, "A")
}
