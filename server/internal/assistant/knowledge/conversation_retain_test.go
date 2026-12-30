package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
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
	for i := range 10 {
		lines = append(lines, conversationLine{id: fmt.Sprint(i), at: now, text: strings.Repeat("x", 1100)})
	}
	lines = append(lines, conversationLine{id: "10", at: now, text: strings.Repeat("y", 1000), user: true})
	ids, body, _, err := conversationBatch(lines, conversationCheckpoint{}, false)
	if err != nil || len(ids) != 10 {
		t.Fatal(ids, err)
	}
	raw, _ := json.Marshal(conversationCheckpoint{Pending: ids})
	var restart conversationCheckpoint
	if json.Unmarshal(raw, &restart) != nil || strings.Contains(string(raw), "line ") {
		t.Fatal("checkpoint")
	}
	lines = append([]conversationLine{{id: "late", at: now.Add(-time.Minute), text: "late arrival"}}, lines...)
	retry, replay, _, err := conversationBatch(lines, restart, false)
	if err != nil || !slices.Equal(ids, retry) || replay != body {
		t.Fatal("pending batch changed")
	}
	if _, _, _, err := conversationBatch(lines[1:10], restart, false); !errors.Is(err, errRetainChanged) {
		t.Fatal("missing pending input acknowledged")
	}
	done := conversationCheckpoint{Done: make(map[string]bool)}
	for _, id := range ids {
		done.Done[id] = true
	}
	if next, _, _, _ := conversationBatch(lines, done, false); len(next) != 0 {
		t.Fatal("quiet window")
	}
	next, tail, _, err := conversationBatch(lines, done, true)
	if err != nil || !slices.Equal(next, []string{"late", "10"}) || tail != "late arrival\n"+lines[11].text+"\n" {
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
	read  func(kbwire.ConversationCursor) kbwire.ConversationWindow
}

func (h trialHost) Store() platform.Store { return h.store }

func (trialHost) MemoryBinding(context.Context, string, string) (string, time.Time, error) {
	return "local", time.Time{}, nil
}

func (trialHost) MemoryReadable(_ context.Context, selected map[string]string) map[string]error {
	out := make(map[string]error)
	for session := range selected {
		out[session] = nil
	}
	return out
}

func (trialHost) Logf(string, ...any) {}

func (trialHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{KB: &assistantwire.KBSettings{}}
}

func (h trialHost) MemoryWindow(_ context.Context, _, _, _ string, _ time.Time, start kbwire.ConversationCursor, _ func([]kbwire.ConversationLine) bool) (kbwire.ConversationWindow, error) {
	if h.read != nil {
		return h.read(start), nil
	}
	return kbwire.ConversationWindow{Lines: []kbwire.ConversationLine{{ID: "id", At: time.Unix(1, 0), Text: "User: example"}}}, nil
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
		return c.stepConversation(t.Context(), e, host, writer, "writer", "main", "", func() {}, func() {})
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

func TestConversationActionsKeepReplyWithQuestion(t *testing.T) {
	lines := []conversationLine{{id: "first", text: strings.Repeat("a", 10500), user: true}, {id: "ask", text: "User: question", user: true}}
	for i := range 200 {
		lines = append(lines, conversationLine{id: fmt.Sprint(i), text: "Action: read"})
	}
	lines = append(lines, conversationLine{id: "answer", text: "Assistant: answer"})
	ids, _, _, _ := conversationBatch(lines, conversationCheckpoint{}, true)
	if !slices.Equal(ids, []string{"first"}) {
		t.Fatal(ids)
	}
	if ids, _, _, _ := conversationBatch(lines[1:], conversationCheckpoint{}, false); len(ids) != 0 {
		t.Fatal("premature flush")
	}
	ids, _, _, _ = conversationBatch(lines[1:], conversationCheckpoint{}, true)
	if len(ids) != 202 || ids[0] != "ask" || ids[201] != "answer" {
		t.Fatal(ids)
	}
}

func TestConversationMissingPendingRecovers(t *testing.T) {
	for _, status := range []string{"absent", "complete"} {
		t.Run(status, func(t *testing.T) {
			original := kbwire.ConversationLine{ID: "a", At: time.Unix(1, 0), Text: "User: removed"}
			keep := kbwire.ConversationLine{ID: "b", At: time.Unix(2, 0), Text: "User: retained"}
			lines := []kbwire.ConversationLine{original, keep}
			host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow {
				return kbwire.ConversationWindow{Lines: lines}
			}}
			writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}, status: status}
			var sent []string
			writer.write = func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
				sent = append(sent, m.Content)
				if len(sent) == 1 {
					return context.DeadlineExceeded
				}
				return nil
			}
			run := func() error {
				c := &Component{host: host, memoryRetainer: writer}
				return c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {})
			}
			if !errors.Is(run(), context.DeadlineExceeded) {
				t.Fatal("missing timeout")
			}
			lines = []kbwire.ConversationLine{keep, {ID: "c", At: time.Unix(3, 0), Text: "User: next"}}
			for range 3 {
				if err := run(); err != nil {
					t.Fatal(err)
				}
			}
			if len(sent) != 2 || !strings.Contains(sent[1], "next") || strings.Contains(sent[1], "removed") || strings.Contains(sent[1], "retained") != (status == "absent") {
				t.Fatal(sent)
			}
		})
	}
}

