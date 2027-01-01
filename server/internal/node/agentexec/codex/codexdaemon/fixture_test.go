package codexdaemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

const remoteRaw = "11111111-2222-3333-4444-555555555555"

const remoteOther = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func connectRemoteFixture(t *testing.T, n *Registry, home, id string, threads ...string) (*codexdriver.Server, *Remote) {
	t.Helper()
	f := &codexdriver.Server{Home: home, Threads: threads}
	server := httptest.NewServer(http.HandlerFunc(f.Serve))
	t.Cleanup(server.Close)
	c := connectFixtureEndpoint(t, n, home, id, "ws"+strings.TrimPrefix(server.URL, "http"))
	return f, c
}

func connectFixtureEndpoint(t *testing.T, n *Registry, home, id, endpoint string) *Remote {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	spec := proto.CodexServer{ID: id, Home: canonicalCodexHome(home, n.home), Endpoint: endpoint}
	n.ensureRemote(ctx, spec)
	waitFor(t, "remote connected", func() bool {
		n.mu.Lock()
		c := n.remotes[id]
		n.mu.Unlock()
		if c == nil {
			return false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ready
	})
	n.mu.Lock()
	c := n.remotes[id]
	n.mu.Unlock()
	t.Cleanup(func() { cancel(); c.close(); c.refreshWG.Wait() })
	return c
}

func awaitCodexTaskSync(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Codex task sync did not finish")
	}
}

func threadOf(c *Remote, id string) Thread {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threads[id]
}

// queuedEntryFixture is one app-server queue entry as the fake Codex wire sends it.
func queuedEntryFixture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}}}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 5*time.Second, what, ok)
}

// syncBuffer is a log the test reads while the host writes it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The registry exercises the actual websocket handshake, reader, worker pools
// and close path. Only the JSON-RPC request multiplexer is local to these tests.
type testFactory struct{}
type testWire struct {
	mu       sync.Mutex
	next     int64
	pending  map[int64]chan agentexec.CodexMessage
	ended    <-chan struct{}
	write    func([]byte) error
	receiver *testReceiver
}
type testReceiver struct{ notify func(agentexec.CodexMessage) }

func (testFactory) Open(end <-chan struct{}, write func([]byte) error, notify func(agentexec.CodexMessage)) Wire {
	return &testWire{pending: map[int64]chan agentexec.CodexMessage{}, ended: end, write: write, receiver: &testReceiver{notify}}
}
func (c *testWire) Lost() {}
func (c *testWire) Send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.write(b)
}
func (c *testWire) Reply(id json.RawMessage, v any) error {
	return c.Send(map[string]any{"id": id, "result": v})
}
func (c *testWire) Receive(m agentexec.CodexMessage) {
	if m.Method != "" {
		c.receiver.notify(m)
		return
	}
	var id int64
	if json.Unmarshal(m.ID, &id) != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	c.mu.Unlock()
	if ch != nil {
		ch <- m
	}
}
func (c *testWire) Call(ctx context.Context, method string, params, out any) error {
	return c.CallWithID(ctx, method, params, out, nil)
}
func (c *testWire) CallWithID(ctx context.Context, method string, params, out any, onID func(int64)) error {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan agentexec.CodexMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	if onID != nil {
		onID(id)
	}
	if err := c.Send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return &testRPCError{Code: m.Error.Code, Message: m.Error.Message}
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ended:
		return io.EOF
	}
}

type sessionFacts struct{}

