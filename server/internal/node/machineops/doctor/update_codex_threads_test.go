package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	updateThreadMain  = "11111111-2222-3333-4444-555555555555"
	updateThreadOther = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

// fakeAppServer answers the update read's calls as a Codex app-server does: a paged loaded list, idle threads, and a
// turn running in the ephemeral one. It is an InventoryCodexServer for spec.
type fakeAppServer struct {
	spec    proto.CodexServer
	mu      sync.Mutex
	threads []string
	// ephemeral is the thread a title was generated in, still working.
	ephemeral string
	// background overrides the terminals of every thread; pages does it by cursor.
	background map[string]any
	pages      map[string]map[string]any
	reject     string   // the method that fails
	waiting    []string // threads with an interaction waiting on this connection
	closed     bool
	got        []string
}

func (f *fakeAppServer) call(ctx context.Context, method string, params, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, method)
	if err := ctx.Err(); err != nil {
		return err
	}
	if method == f.reject {
		return errors.New("rejected")
	}
	p := params.(map[string]any)
	var result map[string]any
	switch method {
	case "thread/loaded/list":
		switch {
		case p["cursor"] == nil && len(f.threads) > 1:
			result = map[string]any{"data": f.threads[:1], "nextCursor": "page2"}
		case len(f.threads) > 1:
			result = map[string]any{"data": f.threads[1:]}
		default:
			result = map[string]any{"data": f.threads}
		}
	case "thread/read":
		status := "idle"
		if p["threadId"] == f.ephemeral {
			status = "active"
		}
		result = map[string]any{"thread": map[string]any{"id": p["threadId"], "name": "synthetic title", "preview": "synthetic preview",
			"ephemeral": p["threadId"] == f.ephemeral, "status": map[string]any{"type": status, "activeFlags": []string{}}}}
	case "thread/backgroundTerminals/list":
		result = map[string]any{"data": []any{}}
		if f.background != nil {
			result = f.background
		}
		if f.pages != nil {
			cursor, _ := p["cursor"].(string)
			result = f.pages[cursor]
		}
	default:
		return errors.New("the read mutated the runtime through " + method)
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (f *fakeAppServer) Serves(spec proto.CodexServer) bool { return f.spec == spec }

func (f *fakeAppServer) ObserveUpdateThreads(ctx context.Context) (UpdateCodexObservation, error) {
	return ObserveCodexThreads(ctx, "fixture", "generation-1", f.call, func() (bool, []string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.closed, f.waiting
	})
}

func oneTerminal(id string) map[string]any {
	return map[string]any{"data": []any{map[string]any{"processId": id, "command": "synthetic work"}}}
}

func TestUpdateCodexInventoryRetainsEphemeralThreads(t *testing.T) {
	f := &fakeAppServer{threads: []string{updateThreadOther, updateThreadMain}, ephemeral: updateThreadOther, waiting: []string{updateThreadMain, "elsewhere"}}
	out, err := f.ObserveUpdateThreads(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Threads) != 2 || len(out.Revision) != 64 || out.Generation != "generation-1" || out.Instance != "fixture" {
		t.Fatalf("incomplete source observation: %+v", out)
	}
	main, other := out.Threads[0], out.Threads[1]
	if main.ID != updateThreadMain || main.Status != proto.StatusIdle || main.PendingInteractions != 1 {
		t.Fatalf("idle thread with a question: %+v", main)
	}
	if !other.Ephemeral || other.Status != proto.StatusWorking || other.PendingInteractions != 0 {
		t.Fatalf("ephemeral activity was hidden as idle: %+v", other)
	}
}

func TestUpdateCodexInventoryRefusesWhatItCannotRead(t *testing.T) {
	for name, f := range map[string]*fakeAppServer{
		"unread thread":     {threads: []string{updateThreadMain}, reject: "thread/read"},
		"no loaded list":    {threads: []string{updateThreadMain}, reject: "thread/loaded/list"},
		"duplicate loaded":  {threads: []string{updateThreadMain, updateThreadMain}},
		"invalid thread id": {threads: []string{"../x"}},
		"disconnected":      {threads: []string{updateThreadMain}, closed: true},
	} {
		if out, err := f.ObserveUpdateThreads(t.Context()); err == nil || out.Revision != "" {
			t.Errorf("%s was certified: %+v", name, out)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&fakeAppServer{threads: []string{updateThreadMain}}).ObserveUpdateThreads(ctx); err == nil {
		t.Error("canceled read produced evidence")
	}
}

func TestUpdateCodexInventoryRefusesAListThatChanged(t *testing.T) {
	f := &fakeAppServer{threads: []string{updateThreadMain}}
	lists := 0
	call := func(ctx context.Context, method string, params, out any) error {
		if method == "thread/loaded/list" {
			if lists++; lists == 2 {
				f.threads = []string{updateThreadOther}
			}
		}
		return f.call(ctx, method, params, out)
	}
	if _, err := ObserveCodexThreads(t.Context(), "fixture", "g", call, func() (bool, []string) { return true, nil }); err == nil {
		t.Fatal("a thread loaded during the read was missed")
	}
}

func TestUpdateCodexInventoryRequiresFreshExplicitBackground(t *testing.T) {
	f := &fakeAppServer{threads: []string{updateThreadMain}}
	for _, response := range []map[string]any{{}, {"data": nil}, {"data": "invalid"}, {"data": []any{nil}}} {
		f.background = response
		if _, err := f.ObserveUpdateThreads(t.Context()); err == nil {
			t.Fatalf("unknown background response became empty: %+v", response)
		}
	}
	f.background = oneTerminal("fixture-process")
	out, err := f.ObserveUpdateThreads(t.Context())
	if err != nil || len(out.Threads) != 1 || out.Threads[0].BackgroundTerminals != 1 || out.Threads[0].BackgroundRevision == "" {
		t.Fatalf("idle parent lost its running background terminal: %+v %v", out, err)
	}
	f.reject = "thread/backgroundTerminals/list"
	if _, err := f.ObserveUpdateThreads(t.Context()); err == nil {
		t.Fatal("failed fresh terminal read used a cached empty list")
	}
}

func TestUpdateCodexBackgroundReadsAllPages(t *testing.T) {
	f := &fakeAppServer{threads: []string{updateThreadMain}, pages: map[string]map[string]any{
		"":     {"data": []any{}, "nextCursor": "more"},
		"more": oneTerminal("last-page-process"),
	}}
	out, err := f.ObserveUpdateThreads(t.Context())
	if err != nil || len(out.Threads) != 1 || out.Threads[0].BackgroundTerminals != 1 {
		t.Fatalf("later-page work was omitted: %+v %v", out, err)
	}
	reads := len(slices.DeleteFunc(slices.Clone(f.got), func(m string) bool { return m != "thread/backgroundTerminals/list" }))
	if reads != 2 {
		t.Fatalf("read %d pages, want both", reads)
	}
}

func TestUpdateCodexBackgroundRefusesIncompletePagination(t *testing.T) {
	for name, more := range map[string]map[string]any{
		"missing-page":     nil,
		"cycle":            {"data": []any{}, "nextCursor": "more"},
		"duplicate":        oneTerminal("one"),
		"missing-identity": {"data": []any{map[string]any{"command": "synthetic"}}},
	} {
		first := oneTerminal("one")
		first["nextCursor"] = "more"
		f := &fakeAppServer{threads: []string{updateThreadMain}, pages: map[string]map[string]any{"": first, "more": more}}
		if _, err := f.ObserveUpdateThreads(t.Context()); err == nil {
			t.Errorf("%s: incomplete terminal pages were certified complete", name)
		}
	}
}