func TestConversationLongHistoryProgress(t *testing.T) {
	const count = 1000
	host := trialHost{store: &trialCheckpointStore{}}
	reads, sent := 0, 0
	host.read = func(start kbwire.ConversationCursor) kbwire.ConversationWindow {
		reads++
		w := kbwire.ConversationWindow{End: start}
		for i := start.After + 1; i <= min(count, start.After+12); i++ {
			w.End.After = i
			w.Lines = append(w.Lines, kbwire.ConversationLine{At: time.Unix(int64(i), 0), ID: kbwire.ConversationLineID(fmt.Sprint(i)), Text: strings.Repeat("x", 1100), User: true, Cursor: w.End})
		}
		w.More = w.End.After < count
		return w
	}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}}
	writer.write = func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sent += strings.Count(m.Content, "\n")
		return nil
	}
	for range 101 {
		c := &Component{host: host, memoryRetainer: writer}
		if err := c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	if sent != count || reads != 101 {
		t.Fatal(sent, reads)
	}
}

func TestConversationMixedProjectEvidenceLatency(t *testing.T) {
	dir := t.TempDir()
	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"work", "other"} {
		if err := st.PutProject(&kb.Project{Slug: project, Name: project, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	for id, projects := range map[string][]string{"pilot": {"work"}, "shared": {"work", "other"}, "outside": {"other"}} {
		if err := st.PutChat(&kb.Chat{ID: id, Projects: projects}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutPerson(&kb.Person{ID: id, Projects: projects}); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(kb.Topic{Slug: id, Projects: projects})
		path := filepath.Join(dir, kb.KindTopic, id)
		if os.MkdirAll(path, 0700) != nil || os.WriteFile(filepath.Join(path, "meta.json"), raw, 0600) != nil {
			t.Fatal("topic")
		}
	}
	c := &Component{host: trialHost{}, memoryRetainer: &trialWriter{retainTestProvider: &retainTestProvider{consumer: "writer"}}}
	c.conversationHealth.Store(conversationKey("writer", "work", "leader"), conversationHealth{ready: true, purges: memorypurge.Revision()})
	c.kb.dir = dir
	c.kb.cur.Store(&Opened{eng: &kb.Engine{Store: st}})
	selected := map[string]string{"leader": "work"}
	summary := filepath.Join(dir, kb.KindProject, "work", "summary.md")
	if err := os.WriteFile(summary, []byte(strings.Repeat("current ", 1500)), 0600); err != nil {
		t.Fatal(err)
	}
	archive := string(kb.ChatRetainSourceID(&kb.Chat{Source: "lark", SourceID: "pilot"}))
	var firstDigest string
	var samples []time.Duration
	for range 201 {
		start := time.Now()
		evidence, allowed := c.conversationEvidence(t.Context(), selected)
		if !allowed(archive) || len(evidence["project:work"]) == 0 {
			t.Fatal("missing raw archive or current summary")
		}
		firstDigest = evidence["project:work"][0]
		for _, prefix := range []string{"chat:", "person:", "topic:", "entity:people:", "entity:topics:", "entity:chats:"} {
			if !allowed(prefix+"outside") || allowed(prefix+"shared") || allowed(prefix+"pilot") {
				t.Fatal(prefix)
			}
		}
		samples = append(samples, time.Since(start))
	}
	if err := os.WriteFile(summary, []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	evidence, _ := c.conversationEvidence(t.Context(), selected)
	if len(evidence["project:work"]) == 0 || evidence["project:work"][0] == firstDigest {
		t.Fatal("stale digest")
	}
	first := samples[0]
	slices.Sort(samples)
	t.Logf("increment over disabled (no callback), 18 refs, local metadata, stub binding: cold %v, p50 %v, p95 %v", first, samples[100], samples[190])
}

func TestConversationIdleWindowWaitsAndResumesAfterRestart(t *testing.T) {
	now := time.Now()
	oldAt := now.Add(-40 * time.Minute)
	newAt := now.Add(-29 * time.Minute)
	var lines []kbwire.ConversationLine
	host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: lines}
	}}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}}
	var sent []string
	writer.write = func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sent = append(sent, m.Content)
		return nil
	}
	run := func() error {
		c := &Component{host: host, memoryRetainer: writer}
		return c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {})
	}
	old := kbwire.ConversationLine{ID: "old", At: oldAt, Text: "User: old question", User: true}
	lines = []kbwire.ConversationLine{old}
	if err := run(); err != nil || len(sent) != 1 {
		t.Fatalf("backfill old: %d %v", len(sent), err)
	}
	// A restart after the first document keeps the checkpoint in the store.
	store := host.store
	var saved conversationCheckpoint
	if err := json.Unmarshal(store.raw, &saved); err != nil || len(saved.Done) != 1 {
		t.Fatalf("checkpoint not persisted: %+v %v", saved, err)
	}
	// A newer turn inside the 30-minute idle window waits, even in a fresh process.
	newLine := kbwire.ConversationLine{ID: "new", At: newAt, Text: "User: recent question", User: true}
	lines = []kbwire.ConversationLine{old, newLine}
	if err := run(); err != nil || len(sent) != 1 || strings.Contains(strings.Join(sent, "\n"), "recent") {
		t.Fatalf("recent turn flushed early: %d %v", len(sent), err)
	}
	// Time passes past the window; a new instance reads the same progress and sends once.
	newLine.At = now.Add(-31 * time.Minute)
	lines[1] = newLine
	if err := run(); err != nil || len(sent) != 2 || !strings.Contains(sent[1], "recent question") {
		t.Fatalf("idle turn not sent after restart: %d %v", len(sent), err)
	}
	if err := run(); err != nil || len(sent) != 2 {
		t.Fatalf("duplicate delivery: %d", len(sent))
	}
	var final conversationCheckpoint
	if err := json.Unmarshal(store.raw, &final); err != nil || len(final.Done) != 2 || final.Ticket != nil {
		t.Fatalf("final checkpoint: %+v %v", final, err)
	}
}

