package kbsrc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// observedHub is a synthetic hub that answers kb.recent and kb.list from handlers and records every call. Like the
// real hub it decodes parameters strictly: refuse says which parameter names the simulated hub does not know.
type observedHub struct {
	t      *testing.T
	mu     sync.Mutex
	calls  []observedCall
	recent func(p map[string]any) ([]wire.KBEntry, *ext.Error)
	list   func(p map[string]any) ([]wire.KBEntry, *ext.Error)
	// refuse: parameter names a hub of an earlier version does not know, per method.
	refuse map[string][]string
}

type observedCall struct {
	method string
	params map[string]any
}

func (o *observedHub) connect(ctx context.Context) Hub {
	o.t.Helper()
	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	got := make(chan *ext.Hub, 1)
	prog := ext.Program{ID: "enkeep-memory", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		got <- h
		return nil, nil
	}}
	go func() { _ = ext.Serve(ctx, toExt, toHub, prog) }()
	var wmu sync.Mutex
	send := func(fr frameT) {
		b, _ := json.Marshal(fr)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = fromHub.Write(append(b, '\n'))
	}
	go func() {
		sc := bufio.NewScanner(fromExt)
		sc.Buffer(make([]byte, 1<<16), 1<<24)
		for sc.Scan() {
			var fr frameT
			if json.Unmarshal(sc.Bytes(), &fr) != nil || fr.Method == "" {
				continue
			}
			params := map[string]any{}
			_ = json.Unmarshal(fr.Params, &params)
			o.mu.Lock()
			o.calls = append(o.calls, observedCall{fr.Method, params})
			o.mu.Unlock()
			out := frameT{ID: fr.ID}
			var items []wire.KBEntry
			var eerr *ext.Error
			for _, name := range o.refuse[fr.Method] {
				if _, ok := params[name]; ok {
					eerr = &ext.Error{Code: wire.KBErrorCodeInvalidParams, Message: fr.Method + ": unknown field " + name}
				}
			}
			switch {
			case eerr != nil:
			case fr.Method == "kb.recent" && o.recent != nil:
				items, eerr = o.recent(params)
			case fr.Method == "kb.list" && o.list != nil:
				items, eerr = o.list(params)
			default:
				eerr = &ext.Error{Code: "unknown_method", Message: fr.Method}
			}
			if eerr != nil {
				out.Error = eerr
			} else {
				out.Result, _ = json.Marshal(map[string]any{"items": items})
			}
			send(out)
		}
	}()
	send(frameT{ID: "h1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	select {
	case h := <-got:
		return Hub{H: h, Ext: "enkeep-memory"}
	case <-time.After(5 * time.Second):
		o.t.Fatal("the extension did not initialize")
		return Hub{}
	}
}

func (o *observedHub) count(method string, pred func(map[string]any) bool) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, c := range o.calls {
		if c.method == method && (pred == nil || pred(c.params)) {
			n++
		}
	}
	return n
}

func (o *observedHub) snapshot() []observedCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]observedCall(nil), o.calls...)
}

func byObserved(p map[string]any) bool { v, _ := p["by_observed"].(bool); return v }

var (
	dayStart = time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	longAgo  = dayStart.AddDate(0, 0, -5)
)

func entryOf(kind, id string, updated, seen time.Time) wire.KBEntry {
	return wire.KBEntry{Kind: kind, ID: id, Name: id, Updated: updated, Seen: seen}
}

func ids(es []wire.KBEntry) map[string]bool {
	m := map[string]bool{}
	for _, e := range es {
		m[e.Kind+"/"+e.ID] = true
	}
	return m
}

