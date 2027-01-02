package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/rpc"
)

var memoryRPCDay = time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

type memoryRPCHarness struct {
	peer *rpc.Peer

	mu       sync.Mutex
	onMemory func(device string, params json.RawMessage) (any, error)
}

func (h *memoryRPCHarness) answerMemory(fn func(device string, params json.RawMessage) (any, error)) {
	h.mu.Lock()
	h.onMemory = fn
	h.mu.Unlock()
}

func newMemoryRPCHarness(t *testing.T) *memoryRPCHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	h := &memoryRPCHarness{}
	connected := make(chan *rpc.Peer, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case connected <- peer:
				default:
				}
				return assistant.Hello{
					Owner:     "owner",
					Assistant: assistantwire.Placement{MachineID: "server"},
				}, nil
			case assistantwire.DeviceMethod.Name:
				var call assistant.DeviceCall
				if err := json.Unmarshal(params, &call); err != nil {
					return nil, err
				}
				switch call.Method {
				case assistant.DeviceDevicesList:
					return map[string]any{
						"devices": []assistant.Device{
							{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
						},
					}, nil
				case assistant.DeviceAssistantMemory:
					h.mu.Lock()
					fn := h.onMemory
					h.mu.Unlock()
					if fn == nil {
						return map[string]any{"files": []any{}}, nil
					}
					return fn(call.Device, call.Params)
				}
				return map[string]any{}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}
		_ = peer.Serve(r.Context(), conn)
	}))

	store := &platformtest.MemStore{}
	if err := store.PutSetting(context.Background(), settings.ProfileKey, assistant.Settings{
		MachineID: "server",
		Main:      "main-0000-0000",
	}); err != nil {
		t.Fatal(err)
	}

	b := assistant.NewBusHub(assistant.BusOptions{
		Hub:     srv.URL,
		Token:   "jb_test",
		Deploy:  "child",
		Backoff: 10 * time.Millisecond,
		Logf:    func(string, ...any) {},
	})
	svc := assistant.New(assistant.Options{
		Hub:   b,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
	})
	served := make(chan error, 1)
	go func() {
		served <- b.Serve(ctx, svc)
	}()
	t.Cleanup(func() {
		svc.Close()
		cancel()
		<-served
		srv.Close()
	})

	select {
	case h.peer = <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assistant service bus hello")
	}
	if err := b.Wait(ctx); err != nil {
		t.Fatalf("bus wait: %v", err)
	}
	return h
}

func askMemoryRPC(t *testing.T, h *memoryRPCHarness, method, params string, out any) error {
	t.Helper()
	return h.peer.Call(context.Background(), method, json.RawMessage(params), out)
}

func rpcCodeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// assistant.memory (memoryread): an extension granted assistant.memory.read lists the assistant's own memory,
// never the health space's, with the frontmatter read and the text bounded.
func TestExtensionMemoryListsTheAssistantsOwn(t *testing.T) {
	h := newMemoryRPCHarness(t)
	created := memoryRPCDay.Add(-time.Hour)
	var asked []map[string]any
	h.answerMemory(func(_ string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		asked = append(asked, p)
		return map[string]any{"files": []map[string]any{
			{"name": "MEMORY.md", "content": "- [Travel](travel.md) — window seats", "updated_at": memoryRPCDay},
			{"name": "plain.md", "content": "no frontmatter here", "updated_at": memoryRPCDay},
			{"name": "travel.md", "content": "---\nname: travel\ndescription: \"Prefers window seats\"\nmetadata:\n  type: user\n---\n\nWindow seats.\n",
				"updated_at": memoryRPCDay, "created_at": created},
			{"name": "work.md", "content": "---\ndescription: Short replies\ntype: feedback\n---\nBe brief.", "updated_at": memoryRPCDay},
		}}, nil
	})
	var res assistantwire.AssistantMemoryResult
	if err := askMemoryRPC(t, h, assistantwire.MethodAssistantMemory, `{}`, &res); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0]["op"] != "list" || asked[0]["cwd"] != "/home/me/.persona/assistant" {
		t.Fatalf("the node was asked %v", asked)
	}
	var names []string
	for _, e := range res.Entries {
		names = append(names, e.Name)
		if e.Content != "" {
			t.Errorf("%s: content without include_content", e.Name)
		}
	}
	if strings.Join(names, ",") != "plain.md,travel.md,work.md" { // the index is not an entry
		t.Fatalf("entries %v", names)
	}
	plain, travel, work := res.Entries[0], res.Entries[1], res.Entries[2]
	if plain.Description != "" || plain.Type != "" || plain.Created != nil || !plain.Modified.Equal(memoryRPCDay) || plain.Size != len("no frontmatter here") {
		t.Errorf("plain %+v", plain)
	}
	if travel.Description != "Prefers window seats" || travel.Type != "user" || travel.Created == nil || !travel.Created.Equal(created) {
		t.Errorf("travel %+v", travel)
	}
	if work.Description != "Short replies" || work.Type != "feedback" {
		t.Errorf("work %+v", work)
	}

	res = assistantwire.AssistantMemoryResult{}
	if err := askMemoryRPC(t, h, assistantwire.MethodAssistantMemory, `{"include_content":true}`, &res); err != nil {
		t.Fatal(err)
	}
	if res.Entries[2].Content != "---\ndescription: Short replies\ntype: feedback\n---\nBe brief." || res.Entries[2].Truncated {
		t.Errorf("content %+v", res.Entries[2])
	}
	if asked[1]["cwd"] != "/home/me/.persona/assistant" {
		t.Fatalf("the second list went to %v", asked[1]["cwd"])
	}
	// Strict params: no space to ask for (the health space is never an extension's).
	if err := askMemoryRPC(t, h, assistantwire.MethodAssistantMemory, `{"space":"health"}`, &res); rpcCodeOf(err) != "invalid_params" {
		t.Fatalf("space: %v", err)
	}
}

// Long texts are cut per entry and over the page; no memory directory is no entries.
func TestExtensionMemoryBounds(t *testing.T) {
	h := newMemoryRPCHarness(t)
	long := strings.Repeat("é", assistantwire.AssistantMemoryEntryMax) // two bytes each: twice the bound
	var files []map[string]any
	for i := range 40 {
		files = append(files, map[string]any{"name": string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".md", "content": long, "updated_at": memoryRPCDay})
	}
	h.answerMemory(func(string, json.RawMessage) (any, error) { return map[string]any{"files": files}, nil })
	var res assistantwire.AssistantMemoryResult
	if err := askMemoryRPC(t, h, assistantwire.MethodAssistantMemory, `{"include_content":true}`, &res); err != nil {
		t.Fatal(err)
	}
	total := 0
	for i, e := range res.Entries {
		if !e.Truncated || len(e.Content) > assistantwire.AssistantMemoryEntryMax || !strings.HasPrefix(long, e.Content) || e.Size != len(long) {
			t.Fatalf("entry %d: %d bytes, truncated %v", i, len(e.Content), e.Truncated)
		}
		total += len(e.Content)
	}
	if len(res.Entries) != 40 || total > assistantwire.AssistantMemoryTotalMax || res.Entries[39].Content != "" {
		t.Fatalf("%d entries, %d bytes, last %d", len(res.Entries), total, len(res.Entries[39].Content))
	}

	h.answerMemory(func(string, json.RawMessage) (any, error) { return map[string]any{"files": []any{}}, nil })
	res = assistantwire.AssistantMemoryResult{}
	if err := askMemoryRPC(t, h, assistantwire.MethodAssistantMemory, `{}`, &res); err != nil || res.Entries == nil || len(res.Entries) != 0 {
		t.Fatalf("empty: %+v %v", res, err)
	}
}