func TestConversationCardIdentitySurvivesTitleEdit(t *testing.T) {
	line := kbwire.ConversationLine{ID: "decision:task:round", At: time.Unix(10, 0), Card: true, User: true, Text: "Owner: Blue"}
	host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: []kbwire.ConversationLine{line, line}}
	}}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}}
	delivered := 0
	writer.write = func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		delivered += strings.Count(m.Content, "Blue")
		return nil
	}
	for range 2 {
		c := &Component{host: host, memoryRetainer: writer}
		if err := c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {}); err != nil {
			t.Fatal(err)
		}
		line.Text += " (updated matter)"
	}
	if delivered != 1 {
		t.Fatal(delivered)
	}
}

func TestConversationIdleWindowIgnoresExcludedItems(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		sent int
	}{{31 * time.Minute, 1}, {29 * time.Minute, 0}} {
		now := time.Now()
		// Last belongs to a supervision message that was not projected.
		window := kbwire.ConversationWindow{Last: now.Add(-time.Minute), Lines: []kbwire.ConversationLine{
			{ID: "owner", At: now.Add(-tc.age), Text: "User: example", User: true},
		}}
		host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow { return window }}
		writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}}
		sent := 0
		writer.write = func(kbwire.DurableEvent, kbwire.RetainMaterial) error {
			sent++
			return nil
		}
		for range 3 {
			c := &Component{host: host, memoryRetainer: writer}
			if err := c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {}); err != nil {
				t.Fatal(err)
			}
		}
		if sent != tc.sent {
			t.Fatalf("age %s: sent %d, want %d", tc.age, sent, tc.sent)
		}
	}
}

