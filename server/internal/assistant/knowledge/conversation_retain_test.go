package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestConversationDispatchRechecksSelection(t *testing.T) {
	for _, raw := range []string{"", "other=leader", "work=worker", "work=leader,other=leader"} {
		if sameConversation(ext.ExperimentalConversationSources(raw), "leader", "work") {
			t.Fatalf("stale dispatch allowed for %q", raw)
		}
	}
	if sameConversation(nil, "main", "") || !sameConversation(ext.ExperimentalConversationSources("work=leader,~=main"), "main", "") {
		t.Fatal("main must be explicitly selected")
	}
}

func TestConversationPendingReplayAndLateArrival(t *testing.T) {
	now := time.Unix(10000, 0)
	var lines []conversationLine
	for i := range 11 {
		lines = append(lines, conversationLine{fmt.Sprint(i), now.Add(time.Duration(i) * time.Second), fmt.Sprintf("line %d", i)})
	}
	ids, body, _, err := conversationBatch(lines, conversationCheckpoint{}, now)
	if err != nil || len(ids) != 10 {
		t.Fatal(ids, err)
	}
	raw, _ := json.Marshal(conversationCheckpoint{Pending: ids})
	var restart conversationCheckpoint
	if json.Unmarshal(raw, &restart) != nil || strings.Contains(string(raw), "line ") {
		t.Fatal("checkpoint")
	}
	lines = append(lines, lines[0], conversationLine{"late", now.Add(-time.Minute), "late arrival"})
	retry, replay, _, err := conversationBatch(lines, restart, now)
	if err != nil || !slices.Equal(ids, retry) || replay != body {
		t.Fatal("pending batch changed")
	}
	if _, _, _, err := conversationBatch(lines[1:10], restart, now); !errors.Is(err, errRetainChanged) {
		t.Fatal("missing pending input acknowledged")
	}
	done := conversationCheckpoint{Done: make(map[string]bool)}
	for _, id := range ids {
		done.Done[id] = true
	}
	if next, _, _, _ := conversationBatch(lines, done, now); len(next) != 0 {
		t.Fatal("quiet window")
	}
	next, tail, _, err := conversationBatch(lines, done, now.Add(3*time.Minute))
	if err != nil || !slices.Equal(next, []string{"late", "10"}) || tail != "late arrival\nline 10\n" {
		t.Fatal(next, tail, err)
	}
}

type trialCheckpointStore struct {
	platform.Store
	raw json.RawMessage
}

func (s *trialCheckpointStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if s.raw == nil {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

func (s *trialCheckpointStore) UpdateSetting(_ context.Context, _ string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	next, err := edit(s.raw)
	if err == nil {
		s.raw = next
	}
	return next, err
}

type trialHost struct {
	Host
	store *trialCheckpointStore
}

func (h trialHost) Store() platform.Store { return h.store }

func (trialHost) MemoryBinding(context.Context, string, string) (string, time.Time, bool) {
	return "local", time.Time{}, true
}

func (trialHost) MemoryLines(_ context.Context, _, _ string, _ time.Time, emit func(string, time.Time, string)) error {
	emit("id", time.Unix(1, 0), "User: example")
	return nil
}

type trialWriter struct {
	*retainTestProvider
	selected map[string]string
	status   string
}

func (w trialWriter) ConversationSources(kbwire.EventConsumer) map[string]string { return w.selected }

func (w trialWriter) PollMemoryRetain(context.Context, kbwire.EventConsumer, kbwire.RetainSubmitted) (string, error) {
	return w.status, nil
}

func TestConversationRetainTimeoutRestartAndReceipt(t *testing.T) {
	host := trialHost{store: &trialCheckpointStore{}}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}}
	e := &kb.Engine{Store: &kb.Store{}}
	var sent []kbwire.SourceEventID
	writer.write = func(event kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		if m.SharedWithWorkers || len(m.Categories) != 0 {
			t.Fatal("grant")
		}
		sent = append(sent, event.EventID)
		if len(sent) == 1 {
			return context.DeadlineExceeded
		}
		return &kbwire.RetainSubmitted{Operation: "op"}
	}
	run := func() error {
		c := &Component{host: host, memoryRetainer: writer}
		return c.retainConversation(t.Context(), e, host, writer, "writer", "main", "")
	}
	if err := run(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	writer.beforeDispatch = func() { writer.selected = nil }
	if err := run(); !errors.Is(err, kbwire.ErrRetainClassificationChanged) {
		t.Fatal(err)
	}
	writer.beforeDispatch = nil
	writer.selected = map[string]string{"main": ""}
	for _, status := range []string{"", "pending", "complete", "complete"} {
		writer.status = status
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 2 || sent[0] != sent[1] || strings.Contains(string(host.store.raw), "example") {
		t.Fatal("replayed completed batch or stored text")
	}
}

func TestConversationTrialTimelineRouting(t *testing.T) {
	selected := map[string]string{"leader": "work"}
	for _, tc := range []struct {
		source, revision string
		skip             bool
	}{
		{"project:work", "log-1", true},
		{"project:work", "decision-1", false},
		{"project:work", "current", false},
		{"project:other", "log-1", false},
		{"archive-digest", "1", false},
	} {
		ref := kbwire.DurableSourceRef{SourceID: kbwire.SourceID(tc.source), SourceRevision: kbwire.SourceRevision(tc.revision)}
		if trialSummary(nil, selected, ref) != tc.skip || trialSummary(nil, nil, ref) {
			t.Fatal(tc)
		}
	}
}
