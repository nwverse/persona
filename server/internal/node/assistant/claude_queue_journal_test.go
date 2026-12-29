//go:build unix

package assistant

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

func checkQueueReports(t *testing.T, path string, want ...string) {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	retry, _, err := j.Recover(t.Context())
	j.Close()
	if err != nil || len(retry) != 0 {
		t.Fatalf("unexpected replay %d, error %v", len(retry), err)
	}
	var ids []string
	send := func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("unexpected report %+v", r)
		}
		ids = append(ids, string(r.ClientMsgID))
		return nil
	}
	for range 2 {
		if _, err := tuisubmit.FlushInputReports(t.Context(), path, send); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("reported %v, want %v once", ids, want)
	}
}

type exitingQueue struct{ *failedQueue }

func (q exitingQueue) W122WriteAgain(context.Context, any, W122QueueItem) error {
	if len(q.queue) == 0 {
		os.Exit(17)
	}
	return errors.New("expected all cancellations before rewrite")
}

func TestClaudeQueueExitBeforeRewrite(t *testing.T) {
	const child = "PERSONA_TEST_QUEUE_EXIT_PATH"
	if path := os.Getenv(child); path != "" {
		q := failureQueue("A", "B")
		q.path = path
		q.queue[0] = NewW122QueueItem("A", "", []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}, false, nil).WithDeliveryID("photo")
		_, err := W122QueueEdit(exitingQueue{q}, t.Context(), "s", []int{1, 0}, nil)
		t.Fatalf("did not exit before rewrite: %v", err)
	}
	path := filepath.Join(t.TempDir(), "inputs.json")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestClaudeQueueExitBeforeRewrite$")
	cmd.Env = []string{child + "=" + path}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("child %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "iVBORw0KGgo=") {
		t.Fatalf("missing original image: %v", err)
	}
	checkQueueReports(t, path, "photo", "B")
}

func TestClaudeQueueReportsOnlyUnresolved(t *testing.T) {
	q := failureQueue("A", "C")
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	q.failAt = "C"
	err := q.urgent(t.Context())
	if !UrgentAccepted(err) || !slices.Equal(q.ids(), []string{"U", "A"}) {
		t.Fatalf("queue %v, error %v", q.ids(), err)
	}
	checkQueueReports(t, q.path, "C")
}

