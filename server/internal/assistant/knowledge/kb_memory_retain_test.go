package knowledge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type retainTestProvider struct {
	configured bool
	consumer   kbwire.EventConsumer
	allow      func([]string) bool
	write      func(kbwire.DurableEvent, kbwire.RetainMaterial) error
}

func (p *retainTestProvider) MemoryRetainConfigured() bool               { return p.configured }
func (p *retainTestProvider) MemoryRetainConsumer() kbwire.EventConsumer { return p.consumer }
func (p *retainTestProvider) MemoryRetainAllowed(_ context.Context, _ kbwire.EventConsumer, cats []string) (bool, error) {
	return p.allow == nil || p.allow(cats), nil
}
func (p *retainTestProvider) RetainMemorySource(_ context.Context, _ kbwire.EventConsumer, event kbwire.DurableEvent, material kbwire.RetainMaterial) error {
	return p.write(event, material)
}

func retainTestIngest(t *testing.T, e *kb.Engine, thread, id, text string, at time.Time) {
	t.Helper()
	if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: thread, Kind: "dm"}, []kb.SourceMessage{{ID: id, Text: text, SenderName: "Example", At: at}}); err != nil || n != 1 {
		t.Fatalf("ingest: %d, %v", n, err)
	}
}

func consumeRetainTest(t *testing.T, c *Component, e *kb.Engine, store *sourceEventTestStore, consumer kbwire.EventConsumer, now time.Time) (int, error) {
	t.Helper()
	return c.consumeSourceEvents(t.Context(), e, consumer, 8, func(ctx context.Context, event kbwire.DurableEvent) error {
		return c.settleMemoryRetainEvent(ctx, e, store, consumer, event, func() time.Time { return now })
	})
}

func TestMemoryRetainBindsOptionalProviders(t *testing.T) {
	c := &Component{}
	host := &struct {
		HistoryProvider
		MemoryRetainer
	}{}
	c.BindExtensions(host)
	if !c.historyBound || c.historyHost != host || c.memoryRetainer != host {
		t.Fatal("extension binding lost a provider")
	}
	c.BindExtensions(nil)
	if !c.historyBound || c.historyHost != nil || c.memoryRetainer != nil {
		t.Fatal("extension removal left a provider bound")
	}
}

func TestMemoryRetainLaneRemainsIndependentUnderHeavyCap(t *testing.T) {
	c := &Component{}
	c.BindExtensions(&retainTestProvider{configured: true})
	lanes := c.LaneSet(&Rounds{})
	lanes.startDueAdmitted(func() bool { return true }, func(*Lane, int) bool { return false }, func(*Lane) {})
	for _, name := range []string{"source-events", "memory-retain"} {
		if !slices.ContainsFunc(lanes.lanes, func(l *Lane) bool {
			return l.name == name && !l.heavy && l.running
		}) {
			t.Errorf("%s did not start independently of the heavy lane cap", name)
		}
	}
	if !slices.ContainsFunc(lanes.lanes, func(l *Lane) bool {
		return l.name == "archive" && l.heavy && l.due && !l.running
	}) {
		t.Error("deferred archive work was not retained")
	}
	for countRunning(lanes) > 0 {
		waitEnded(t, lanes)
	}
}

func TestMemoryRetainDisabledHasNoLaneOrCheckpoint(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	p := &retainTestProvider{consumer: "writer", write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error {
		t.Fatal("disabled writer called")
		return nil
	}}
	c.BindExtensions(p)
	if slices.ContainsFunc(c.LaneSet(&Rounds{}).lanes, func(l *Lane) bool { return l.name == "memory-retain" }) {
		t.Fatal("disabled retain scheduled a lane")
	}
	retainTestIngest(t, e, "thread", "one", "first synthetic message", time.Now().UTC())
	stream := sourceEventHead(t, e, 1)
	c.RunLane(t.Context(), e, c.sourceEventsLane())
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Version != 0 || state.Position != 0 || state.Progress != nil {
		t.Fatalf("disabled retain changed checkpoint: %+v, %v", state, err)
	}
}

