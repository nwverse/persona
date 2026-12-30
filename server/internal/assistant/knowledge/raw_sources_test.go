package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestOriginalDocumentWaitsForFullBody(t *testing.T) {
	st, err := kb.NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st}
	c := &Component{host: trialHost{}, memoryRetainer: &retainTestProvider{}}
	it := &kb.Item{Kind: kb.KindDoc, Source: "example", ID: "atlas", Title: "Research", URL: "https://example.org/report", Summary: "Editorial notes"}
	const full = "First paragraph.\n\nFinal paragraph."
	for _, body := range []string{"", it.URL, it.Title, full} {
		it.Content = body
		it.BodyState = ""
		if err := st.PutItem(it); err != nil {
			t.Fatal(err)
		}
		_, head, err := st.SourceEventHead()
		if err != nil || head == 0 {
			t.Fatal(head, err)
		}
		events, err := st.SourceEventReceipts(head-1, 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err)
		}
		ref := events[0].SourceRefs[0]
		m, _, err := c.rawMaterial(t.Context(), e, "writer", ref)
		if body != full {
			if m != nil || !errors.Is(err, errRetainBackoff) {
				t.Fatalf("stub escaped: %v", err)
			}
			continue
		}
		if err != nil || m == nil || m.Content != full || m.SharedWithWorkers {
			t.Fatalf("full body unavailable: %v", err)
		}
	}
}

func TestOriginalBudgetAndProjectCoverage(t *testing.T) {
	day := time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)
	var s rawSpend
	if !s.reserve(day, rawCost(1, 50), 2) || !s.reserve(day, 1, 2) || s.reserve(day, 1, 2) || !s.reserve(day.Add(time.Minute), 2, 2) || s.reserve(day, 1, 2) {
		t.Fatal("budget")
	}
	p := rawPlan{Delivered: map[string]bool{"a": true, "b": true}, Jobs: []rawJob{{Projects: []string{"a"}}}}
	if r := p.coverage(); r["a"] || !r["b"] {
		t.Fatal(r)
	}
}

type rawTestStore struct {
	platform.Store
	settings map[string]json.RawMessage
}

func (s *rawTestStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if s.settings[key] == nil {
		return false, nil
	}
	return true, json.Unmarshal(s.settings[key], out)
}
func (s *rawTestStore) UpdateSetting(_ context.Context, key string, fn func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	data, err := fn(s.settings[key])
	if err == nil {
		s.settings[key] = data
	}
	return data, err
}

type rawTestHost struct {
	trialHost
	db *rawTestStore
}

func (h rawTestHost) Store() platform.Store { return h.db }

type rawTestWriter struct {
	trialWriter
	opt   kbwire.RawSourceOptions
	reads int
}

func (w *rawTestWriter) RawSourceOptions(kbwire.EventConsumer) kbwire.RawSourceOptions { return w.opt }
func (w *rawTestWriter) PublishRawCoverage(kbwire.EventConsumer, map[string][]string)  {}
func (w *rawTestWriter) MemoryDocument(_ context.Context, source, link string) (string, error) {
	w.reads++
	if source != "example" || !strings.HasSuffix(link, "report") {
		return "", errors.New("unsupported")
	}
	return "First paragraph.\nFinal paragraph.", nil
}
func rawTestSetup(t *testing.T) (rawTestHost, *rawTestWriter, *kb.Engine) {
	st, err := kb.NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	h := rawTestHost{db: &rawTestStore{settings: map[string]json.RawMessage{}}}
	w := &rawTestWriter{trialWriter: trialWriter{retainTestProvider: &retainTestProvider{consumer: "writer"}, selected: map[string]string{"main": ""}}, opt: kbwire.RawSourceOptions{Enabled: true, Start: "2020-01-01", Rate: 100, Connector: "example"}}
	return h, w, &kb.Engine{Store: st}
}
func TestOriginalBackfillPreviewRestartAndDenial(t *testing.T) {
	h, w, e := rawTestSetup(t)
	for _, id := range []string{"report", "unsupported"} {
		if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, Source: "example", ID: id, Title: "Research", URL: "https://example.org/" + id, Seen: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	var sends int
	w.write = func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sends++
		if m.Content != "First paragraph.\nFinal paragraph." || m.SharedWithWorkers {
			t.Fatal("wrong document")
		}
		return &kbwire.RetainSubmitted{Operation: "op"}
	}
	for i := range 10 {
		c := &Component{host: h, memoryRetainer: w}
		if i == 5 {
			if sends != 0 {
				t.Fatal("preview sent data")
			}
			w.opt.Daily = 1
		}
		if i == 6 {
			w.status = "complete"
		}
		if err := c.fillOriginalDocument(t.Context(), e, "writer", w.opt); err != nil {
			t.Fatal(err)
		}
		if err := c.rawRound(t.Context(), e, "writer", w.opt); err != nil && !errors.Is(err, errRetainBackoff) {
			t.Fatal(err)
		}
	}
	if w.reads != 2 || sends != 1 {
		t.Fatalf("reads=%d sends=%d", w.reads, sends)
	}
}
func TestStableOriginalConversationAcrossRestart(t *testing.T) {
	h, w, e := rawTestSetup(t)
	w.opt.Daily = 10
	lines := []kbwire.ConversationLine{{ID: "1", At: time.Unix(1700000000, 0), Text: "User: example", User: true}}
	h.read = func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: lines}
	}
	var events []kbwire.DurableEvent
	w.write = func(ev kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		events = append(events, ev)
		if !strings.Contains(m.Content, "User: example") || len(events) == 2 && !strings.Contains(m.Content, "Assistant: reply") {
			t.Fatal("lost original text")
		}
		return &kbwire.RetainSubmitted{Operation: "op"}
	}
	w.status = "complete"
	for i := range 10 {
		if i == 5 {
			lines = append(lines, kbwire.ConversationLine{ID: "2", At: time.Unix(1700000001, 0), Text: "Assistant: reply"})
		}
		c := &Component{host: h, memoryRetainer: w}
		if err := c.rawConversation(t.Context(), e, autoHost{h, map[string]kbwire.OriginalConversation{"main": {Machine: "server"}}}, w, "writer", "main", "", "server", time.Time{}, w.opt, func() {}); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 2 || events[0].SourceRefs[0].Day != events[1].SourceRefs[0].Day || events[0].EventID == events[1].EventID || events[1].Position != 2 {
		t.Fatalf("unstable conversation: %d writes", len(events))
	}
}