func TestClaudeQueueStageFailureBeforeCancel(t *testing.T) {
	q := failureQueue("A", "C")
	q.path = filepath.Join(t.TempDir(), "file", "inputs.json")
	if err := os.WriteFile(filepath.Dir(q.path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.urgent(t.Context()); err == nil || !slices.Equal(q.ids(), []string{"A", "C"}) {
		t.Fatalf("queue %v, error %v", q.ids(), err)
	}
}

type serialQueue struct {
	*failedQueue
	mu             sync.Mutex
	entered        chan struct{}
	paused, resume chan struct{}
}

func (q *serialQueue) W122WritesTake(id string) func() {
	q.entered <- struct{}{}
	q.mu.Lock()
	unlock := q.expectedQueue.W122WritesTake(id)
	return func() { unlock(); q.mu.Unlock() }
}

func (q *serialQueue) W122WriteAgain(ctx context.Context, raw any, item W122QueueItem) error {
	if item.ID() == "C" {
		close(q.paused)
		<-q.resume
	}
	return q.failedQueue.W122WriteAgain(ctx, raw, item)
}

func TestClaudeQueueWithdrawalDuringRewrite(t *testing.T) {
	q := &serialQueue{failedQueue: failureQueue("A", "C"), entered: make(chan struct{}), paused: make(chan struct{}), resume: make(chan struct{})}
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	move, withdraw := make(chan error, 1), make(chan error, 1)
	edit := func(keep []int, result chan error) {
		_, err := W122QueueEdit(q, t.Context(), "s", keep, []string{"A", "C"})
		result <- err
	}
	go edit([]int{1, 0}, move)
	<-q.entered
	<-q.paused
	go edit([]int{1}, withdraw)
	<-q.entered
	close(q.resume)
	if err := <-move; err != nil {
		t.Fatal(err)
	}
	if err := <-withdraw; refusalCode(err) != "queue_changed" || !slices.Equal(q.ids(), []string{"C", "A"}) {
		t.Fatalf("stale withdrawal %v, queue %v", err, q.ids())
	}
	checkQueueReports(t, q.path)
}

type interruptedUrgent struct{ urgentProc }

func (p interruptedUrgent) Cancel(ctx context.Context, id string) (bool, error) {
	ok, err := p.expectedProc.Cancel(ctx, id)
	if id == "B" {
		return false, nil
	} // Claude consumed it before the request arrived.
	return ok, err
}
func (p interruptedUrgent) WriteUrgent(context.Context, any) error {
	return errors.New("lost write receipt")
}

func TestClaudeUrgentWriteFailureSkipsTaken(t *testing.T) {
	q := failureQueue("A", "B", "C")
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	defer q.W122WritesTake("s")()
	proc := interruptedUrgent{urgentProc{expectedProc{q: q.expectedQueue}}}
	err := W122QueueWriteUrgent(q, t.Context(), proc, "U")
	if err == nil || UrgentAccepted(err) || !strings.Contains(err.Error(), "urgent input write unconfirmed") || !slices.Equal(q.ids(), []string{"A", "C"}) {
		t.Fatalf("queue %v, error %v", q.ids(), err)
	}
	checkQueueReports(t, q.path)
}

func TestClaudeQueueMissingCancellationReceipt(t *testing.T) {
	for _, raw := range []string{"", "{}", "null", `{"cancelled":null}`} {
		if ok, err := CancellationResult([]byte(raw), nil); ok || err == nil {
			t.Fatalf("accepted missing receipt %q", raw)
		}
	}
}

// A bridge that fell back to print mode keeps its interactive journal open
// until the child exits. All queue operations must work under that lock.
func TestClaudeQueueWhileFallbackOwnsJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	bridge, _, _, err := tuisubmit.PrepareInputJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	q := failureQueue("A", "C")
	q.path = tuisubmit.QueuePath(path)
	if _, err := W122QueueEdit(q, t.Context(), "s", []int{1, 0}, nil); err != nil || !slices.Equal(q.ids(), []string{"C", "A"}) {
		t.Fatalf("move: queue %v, error %v", q.ids(), err)
	}
	if err := q.urgent(t.Context()); err != nil || !slices.Equal(q.ids(), []string{"U", "C", "A"}) {
		t.Fatalf("urgent: queue %v, error %v", q.ids(), err)
	}
	if _, err := W122QueueEdit(q, t.Context(), "s", []int{0, 2}, nil); err != nil || !slices.Equal(q.ids(), []string{"U", "A"}) {
		t.Fatalf("withdraw: queue %v, error %v", q.ids(), err)
	}
	q.failAt = "A"
	if err := q.urgent(t.Context()); !UrgentAccepted(err) {
		t.Fatalf("restore: %v", err)
	}
	checkQueueReports(t, q.path, "A")
}

func TestClaudeQueueBrokenPipeAtEachRestore(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		urgent     bool
		queued     []string
		pending    []string
	}{
		{"move first", "C", false, nil, []string{"A", "C"}},
		{"move last", "A", false, []string{"C"}, []string{"A"}},
		{"urgent first", "A", true, []string{"U"}, []string{"A", "C"}},
		{"urgent last", "C", true, []string{"U", "A"}, []string{"C"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := failureQueue("A", "C")
			base := filepath.Join(t.TempDir(), "inputs.json")
			q.path = tuisubmit.QueuePath(base)
			q.failAt = tc.fail
			var err error
			if tc.urgent {
				err = q.urgent(t.Context())
			} else {
				_, err = W122QueueEdit(q, t.Context(), "s", []int{1, 0}, nil)
			}
			if err == nil || UrgentAccepted(err) != tc.urgent || !slices.Equal(q.ids(), tc.queued) {
				t.Fatalf("queue %v, error %v", q.ids(), err)
			}
			checkQueueReports(t, base, tc.pending...)
		})
	}
}