func TestMemoryRetainRetrySurvivesRestartAndNewArchiveRevision(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	var delivered []kbwire.RetainMaterial
	var events []kbwire.DurableEvent
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		events = append(events, event)
		delivered = append(delivered, material)
		if len(delivered) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	c.BindExtensions(p)
	if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: "thread", Kind: "dm"}, []kb.SourceMessage{
		{ID: "one", Text: "first synthetic message", SenderName: "Example", At: now.Add(-2 * time.Second)},
		{ID: "three", Text: "third synthetic message", SenderName: "Example", At: now},
	}); err != nil || n != 2 {
		t.Fatalf("initial archive: %d, %v", n, err)
	}
	stream := sourceEventHead(t, e, 1)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first delivery: %d, %v", n, err)
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 0 || state.Progress == nil || state.Progress.Pending == nil || state.Progress.Attempts != 1 || !state.Progress.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("lost pending checkpoint: %+v, %v", state, err)
	}
	var stored string
	if err := store.TransactionContext(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT retain_progress::text FROM kb_event_checkpoints WHERE stream_id=$1 AND consumer=$2`, stream, p.consumer).Scan(&stored)
	}); err != nil || strings.Contains(stored, "synthetic message") || !strings.Contains(stored, "line_digests") {
		t.Fatalf("checkpoint did not retain references only: %v", err)
	}
	// New archive commits continue while the external writer is unavailable.
	retainTestIngest(t, e, "thread", "two", "second synthetic message", now.Add(-time.Second))
	sourceEventHead(t, e, 2)
	c.Close()
	e = kbEng(t, c)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Second)); n != 0 || !errors.Is(err, errRetainBackoff) || len(delivered) != 1 {
		t.Fatalf("early retry: %d, %v, calls=%d", n, err, len(delivered))
	}
	// A lost checkpoint acknowledgement must not replay already settled segments.
	store.failAck = true
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); n != 0 || err == nil || len(delivered) != 2 {
		t.Fatalf("lost acknowledgement: %d, %v, calls=%d", n, err, len(delivered))
	}
	store.failAck = false
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); n != 2 || err != nil || len(delivered) != 3 {
		t.Fatalf("resume: %d, %v, calls=%d", n, err, len(delivered))
	}
	if !reflect.DeepEqual(delivered[0], delivered[1]) || events[0].EventID != events[1].EventID || events[2].Position <= events[1].Position ||
		!strings.Contains(delivered[2].Content, "second synthetic message") || delivered[2].Ref.SourceID != delivered[0].Ref.SourceID {
		t.Fatal("retry changed the prepared revision or skipped the new archive commit")
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Position != 2 || state.Progress != nil {
		t.Fatalf("settled checkpoint: %+v, %v", state, err)
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, "another-writer"); err != nil || state.Position != 0 {
		t.Fatalf("unrelated writer checkpoint changed: %+v, %v", state, err)
	}
}

func TestMemoryRetainReconstructsOnlyStillRetainedLines(t *testing.T) {
	const original = "first line\nlast line\nfirst line\n"
	ref := kbwire.DurableSourceRef{Day: "2026-01-01", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(original)))}
	pending := pendingRetainMaterial(kbwire.RetainMaterial{Ref: ref, Content: original})
	got, ok, err := recoverRetainContent(pending, []byte("first line\nlate arrival\nlast line\nfirst line\n"))
	if err != nil || !ok || got != original {
		t.Fatalf("reordered revision: %q %t %v", got, ok, err)
	}
	if _, ok, err := recoverRetainContent(pending, []byte("first line\nlast line\n")); err != nil || ok {
		t.Fatalf("removed duplicate line was replayable: %t %v", ok, err)
	}
}

func TestMemoryRetainLaneRejectsUnauthorizedSourceAndClearsPurgedPending(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	var delivered []kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", allow: func(cats []string) bool {
		return len(cats) == 0
	}, write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		delivered = append(delivered, material)
		return context.DeadlineExceeded
	}}
	c.BindExtensions(p)
	retainTestIngest(t, e, "sensitive", "one", "synthetic restricted message", now)
	if _, err := e.ApplyUser(kb.KindChat, kb.ChatID("example", "sensitive"), kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	retainTestIngest(t, e, "ordinary", "two", "synthetic ordinary message", now)
	stream := sourceEventHead(t, e, 2)
	// Use the lane selected by the ordinary scheduler, including its policy fence.
	for _, lane := range c.LaneSet(&Rounds{}).lanes {
		if lane.name == "memory-retain" {
			c.RunLane(t.Context(), e, lane)
		}
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 1 || state.Progress == nil || state.Progress.Pending == nil || len(delivered) != 1 || !strings.Contains(delivered[0].Content, "synthetic ordinary message") || delivered[0].Categories == nil {
		t.Fatalf("authorization or pending state: checkpoint=%+v, calls=%d, err=%v", state, len(delivered), err)
	}
	// Deletion must also erase a pending payload of a disabled consumer.
	p.configured = false
	if counts, err := c.Forget(t.Context(), "example"); err != nil || counts.Chats != 2 {
		t.Fatalf("purge: %+v, %v", counts, err)
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Position != 1 || state.Progress != nil {
		t.Fatalf("purge left pending payload: %+v, %v", state, err)
	}
	if err := store.SaveKBRetainProgress(t.Context(), stream, p.consumer, state, *state.Progress); !errors.Is(err, kbwire.ErrSourceEventGap) {
		t.Fatalf("a retired worker resurrected pending material: %v", err)
	}
	p.configured = true
	p.allow = nil
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(2*time.Minute)); err != nil || n != 1 || len(delivered) != 1 {
		t.Fatalf("purged source replay: %d, %v, calls=%d", n, err, len(delivered))
	}
	if cp, err := store.KBEventCheckpoint(t.Context(), stream, p.consumer); err != nil || cp != 2 {
		t.Fatalf("purged source settlement: %d, %v", cp, err)
	}
}