func TestConversationFailedExtractionBacksOff(t *testing.T) {
	lines := []kbwire.ConversationLine{{ID: "a", At: time.Unix(1, 0), Text: "User: example", User: true}}
	host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: lines}
	}}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}, status: "failed"}
	var sent []kbwire.SourceEventID
	var submitErr error = &kbwire.RetainSubmitted{Operation: "op"}
	writer.write = func(event kbwire.DurableEvent, _ kbwire.RetainMaterial) error {
		sent = append(sent, event.EventID)
		return submitErr
	}
	// Every step uses a new component, so only the stored checkpoint can hold it back.
	step := func() (again bool) {
		t.Helper()
		c := &Component{host: host, memoryRetainer: writer}
		if err := c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() { again = true }, func() {}); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		return again
	}
	load := func() (cp conversationCheckpoint) {
		t.Helper()
		if err := json.Unmarshal(host.store.raw, &cp); err != nil {
			t.Fatal(err)
		}
		return cp
	}
	elapse := func() {
		cp := load()
		cp.RetryAt = time.Now().Add(-time.Second)
		host.store.raw, _ = json.Marshal(cp)
	}
	held := func(failures int, delay time.Duration) {
		t.Helper()
		cp, n := load(), len(sent)
		if left := time.Until(cp.RetryAt); cp.Failures != failures || left > delay || left < delay-time.Minute || cp.Cursor.After != 0 || len(cp.Done) != 0 {
			t.Fatalf("failure %d: %+v", failures, cp)
		}
		for range 3 {
			if step() || len(sent) != n {
				t.Fatalf("failure %d resubmitted early", failures)
			}
		}
	}
	for i, delay := range []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour, 6 * time.Hour} {
		step()
		if len(sent) != i+1 || sent[i] != sent[0] {
			t.Fatalf("attempt %d: %v", i+1, sent)
		}
		if step() {
			t.Fatal("failure asked for another turn in this round")
		}
		held(i+1, delay)
		elapse()
	}
	step()
	writer.status = "complete"
	step()
	step()
	if cp := load(); len(sent) != 6 || cp.Failures != 0 || !cp.RetryAt.IsZero() || len(cp.Done) != 1 {
		t.Fatalf("completion: %d %+v", len(sent), cp)
	}

	// Losing the staged text after a lost reply must not bypass the wait.
	lines = []kbwire.ConversationLine{{ID: "b", At: time.Unix(2, 0), Text: "User: removed", User: true}}
	submitErr = context.DeadlineExceeded
	step()
	lines = []kbwire.ConversationLine{{ID: "c", At: time.Unix(3, 0), Text: "User: retained", User: true}}
	submitErr = nil
	writer.status = "cancelled"
	if step() || len(sent) != 7 {
		t.Fatal("regrouped without waiting")
	}
	if cp := load(); cp.Failures != 1 || cp.Pending != nil || time.Until(cp.RetryAt) < 4*time.Minute {
		t.Fatalf("regroup: %+v", cp)
	}
	step()
	if len(sent) != 7 {
		t.Fatal("regrouped batch sent early")
	}
	elapse()
	step()
	step()
	if cp := load(); len(sent) != 8 || cp.Failures != 0 {
		t.Fatalf("regrouped completion: %d %+v", len(sent), cp)
	}
}