// A hub that knows by_observed: documents and meetings are asked for with it, so a document written days ago and
// stored today is picked up; chats and the plain query are as before.
func TestRecentAsksDocsAndMeetingsByObserved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oh := &observedHub{t: t}
	oh.recent = func(p map[string]any) ([]wire.KBEntry, *ext.Error) {
		if byObserved(p) {
			return []wire.KBEntry{entryOf("docs", "late-doc", longAgo, dayStart.Add(9*time.Hour)), entryOf("meetings", "late-meeting", longAgo, dayStart.Add(10*time.Hour))}, nil
		}
		return []wire.KBEntry{entryOf("chats", "chat-1", dayStart.Add(time.Hour), time.Time{}), entryOf("docs", "fresh-doc", dayStart.Add(2*time.Hour), time.Time{})}, nil
	}
	h := oh.connect(ctx)
	got, err := h.Recent(ctx, dayStart, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"chats/chat-1", "docs/fresh-doc", "docs/late-doc", "meetings/late-meeting"} {
		if !ids(got)[want] {
			t.Errorf("missing %s in %v", want, ids(got))
		}
	}
	if n := oh.count("kb.recent", byObserved); n != 1 {
		t.Errorf("by_observed queries = %d, want 1", n)
	}
	if n := oh.count("kb.recent", func(p map[string]any) bool { return !byObserved(p) }); n != 1 {
		t.Errorf("plain queries = %d, want 1", n)
	}
	for _, c := range oh.snapshot() {
		if byObserved(c.params) {
			ks, _ := c.params["kinds"].([]any)
			if len(ks) != 2 || ks[0] != "docs" || ks[1] != "meetings" {
				t.Errorf("by_observed kinds = %v, want [docs meetings]", ks)
			}
		} else if _, has := c.params["by_observed"]; has {
			t.Errorf("the plain query carries by_observed: %v", c.params)
		}
	}
	if oh.count("kb.list", nil) != 0 {
		t.Errorf("a hub with by_observed must not need kb.list")
	}
}

// Only the kinds asked for: chats alone never carry by_observed, documents alone ask once more, by_observed.
func TestRecentForKindsLimitsByObservedToDocsAndMeetings(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oh := &observedHub{t: t}
	oh.recent = func(p map[string]any) ([]wire.KBEntry, *ext.Error) { return nil, nil }
	h := oh.connect(ctx)
	if _, err := h.RecentForKinds(ctx, dayStart, time.Time{}, []string{"chats"}); err != nil {
		t.Fatal(err)
	}
	if n := oh.count("kb.recent", nil); n != 1 || oh.count("kb.recent", byObserved) != 0 {
		t.Errorf("chats only: %d queries, %d by_observed; want 1 and 0", n, oh.count("kb.recent", byObserved))
	}
	if _, err := h.RecentForKinds(ctx, dayStart, time.Time{}, []string{"chats", "docs"}); err != nil {
		t.Fatal(err)
	}
	calls := oh.snapshot()
	last := calls[len(calls)-1]
	ks, _ := last.params["kinds"].([]any)
	if !byObserved(last.params) || len(ks) != 1 || ks[0] != "docs" {
		t.Errorf("chats+docs: last query %v, want by_observed for [docs] only", last.params)
	}
}

