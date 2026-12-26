package fastsend_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/fastsend"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openFastSendDB(t *testing.T) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d, err := db.Open(context.Background(), url, db.HubSet)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	if err := d.TruncateForTest(context.Background()); err != nil {
		d.Close()
		t.Fatalf("TruncateForTest: %v", err)
	}
	t.Cleanup(d.Close)
	return d
}

func TestActiveOpsZeroGapPromotion(t *testing.T) {
	var active fastsend.ActiveOps
	const id = "op-zero-gap"
	if active.HasActive(id) {
		t.Fatal("expected inactive initially")
	}
	promote, done := active.EnterAdmit(id)
	if !active.HasActive(id) {
		t.Fatal("expected active during admit")
	}
	releaseExec := promote()
	done() // no-op after promote
	if !active.HasActive(id) {
		t.Fatal("expected active after promote -> exec")
	}
	releaseExec()
	if active.HasActive(id) {
		t.Fatal("expected inactive after exec release")
	}
}

func TestContextCacheFallbackAndIsolation(t *testing.T) {
	var cache fastsend.ContextCache
	// Empty cache returns false.
	p0 := map[string]any{"text": "hello", "client_msg_id": "m1"}
	if cache.Apply("box", "s1", p0) {
		t.Fatal("empty cache must return false")
	}

	// Remember full enriched params including per-message/security fields that must be excluded.
	cache.Remember("box", "s1", map[string]any{
		"text":                   "secret-previous-text",
		"client_msg_id":          "old-id",
		"caller":                 map[string]any{"kind": "device"},
		"share_authority":        map[string]any{"owner": "u1"},
		"owner_approval_handled": "int-1",
		"model":                  "claude-sonnet",
		"launcher":               "claude-primary",
		"effort":                 "high",
	})

	// Timeout degradation fills missing context keys without touching per-message fields or caller overrides.
	p1 := map[string]any{"text": "new-message", "client_msg_id": "new-id", "effort": "low"}
	if !cache.Apply("box", "s1", p1) {
		t.Fatal("expected cached context to apply")
	}
	if p1["text"] != "new-message" || p1["client_msg_id"] != "new-id" {
		t.Fatalf("per-message fields overwritten: %+v", p1)
	}
	if p1["model"] != "claude-sonnet" || p1["launcher"] != "claude-primary" {
		t.Fatalf("cached context keys missing: %+v", p1)
	}
	if p1["effort"] != "low" {
		t.Fatalf("explicit caller override overwritten: %+v", p1)
	}
	for _, forbidden := range []string{"caller", "share_authority", "owner_approval_handled"} {
		if _, leaked := p1[forbidden]; leaked {
			t.Fatalf("forbidden key %q leaked into cached context", forbidden)
		}
	}
}

func TestQueueFIFOStrictOrderingWithTransientRetry(t *testing.T) {
	store := openFastSendDB(t)
	ctx := context.Background()

	var mu sync.Mutex
	var delivered []string
	var firstAttempts atomic.Int32
	done := make(chan struct{})

	q := fastsend.New(store, func(_ context.Context, row db.FastSend) (string, bool, string) {
		if row.ClientMsgID == "fifo-1" && firstAttempts.Add(1) <= 2 {
			// Two transient pre-delivery failures on message #1 must block #2..#10 until #1 succeeds.
			return "", true, "transient timeout"
		}
		mu.Lock()
		delivered = append(delivered, row.ClientMsgID)
		if len(delivered) == 10 {
			close(done)
		}
		mu.Unlock()
		return db.FastSendStateDone, false, ""
	}, nil, fastsend.WithBackoff(20*time.Millisecond, 50*time.Millisecond), fastsend.WithSweepInterval(50*time.Millisecond))

	if err := q.Start(ctx); err != nil {
		t.Fatalf("q.Start: %v", err)
	}
	defer q.Stop()

	want := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("fifo-%d", i)
		want = append(want, id)
		if _, err := q.Enqueue(ctx, id, "m1", "s1", json.RawMessage(`{"text":"hi"}`), json.RawMessage(`{}`)); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
		q.Wake("m1", "s1")
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for FIFO delivery; got %v", delivered)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(delivered, want) {
		t.Fatalf("FIFO order mismatch:\ngot  %v\nwant %v", delivered, want)
	}
}

func TestQueueProcessKillAndRestartRecoveryDeliversOnce(t *testing.T) {
	store := openFastSendDB(t)
	ctx := context.Background()

	// Queue #1 persists a message, starts delivering (row enters 'delivering' before ClaimSend),
	// and is killed/stopped abruptly before completing delivery.
	entered := make(chan struct{})
	q1 := fastsend.New(store, func(dctx context.Context, _ db.FastSend) (string, bool, string) {
		close(entered)
		<-dctx.Done()
		return "", true, "process killed"
	}, nil, fastsend.WithSweepInterval(50*time.Millisecond))
	if err := q1.Start(ctx); err != nil {
		t.Fatalf("q1.Start: %v", err)
	}
	if _, err := q1.Enqueue(ctx, "kill-recover-1", "m1", "s1", json.RawMessage(`{"text":"survive restart"}`), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	q1.Wake("m1", "s1")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("q1 did not pick up row before kill")
	}
	// Simulate abrupt process exit: cancel/stop q1 without settling the row.
	q1.Stop()

	// Queue #2 starts on the same database: RecoverFastSends must recover and deliver strictly 1 time.
	var delivered atomic.Int32
	deliveredCh := make(chan string, 4)
	q2 := fastsend.New(store, func(_ context.Context, row db.FastSend) (string, bool, string) {
		delivered.Add(1)
		deliveredCh <- row.ClientMsgID
		return db.FastSendStateDone, false, ""
	}, nil, fastsend.WithSweepInterval(50*time.Millisecond))
	if err := q2.Start(ctx); err != nil {
		t.Fatalf("q2.Start: %v", err)
	}
	defer q2.Stop()

	select {
	case got := <-deliveredCh:
		if got != "kill-recover-1" {
			t.Fatalf("delivered id = %q, want kill-recover-1", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("q2 did not recover persisted message after restart")
	}
	time.Sleep(150 * time.Millisecond)
	if got := delivered.Load(); got != 1 {
		t.Fatalf("delivery count after restart = %d, want strictly 1", got)
	}
}

func TestClassifyOutcomeCoversPreDeliveryRetryAndTerminalStates(t *testing.T) {
	if _, retry, _, _ := fastsend.ClassifyOutcome(http.StatusServiceUnavailable, []byte(`{"code":"assistant_context_timeout","delivered":"none","retryable":true}`)); !retry {
		t.Fatal("expected assistant_context_timeout with delivered=none to be retryable")
	}
	if state, retry, _, _ := fastsend.ClassifyOutcome(http.StatusOK, []byte(`{"ok":true}`)); retry || state != db.FastSendStateDone {
		t.Fatalf("200 OK classified as (%q, retry=%v), want (done, false)", state, retry)
	}
	if state, retry, _, _ := fastsend.ClassifyOutcome(http.StatusAccepted, []byte(`{"delivered":"later"}`)); retry || state != db.FastSendStateLater {
		t.Fatalf("202 later classified as (%q, retry=%v), want (later, false)", state, retry)
	}
	if state, retry, _, _ := fastsend.ClassifyOutcome(http.StatusBadGateway, []byte(`{"delivered":"unknown"}`)); retry || state != db.FastSendStateUnknown {
		t.Fatalf("502 unknown classified as (%q, retry=%v), want (unknown, false)", state, retry)
	}
}