type bindingHost struct {
	Host
	bound  bool
	logs   []string
	window kbwire.ConversationWindow
	err    error
}

func (h *bindingHost) MemoryBinding(ctx context.Context, session, project string) (string, time.Time, error) {
	return "local", time.Time{}, h.MemoryReadable(ctx, map[string]string{session: project})[session]
}

func (h *bindingHost) MemoryReadable(_ context.Context, selected map[string]string) map[string]error {
	out := make(map[string]error)
	for session := range selected {
		if out[session] = nil; !h.bound {
			out[session] = kbwire.ConversationRefused("eligibility", "test")
		}
	}
	return out
}

func (h *bindingHost) MemoryWindow(context.Context, string, string, string, time.Time, kbwire.ConversationCursor, func([]kbwire.ConversationLine) bool) (kbwire.ConversationWindow, error) {
	return h.window, h.err
}

func (h *bindingHost) Logf(format string, args ...any) {
	if line := fmt.Sprintf(format, args...); strings.Contains(line, "conversation memory") {
		h.logs = append(h.logs, line)
	}
}

func TestConversationInactiveBindingKeepsSummaries(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		selected, bound, replaced bool
		checkpoint                *conversationCheckpoint
	}{
		{"unbound", true, false, false, &conversationCheckpoint{Done: map[string]bool{"a": true}}},
		{"delivering", true, true, true, &conversationCheckpoint{Done: map[string]bool{"a": true}, Unsettled: time.Now().Add(-29 * time.Minute)}},
		{"never delivered", true, true, false, nil},
		{"stalled", true, true, false, &conversationCheckpoint{Done: map[string]bool{"a": true}, Unsettled: time.Now().Add(-31 * time.Minute)}},
		{"off", false, false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e, store, _ := newSourceEventHarness(t)
			host := &bindingHost{Host: c.host, bound: tc.bound}
			c.host = host
			if err := e.Store.PutProject(&kb.Project{Slug: "work", Name: "Work", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			id := kb.ChatID("example", "thread")
			if err := e.Store.PutChat(&kb.Chat{ID: id, Name: "Example", Source: "example", SourceID: "thread", Projects: []string{"work"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.ApplyUserWithRetain(kb.KindChat, id, kb.UserUpdate{Update: kb.Update{Summary: "PRIVATE-BODY"}}); err != nil {
				t.Fatal(err)
			}
			delivered := 0
			p := &trialWriter{retainTestProvider: &retainTestProvider{configured: true, consumer: "writer", write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error {
				delivered++
				return nil
			}}}
			if tc.selected {
				p.selected = map[string]string{"leader": "work"}
			}
			c.BindExtensions(p)
			if tc.checkpoint != nil {
				if err := store.PutSetting(t.Context(), conversationKey("writer", "work", "leader"), tc.checkpoint); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil {
				t.Fatal(err)
			}
			if want := !tc.replaced; (delivered == 1) != want {
				t.Fatalf("summary deliveries = %d, want sent %v", delivered, want)
			}
			if !tc.selected {
				if len(host.logs) != 0 {
					t.Fatal(host.logs)
				}
				return
			}
			for range 2 {
				evidence, allowed := c.conversationEvidence(t.Context(), p.selected)
				if allowed == nil || allowed("chat:"+id) == tc.replaced {
					t.Fatal("summary recall does not follow the binding")
				}
				_, dialog := evidence[ext.ExperimentalConversationSource("work", "leader")]
				if dialog != tc.bound || slices.Contains(evidence["project:work"], "inactive") == tc.replaced {
					t.Fatal(evidence)
				}
			}
			// One line for each path, without repeats or content.
			logs := strings.Join(host.logs, "\n")
			if want := map[bool]int{true: 3, false: 2}[tc.bound]; len(host.logs) != want || !strings.Contains(logs, "session=leader") || strings.Contains(logs, "PRIVATE-BODY") {
				t.Fatal(logs)
			}
		})
	}
}

func TestConversationFailureIsNamedAndRestoresSummaries(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	host := &bindingHost{Host: c.host, bound: true}
	host.err = kbwire.ConversationStep("history_page", errors.New("PRIVATE-BODY"))
	c.host = host
	sent := 0
	p := &trialWriter{selected: map[string]string{"leader": "work"}, retainTestProvider: &retainTestProvider{configured: true, consumer: "writer", write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error {
		sent++
		return nil
	}}}
	c.BindExtensions(p)
	if err := e.Store.PutProject(&kb.Project{Slug: "work", Name: "Work", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	key := conversationKey("writer", "work", "leader")
	delivers := func() bool {
		c.conversationHealth.Clear() // as after a restart
		return c.conversationDelivers(t.Context(), key, false)
	}
	if err := store.PutSetting(t.Context(), key, conversationCheckpoint{Done: map[string]bool{"a": true}, Projection: conversationProjection}); err != nil {
		t.Fatal(err)
	}
	c.RunLaneSteps(t.Context(), e, "conversation-retain")
	logs := strings.Join(host.logs, "\n")
	if !strings.Contains(logs, "failed session=leader step=history_page class=*errors.errorString") || strings.Contains(logs, "PRIVATE-BODY") {
		t.Fatal(logs)
	}
	var cp conversationCheckpoint
	if _, err := store.Setting(t.Context(), key, &cp); err != nil || cp.Unsettled.IsZero() || len(cp.Done) != 1 || !delivers() {
		t.Fatalf("a first failure: %+v %v", cp, err)
	}
	began := time.Now().Add(-31 * time.Minute).UTC()
	cp.Unsettled = began
	if err := store.PutSetting(t.Context(), key, cp); err != nil {
		t.Fatal(err)
	}
	c.conversationFailed(t.Context(), key)
	if _, err := store.Setting(t.Context(), key, &cp); err != nil || !cp.Unsettled.Equal(began) || delivers() {
		t.Fatalf("a lasting failure keeps the summaries out: %+v %v", cp, err)
	}
	host.err = nil
	host.window = kbwire.ConversationWindow{Lines: []kbwire.ConversationLine{{ID: "b", At: time.Unix(1, 0), Text: "User: example", User: true}}}
	c.RunLaneSteps(t.Context(), e, "conversation-retain")
	if sent != 1 || !delivers() {
		t.Fatalf("recovery: sent %d", sent)
	}
}

// A checkpoint from the earlier projection has only line fingerprints. Its
// documents are written again in place with the lines it had missed.
func TestConversationProjectionRebuildsDeliveredDocuments(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	line := func(id string, minute int, text string, user bool) kbwire.ConversationLine {
		return kbwire.ConversationLine{ID: kbwire.ConversationLineID(id), At: at.Add(time.Duration(minute) * time.Minute), Text: text, User: user}
	}
	long := strings.Repeat("x", 7000)
	old := []kbwire.ConversationLine{line("q1", 1, "User: one"+long, true), line("a1", 2, "Action: read", false), line("q2", 5, "User: two"+long, true), line("a2", 6, "Action: bash", false)}
	full := []kbwire.ConversationLine{old[0], old[1], line("r1", 3, "Assistant: reply one", false), old[2], old[3], line("r2", 7, "Assistant: reply two", false), line("q3", 8, "User: three", true)}
	lines := old
	host := trialHost{store: &trialCheckpointStore{}, read: func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: lines}
	}}
	writer := &trialWriter{retainTestProvider: &retainTestProvider{}, selected: map[string]string{"main": ""}, status: "absent"}
	type document struct {
		text     string
		revision kbwire.EventPosition
	}
	docs, operations, writes := map[string]document{}, map[kbwire.SourceEventID]bool{}, 0
	writer.write = func(event kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		writes++
		if prev, ok := docs[m.Ref.Day]; ok && prev.revision >= event.Position || operations[event.EventID] {
			t.Fatal("a rewrite needs a higher revision and its own operation")
		}
		docs[m.Ref.Day], operations[event.EventID] = document{m.Content, event.Position}, true
		return nil
	}
	run := func() error {
		var err error
		for range 6 {
			c := &Component{host: host, memoryRetainer: writer} // each step after a restart
			if err = c.stepConversation(t.Context(), &kb.Engine{Store: &kb.Store{}}, host, writer, "writer", "main", "", func() {}, func() {}); err != nil {
				return err
			}
		}
		return nil
	}
	if err := run(); err != nil || writes != 2 {
		t.Fatalf("old documents: %d %v", writes, err)
	}
	first := maps.Clone(docs)
	var cp map[string]any
	if err := json.Unmarshal(host.store.raw, &cp); err != nil {
		t.Fatal(err)
	}
	delete(cp, "Projection")
	delete(cp, "Batches")
	host.store.raw, _ = json.Marshal(cp)
	before := string(host.store.raw)
	lines = full
	if err := run(); err == nil || !strings.Contains(err.Error(), "step=previous_documents class=not_found") || string(host.store.raw) != before || writes != 2 {
		t.Fatalf("unconfirmed documents were touched: %v", err)
	}
	writer.status = "complete"
	if err := run(); err != nil {
		t.Fatal(err)
	}
	var all string
	for id, doc := range docs {
		all += doc.text
		if _, ok := first[id]; ok && doc.revision != 2 {
			t.Fatalf("document %s was not replaced", id)
		}
	}
	for _, l := range full {
		if strings.Count(all, l.Text+"\n") != 1 {
			t.Fatalf("%s: %d copies", l.ID, strings.Count(all, l.Text+"\n"))
		}
	}
	settled := writes
	if err := run(); err != nil || writes != settled {
		t.Fatalf("sent again: %d after %d, %v", writes, settled, err)
	}
	var end conversationCheckpoint
	if err := json.Unmarshal(host.store.raw, &end); err != nil || len(end.Rebuild) != 0 || len(end.Batches) != len(docs) || len(end.Done) != len(full) {
		t.Fatalf("checkpoint: %+v %v", end, err)
	}
}

// Recall takes the delivery state from memory. What ends sharing is read again each time.
func TestConversationRecallFollowsSharingAtOnce(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	host := &bindingHost{Host: c.host, bound: true}
	c.host = host
	c.BindExtensions(&trialWriter{selected: map[string]string{"leader": "work"}, retainTestProvider: &retainTestProvider{configured: true, consumer: "writer"}})
	p := &kb.Project{Slug: "work", Name: "Work", Status: "active"}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	key, selected := conversationKey("writer", "work", "leader"), map[string]string{"leader": "work"}
	dialog := ext.ExperimentalConversationSource("work", "leader")
	expect := func(when string, wantDialog, wantReplaced bool) {
		t.Helper()
		evidence, allowed := c.conversationEvidence(t.Context(), selected)
		_, got := evidence[dialog]
		if allowed == nil || got != wantDialog || slices.Contains(evidence["project:work"], "inactive") == wantReplaced {
			t.Fatalf("%s: %v", when, evidence)
		}
	}
	if err := store.PutSetting(t.Context(), key, conversationCheckpoint{Done: map[string]bool{"a": true}, Projection: conversationProjection}); err != nil {
		t.Fatal(err)
	}
	expect("not read since the restart", true, false)
	c.conversationDelivers(t.Context(), key, false)
	expect("delivering", true, true)
	host.bound = false
	expect("unbound", false, false)
	host.bound = true
	p.LocalOnly = true
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	expect("project no longer shared", false, false)
	p.LocalOnly = false
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	expect("shared again", true, true)
	c.conversationHealth.Store(key, conversationHealth{ready: true, purges: memorypurge.Revision() + 1})
	expect("read before a purge", true, false)
}