// A hub before by_observed refuses it as an unknown parameter: the query is not repeated, kb.list(observed_since)
// stands in for it, bounded and without what the plain query already gave.
func TestRecentFallsBackToObservedSinceOnOldHub(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oh := &observedHub{t: t, refuse: map[string][]string{"kb.recent": {"by_observed"}}}
	oh.recent = func(p map[string]any) ([]wire.KBEntry, *ext.Error) {
		return []wire.KBEntry{entryOf("docs", "fresh-doc", dayStart.Add(2*time.Hour), time.Time{})}, nil
	}
	oh.list = func(p map[string]any) ([]wire.KBEntry, *ext.Error) {
		if p["observed_since"] != dayStart.Format(time.RFC3339) {
			return nil, &ext.Error{Code: wire.KBErrorCodeInvalidParams, Message: "observed_since missing"}
		}
		if p["kind"] != "docs" {
			return nil, nil
		}
		items := []wire.KBEntry{entryOf("docs", "fresh-doc", dayStart.Add(2*time.Hour), time.Time{})} // already in the plain answer
		for i := 0; i < ObservedBackfillCap+15; i++ {
			// Seen later for a higher i: the newest observed are kept when the cap cuts.
			items = append(items, entryOf("docs", fmt.Sprintf("late-%02d", i), longAgo, dayStart.Add(time.Duration(i+1)*time.Minute)))
		}
		return items, nil
	}
	h := oh.connect(ctx)
	got, err := h.Recent(ctx, dayStart, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	have := ids(got)
	if !have["docs/fresh-doc"] {
		t.Errorf("the plain answer is lost: %v", have)
	}
	extra := 0
	for k := range have {
		if k != "docs/fresh-doc" {
			extra++
		}
	}
	if extra != ObservedBackfillCap {
		t.Errorf("fallback added %d entries, want the cap %d", extra, ObservedBackfillCap)
	}
	if !have["docs/late-"+fmt.Sprintf("%02d", ObservedBackfillCap+14)] || have["docs/late-00"] {
		t.Errorf("the cap must keep the newest observed and cut the oldest: %v", have)
	}
	// The refusal is remembered: the next read does not send by_observed again, and returns the same entries.
	again, err := h.Recent(ctx, dayStart, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if n := oh.count("kb.recent", byObserved); n != 1 {
		t.Errorf("by_observed sent %d times, want once (the refusal is remembered)", n)
	}
	if len(ids(again)) != len(have) {
		t.Errorf("an idempotent read gave %d entries after %d", len(ids(again)), len(have))
	}
}

// A hub older still, with neither by_observed nor observed_since: the day is read as before, nothing fails.
func TestRecentOnHubWithoutObservedSince(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oh := &observedHub{t: t, refuse: map[string][]string{"kb.recent": {"by_observed"}, "kb.list": {"observed_since"}}}
	oh.recent = func(p map[string]any) ([]wire.KBEntry, *ext.Error) {
		return []wire.KBEntry{entryOf("docs", "fresh-doc", dayStart.Add(time.Hour), time.Time{})}, nil
	}
	oh.list = func(p map[string]any) ([]wire.KBEntry, *ext.Error) { return nil, nil }
	h := oh.connect(ctx)
	got, err := h.Recent(ctx, dayStart, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "fresh-doc" {
		t.Errorf("got %v, want only the plain answer", ids(got))
	}
}

// Any other failure is not a hub that does not know the parameter: it is reported, not hidden.
func TestRecentObservedTransientErrorIsReported(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oh := &observedHub{t: t}
	oh.recent = func(p map[string]any) ([]wire.KBEntry, *ext.Error) {
		if byObserved(p) {
			return nil, &ext.Error{Code: "kb_unavailable", Message: "not open yet"}
		}
		return nil, nil
	}
	h := oh.connect(ctx)
	if _, err := h.Recent(ctx, dayStart, time.Time{}); err == nil {
		t.Fatal("a transient failure of the by_observed query was swallowed")
	}
	if oh.count("kb.list", nil) != 0 {
		t.Errorf("a transient failure must not start the fallback")
	}
}

func TestObservedAtIsTheLatestOfTheThreeTimes(t *testing.T) {
	e := wire.KBEntry{Updated: longAgo, Seen: dayStart, BodyFetchedAt: dayStart.Add(time.Hour)}
	if got := ObservedAt(e); !got.Equal(dayStart.Add(time.Hour)) {
		t.Errorf("ObservedAt = %v", got)
	}
	e.BodyFetchedAt = time.Time{}
	if got := ObservedAt(e); !got.Equal(dayStart) {
		t.Errorf("ObservedAt without fetch = %v", got)
	}
	if got := ObservedAt(wire.KBEntry{Updated: dayStart}); !got.Equal(dayStart) {
		t.Errorf("ObservedAt of an entry never observed = %v", got)
	}
}