type autoHost struct {
	rawTestHost
	rows map[string]kbwire.OriginalConversation
}

func (h autoHost) OriginalCurrent(id string, b kbwire.OriginalConversation) bool {
	return h.rows[id] == b
}

func (h autoHost) OriginalConversations(_ context.Context, only string) map[string]kbwire.OriginalConversation {
	out := map[string]kbwire.OriginalConversation{}
	for id, row := range h.rows {
		if only == "" || id == only {
			out[id] = row
		}
	}
	return out
}

func TestOriginalAutoPreviewAndDailyLimit(t *testing.T) {
	h, w, e := rawTestSetup(t)
	h.read = func(kbwire.ConversationCursor) kbwire.ConversationWindow {
		return kbwire.ConversationWindow{Lines: []kbwire.ConversationLine{
			{User: true, ID: "one", At: time.Unix(1700000000, 0), Text: "User: example"},
			{ID: "two", At: time.Unix(1700000001, 0), Text: "Action: tool"},
		}}
	}
	auto := autoHost{h, map[string]kbwire.OriginalConversation{
		"old":   {Machine: "server", Updated: time.Unix(1700000001, 0)},
		"new":   {Machine: "server", Updated: time.Unix(1700000020, 0)},
		"other": {Machine: "server", Project: "excluded"},
	}}
	w.opt.Excluded = "hidden, excluded"
	w.opt.Daily = 1
	w.selected = nil
	var sends int
	w.write = func(ev kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sends++
		if m.SharedWithWorkers || strings.Contains(m.Content, "Action:") || string(m.Ref.SourceID) != ext.ExperimentalConversationSource("", "new") {
			t.Fatal("wrong visibility, priority or source")
		}
		return nil
	}
	for range 2 {
		c := &Component{host: auto, memoryRetainer: w}
		for i := range 5 {
			c.originalRound(t.Context(), e, auto, w, "writer", w.opt)
			if i == 0 && (c.rawScan == nil || c.rawScan.preview || c.rawScan.count != 2-sends || c.rawScan.cents != int64(2-sends)) {
				t.Fatalf("preview %+v, sent %d", c.rawScan, sends)
			}
		}
		if sends != 1 {
			t.Fatalf("sent %d", sends)
		}
	}
}

func TestOriginalBacklogCannotBypassPreview(t *testing.T) {
	h, w, e := rawTestSetup(t)
	c := &Component{host: h, memoryRetainer: w}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "sample", Source: "example", Content: "full text"}); err != nil {
		t.Fatal(err)
	}
	_, head, err := e.Store.SourceEventHead()
	if err != nil || head == 0 {
		t.Fatal(err)
	}
	if _, err := c.rawHistorical(t.Context(), e, "writer", head); !errors.Is(err, errRetainBackoff) {
		t.Fatal("missed startup fence")
	}
	if err := c.rawRound(t.Context(), e, "writer", w.opt); err != nil {
		t.Fatal(err)
	}
	for _, position := range []kbwire.EventPosition{head, head + 1} {
		old, err := c.rawHistorical(t.Context(), e, "writer", position)
		if err != nil || old != (position == head) {
			t.Fatal("wrong history boundary", err)
		}
	}
	w.opt.Enabled = false
	if old, err := c.rawHistorical(t.Context(), e, "writer", head); err != nil || old {
		t.Fatal("rollback blocked")
	}
}
