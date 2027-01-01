package ultracode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	sid  = "abcdef01-0000-4000-8000-000000000001"
	pane = "w1:p1"
)

// desk is a computer with one Claude Code session in a pane: the node's answers, its terminal and what went into it.
// The records, the line at the input and the switches are the real ones.
type desk struct {
	Switches
	book  *Book
	input *sessionexec.Directory
	slot  chan struct{} // held: another big transcript is being read
	path  string        // the session's transcript

	mu        sync.Mutex
	saved     []recordtest.Row
	seen      Evidence
	assistant bool
	guest     bool
	agent     host.Agent
	version   string
	screenful bool // the pane's host reads and types
	box       error
	screen    string
	unread    error
	typed     []string
	onType    func(d *desk, text string) (refused, err error) // called with mu free
	notified  int
	published int
	reads     int
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	d := &desk{book: &Book{}, input: sessionexec.NewDirectory(), slot: make(chan struct{}, 1), screenful: true, screen: "❯ ",
		path: filepath.Join(t.TempDir(), sid+".jsonl"), agent: host.Agent{Agent: "claude", PaneID: pane, AgentStatus: proto.StatusIdle}}
	if err := os.WriteFile(d.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	records := recordtest.New(nil)
	recordtest.OnSave(records, func(id string, v recordtest.Row) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if id != sid {
			t.Errorf("wrote a record of %s", id)
		}
		d.saved = append(d.saved, v)
	})
	d.use(records)
	return d
}

func (d *desk) use(records *record.Store) { d.Switches = New(d.book, records, d, d, d) }

func (d *desk) with(change func()) { d.mu.Lock(); defer d.mu.Unlock(); change() }

func (d *desk) IsAssistant(string) bool  { d.mu.Lock(); defer d.mu.Unlock(); return d.assistant }
func (d *desk) Evidence(string) Evidence { d.mu.Lock(); defer d.mu.Unlock(); return d.seen }
func (d *desk) DrivesScreen(string) bool { d.mu.Lock(); defer d.mu.Unlock(); return d.screenful }

func (d *desk) StartsIn(context.Context) (version string, onScreen bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.version, d.screenful
}

func (d *desk) Notify(asked bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if asked {
		d.notified++
	} else {
		d.published++
	}
}

func (d *desk) Agent(string) (host.Agent, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.agent, d.agent.Agent != ""
}

func (d *desk) IsGuest(ctx context.Context, _ string) (bool, error) {
	err := d.records.Loaded(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.guest, err
}

func (d *desk) InputTurn(ctx context.Context, id string) (func(), error) {
	return d.input.Begin(ctx, id, sessionexec.Admission{}, nil)
}

func (d *desk) Pane(context.Context, string) (string, error) { return pane, nil }

func (d *desk) CheckBox(context.Context, string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	return d.box
}

func (d *desk) ReadPane(context.Context, string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	return d.screen, d.unread
}

func (d *desk) Type(_ context.Context, _, text string) (refused, err error) {
	d.mu.Lock()
	d.typed = append(d.typed, text)
	onType := d.onType
	d.mu.Unlock()
	if onType == nil {
		return nil, nil
	}
	return onType(d, text)
}

func (d *desk) TakeBigRead() (done func()) {
	d.slot <- struct{}{}
	return func() { <-d.slot }
}

// commands is what was typed so far.
func (d *desk) commands() []string { d.mu.Lock(); defer d.mu.Unlock(); return slices.Clone(d.typed) }

// puts is what was written to the hub of the session so far.
func (d *desk) puts() []recordtest.Row {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.saved)
}

// look runs f on the session's state under the Book's lock.
func (d *desk) look(f func(u *state)) {
	d.book.mu.Lock()
	defer d.book.mu.Unlock()
	f(d.locked(sid))
}

// row is the session's row in one pass of the list, which starts a queued switch that is due.
func (d *desk) row() proto.Session {
	d.mu.Lock()
	status := d.agent.AgentStatus
	d.mu.Unlock()
	s := proto.Session{SessionID: sid, Agent: "claude", PaneID: pane, Status: status}
	d.Row(&s, d)
	return s
}

func (d *desk) request(on bool) error {
	_, err := d.Set(context.Background(), sid, new(on), false)
	return err
}

// answers shows verdict under each command typed.
func answers(verdict string) func(*desk, string) (error, error) {
	return func(d *desk, text string) (error, error) {
		d.with(func() { d.screen += "\n❯ " + text + "\n  ⎿ " + verdict + "\n" })
		return nil, nil
	}
}

// obeys answers as a Claude Code that takes the switch.
func obeys(d *desk, text string) (error, error) {
	if text == command(true) {
		return answers("Ultracode on (this session only): dynamic workflows on every task. Effort stays high.")(d, text)
	}
	return answers("Ultracode off. Effort stays high.")(d, text)
}

func refused(code string) error {
	return &rpc.Error{Code: code, Data: json.RawMessage(`{"delivered":"none"}`)}
}

func codeOf(err error) string {
	if re, ok := err.(*rpc.Error); ok {
		return re.Code
	}
	return ""
}

func deliveryOf(t *testing.T, err error) (code string, data map[string]any) {
	t.Helper()
	re, ok := err.(*rpc.Error)
	if !ok {
		t.Fatalf("not a coded error: %v", err)
	}
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatal(err)
	}
	return re.Code, data
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick, late := time.NewTicker(2*time.Millisecond), time.NewTimer(10*time.Second)
	defer tick.Stop()
	defer late.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-late.C:
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func screenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func show(u *state) string {
	return fmt.Sprintf("%+v pending %v note %q", u.Ultracode, u.pending != nil && *u.pending, u.note)
}
