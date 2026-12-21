package node

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeCodexBus plays the Codex App's IPC bus: it answers initialize, asks the new client a discovery question (as the
// App does for other clients' requests), and has one window owning `owned`.
type fakeCodexBus struct {
	owned  string
	opened atomic.Bool // the App was asked to open `later`: from then on it owns it too
	later  string
	turns  chan map[string]any
	stops  chan map[string]any // interrupt requests the owning window took
	asked  chan bool           // the client answered the bus's discovery question

	// The owning window's thread settings (codex_desktop_effort.go): the updates it took, the effort it reads back,
	// and how it answers an update (an error, not applied, applied but read back unchanged).
	settings   chan map[string]any
	mu         sync.Mutex
	model      string
	effort     *string
	refuse     string
	notApplied bool
	unchanged  bool
}

// holds: the window owns the request's thread.
func (b *fakeCodexBus) holds(params map[string]any) bool {
	return params["conversationId"] == b.owned || b.opened.Load() && params["conversationId"] == b.later
}

func startFakeCodexBus(t *testing.T, owned string) (home string, bus *fakeCodexBus) {
	t.Helper()
	// The home of an App: its sidebar state is there (on Windows the bus is found only next to one). A test that
	// wants another writes its own.
	home, l := listenFakeCodexBus(t) // codex_desktop_unix_test.go, codex_desktop_windows_test.go
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	bus = &fakeCodexBus{owned: owned, turns: make(chan map[string]any, 1), stops: make(chan map[string]any, 1), asked: make(chan bool, 1),
		settings: make(chan map[string]any, 4)}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go bus.serve(conn)
		}
	}()
	return home, bus
}

func busWrite(conn net.Conn, v any) {
	b, _ := json.Marshal(v)
	head := make([]byte, 4)
	binary.LittleEndian.PutUint32(head, uint32(len(b)))
	conn.Write(append(head, b...))
}

func busRead(conn net.Conn) (map[string]any, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return nil, err
	}
	b := make([]byte, binary.LittleEndian.Uint32(head))
	if _, err := io.ReadFull(conn, b); err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

func (b *fakeCodexBus) serve(conn net.Conn) {
	defer conn.Close()
	for {
		m, err := busRead(conn)
		if err != nil {
			return
		}
		id, _ := m["requestId"].(string)
		method, _ := m["method"].(string)
		version, _ := m["version"].(float64)
		params, _ := m["params"].(map[string]any)
		ok := func(result any) {
			busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "success", "method": method, "handledByClientId": "window", "result": result})
		}
		fail := func() {
			busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "error", "error": "no-client-found"})
		}
		switch {
		case m["type"] == "client-discovery-response":
			select { // one is enough to tell; a later connection's must not hold the bus
			case b.asked <- true:
			default:
			}
		case method == "initialize":
			ok(map[string]any{"clientId": "persona"})
			busWrite(conn, map[string]any{"type": "client-discovery-request", "requestId": "q1", "request": map[string]any{"method": "ide-context"}})
		case method == "thread-owner-discovery" && version == 1 && (params["conversationId"] == b.owned || b.opened.Load() && params["conversationId"] == b.later):
			ok(map[string]any{"supportsUntrustedAppInput": true})
		case method == "thread-follower-start-turn" && version == 2 && m["targetClientId"] == "window" && (params["conversationId"] == b.owned || b.opened.Load() && params["conversationId"] == b.later):
			b.turns <- params
			ok(map[string]any{"result": map[string]any{"turn": map[string]any{"id": "turn-1", "status": "inProgress"}}})
		case method == "thread-follower-interrupt-turn" && version == 4 && m["targetClientId"] == "window" && params["conversationId"] == b.owned:
			b.stops <- params
			ok(map[string]any{"interruptedTurnId": "turn-1", "ok": true})
		case method == "thread-follower-update-thread-settings" && version == 2 && m["targetClientId"] == "window" && b.holds(params):
			b.settings <- params
			b.mu.Lock()
			refuse, applied := b.refuse, !b.notApplied
			ts, _ := params["threadSettings"].(map[string]any)
			if refuse == "" && applied && !b.unchanged {
				if mod, _ := ts["model"].(string); mod != "" {
					b.model = mod
				}
				if e, _ := ts["effort"].(string); e != "" {
					b.effort = &e
				}
			}
			b.mu.Unlock()
			if refuse != "" {
				busWrite(conn, map[string]any{"type": "response", "requestId": id, "resultType": "error", "error": refuse})
				continue
			}
			ok(map[string]any{"applied": applied})
		case method == "thread-follower-read-model-settings" && version == 1 && m["targetClientId"] == "window" && b.holds(params):
			b.mu.Lock()
			mod, e := cmp.Or(b.model, "gpt-x"), b.effort
			b.mu.Unlock()
			ok(map[string]any{"settings": map[string]any{"model": mod, "reasoningEffort": e, "modelProvider": "openai"}})
		default:
			fail()
		}
	}
}