func (sessionFacts) OtherProduct(string) bool                                                   { return false }
func (sessionFacts) RuntimeThread(string) string                                                { return "" }
func (sessionFacts) Participants(string) (bool, bool)                                           { return false, false }
func (sessionFacts) RolloutPath(string, string) string                                          { return "" }
func (sessionFacts) ThreadID(string, string) string                                             { return "" }
func (sessionFacts) Invalidate(string)                                                          {}
func (sessionFacts) Selection(string) (string, string)                                          { return "", "" }
func (sessionFacts) Current(string, os.FileInfo) (string, string)                               { return "", "" }
func (sessionFacts) Delta(string, string, string)                                               {}
func (sessionFacts) Reload(string)                                                              {}
func (sessionFacts) Soon()                                                                      {}
func (sessionFacts) DropNative(string)                                                          {}
func (sessionFacts) Sample(string, SampleWire, string, string, func(), func() bool)             {}
func (sessionFacts) Note(context.Context, *Remote, string, string, string, string, int, string) {}
func (sessionFacts) Settle(*Remote, string, string)                                             {}
func (sessionFacts) Forget(*Remote, string)                                                     {}
func (sessionFacts) ObserveWire(string, string, string, []string)                               {}
func (sessionFacts) MachineID() string                                                          { return "box" }
func (sessionFacts) Blocked(string, string) bool                                                { return false }
func (sessionFacts) Enter(context.Context, proto.Interaction) func()                            { return func() {} }
func (sessionFacts) Origin(string) string                                                       { return "" }
func (sessionFacts) AfterPlan(string) string                                                    { return "" }
func (sessionFacts) AwaitLoaded(context.Context) error                                          { return nil }
func (sessionFacts) SwitchRefusal(string) error                                                 { return nil }
func (sessionFacts) Take(context.Context, string) (func(), error)                               { return func() {}, nil }
func (sessionFacts) Restrictions(ctx context.Context, _ string) (bool, bool) {
	_, a2a := ctx.Value(idleKey{}).(bool)
	return a2a, false
}
func (sessionFacts) Skills(context.Context, string, string) ([]assistantskills.Entry, error) {
	return nil, nil
}
func (sessionFacts) PrepareImages(text string, images []proto.Image) (string, []string, error) {
	paths := make([]string, len(images))
	for i := range paths {
		paths[i] = "attachment.png"
	}
	return text, paths, nil
}
func fixtureRegistry(r *Registry, home string) *Registry {
	r.Local(home, filepath.Join(home, ".persona"), "", "", "", true, log.New(io.Discard, "", 0))
	p := panes.SeededForTest(nil, map[string]host.Agent{}, nil)
	var settings modelpool.Settings
	var f sessionFacts
	r.Discovery(fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return nil, true }), f, &fixtureActivity{r: r}, f, f, f, r.index)
	r.Sessions(f, &p, settings.CodexLedger(&sync.Mutex{}), nil)
	r.Transcripts(nil, f, f, f)
	r.Messages(f, f, f, f, f)
	r.Execution(testFactory{}, nil, nil, f)
	r.Connect(nil, record.New(codexask.IsWaitID, codexask.IsWaitID), sessionexec.NewDirectory())
	return r
}
func remoteTestNode(t *testing.T) *Registry {
	t.Helper()
	t.Setenv("CODEX_HOME", "")
	r := fixtureRegistry(NewRegistry(), t.TempDir())
	r.Configure(proto.CodexConfig{})
	return r
}
func fixtureRows(r *Registry) []proto.Session {
	var rows []proto.Session
	for id, src := range r.Sources() {
		if _, _, err := r.Owner(id); err == nil {
			rows = append(rows, proto.Session{SessionID: id, SourceThreadID: src.thread})
		}
	}
	return rows
}
func waitWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(d)
	for !ok() {
		select {
		case <-ticker.C:
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type testRPCError nodeproto.CodexError

func (e *testRPCError) RPCCode() int  { return e.Code }
func (e *testRPCError) Error() string { return fmt.Sprintf("codex: %s (%d)", e.Message, e.Code) }
func (testFactory) Rejection(err error) (string, bool) {
	if e, ok := errors.AsType[*testRPCError](err); ok {
		return e.Message, true
	}
	return "", false
}

func (sessionFacts) RelayID(ctx context.Context) assistantwire.RelayOnceID { return "" }

func (sessionFacts) Command(cmd string) string          { return cmd }
func (sessionFacts) PlanID(session, item string) string { return session + ":" + item }

func (sessionFacts) WireQueued(string, string, string, string) {}
func (sessionFacts) WireQueue(ctx context.Context, session, thread string, call func(context.Context, string, any, any) error) ([]string, []string, string, int, error) {
	var reply struct {
		Data []struct{ Input []struct{ Text string } }
	}
	err := call(ctx, "thread/queue/list", map[string]string{"threadId": thread}, &reply)
	var texts []string
	for _, entry := range reply.Data {
		for _, in := range entry.Input {
			texts = append(texts, in.Text)
		}
	}
	return texts, nil, "", 0, err
}
