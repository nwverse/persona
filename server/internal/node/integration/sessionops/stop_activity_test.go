package sessionops_test

import (
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/testhome"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The live host speaks the real snapshot, key and close protocol. The session
// directory, pane book, grants and stop record are shared by both actions.
type stopRun struct {
	*closingRun
	termflow.View
	termflow.StopDriver
	termflow.Ownership
	termflow.StopTarget
	termflow.StopSessions
	directory *sessionexec.Directory
	stops     termflow.Stops
	auto      reclaim.Automatic
	current   host.Agent
}
type currentSwitches struct{ switchflow.Sessions }

func (currentSwitches) Starting(string) bool { return false }

func runningPane(t *testing.T) (*stopRun, *terminal, string) {
	t.Helper()
	home := testhome.ShortTempDir(t)
	f := (&testNode{t: t, codexHome: filepath.Join(home, ".codex")}).listenTerminal()
	cwd := t.TempDir()
	f.configureClaude(sidA, proto.StatusIdle, cwd)
	n := &stopRun{closingRun: &closingRun{dir: home, sock: filepath.Join(home, "herdr.sock"), state: recordtest.New(nil)}, directory: sessionexec.NewDirectory()}
	n.engine = classic.NewHost(&herdr.Client{Socket: n.sock}, nil)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "cc", Cwd: cwd, Pane: pane})
	hosts := host.NewRegistry(n.engine)
	switches := switchflow.New(&switchflow.Book{}, nil, n.state, &n.panes, n.directory, currentSwitches{}, nil, nil, 0, t.Logf)
	local := reclaim.NewLocal(&n.Mutex, &reclaim.Book{}, &n.panes, n.state, &termhost.Streams{}, n, n, nil, "pane:")
	flow := reclaim.New(local, hosts, n.directory, switches, readonlyreport.NewPaneGrants(&n.readonlyReports), n, nil, nil, nil, n.dir, n.boot.node)
	n.auto = flow.Automatic(testGrace, false)
	input := termflow.NewInput(termflow.NewPaneIO(hosts, n), nil, n.directory, switches, nil, nil, 0)
	state := termflow.NewStopState(n, n, n, n.state, &n.panes, &n.readonlyReports, nil, false)
	n.stops = termflow.NewStops(input, state, flow, n, n, n, nil, nil, 3, 2*time.Second)
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.Agent(sidA); !ok {
		t.Fatal("the initial snapshot has no running agent")
	}
	return n, f, cwd
}

func (n *stopRun) RefreshHostInventory(ctx context.Context, _ bool, _ ...host.Host) error {
	l, err := n.engine.Snapshot(ctx)
	if err != nil {
		return err
	}
	n.current = host.Agent{}
	for _, a := range l.Agents {
		if a.SessionID() == sidA {
			n.current = a
		}
	}
	return nil
}
func (n *stopRun) Agent(id string) (host.Agent, bool) { return n.current, n.current.SessionID() == id }
func (n *stopRun) PaneHost(id string) (host.Host, host.PaneRef, error) {
	return n.engine, host.ParsePane(id), nil
}
func (*stopRun) StopAddress(id string) (bool, bool, bool)                        { return id == sidA, false, false }
func (*stopRun) ForeignTerminal(string) bool                                     { return false }
func (*stopRun) TerminalAssistant(string, bool) bool                             { return false }
func (*stopRun) SupportsRetire(kind string) bool                                 { return kind == "claude" }
func (*stopRun) PrepareQuit(context.Context, string, string, bool) (string, int) { return "", 0 }
func (*stopRun) ResolveStopRuntime(context.Context, string) error                { return nil }
func (*stopRun) ResolveStopID(id string, _ bool) (string, error)                 { return id, nil }
func (*stopRun) CheckCompanion(string, string, bool) error                       { return nil }
func (*stopRun) SaveStopCause(context.Context, string, proto.StopCause, ...func(int64, proto.StopCause)) error {
	return nil
}

func (n *stopRun) stop(ctx context.Context, auto, closePane bool, cause proto.StopCause) (bool, error) {
	cause, err := sessionexec.ResolveStop(cause, auto, closePane, auto)
	if err != nil {
		return false, err
	}
	if auto && closePane {
		_, closed, err := n.stops.CloseIdle(ctx, sidA, cause, n.auto)
		return closed, err
	}
	return n.stops.Stop(ctx, sidA, auto, cause, auto)
}

type arrived chan struct{}

func (a arrived) Wait(context.Context, string) error {
	if a != nil {
		close(a)
	}
	return nil
}

// The start wait runs after Arrive and before acquiring the write reservation.
func (n *stopRun) queueInput(ctx context.Context, done chan<- error) {
	entered := make(arrived)
	go func() {
		unlock, err := n.directory.InputTurn(ctx, sidA, entered, arrived(nil))
		if err == nil {
			unlock()
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
	}
}
func noTerminalClose(t *testing.T, f *terminal) {
	t.Helper()
	if len(f.typedMethods("tab.close")) != 0 || len(f.typedMethods("pane.close")) != 0 {
		t.Errorf("closed the agent's terminal: %q", f.got())
	}
}
func leavesOnQuit(f *terminal) {
	f.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_keys" && len(f.typedMethods(method)) == 2 {
			f.mu.Lock()
			f.agentLeft = true
			f.mu.Unlock()
		}
	})
}

func TestAutomaticStopDoesNotOvertakeInputDuringStop(t *testing.T) {
	for _, closeTerminal := range []bool{false, true} {
		t.Run(fmt.Sprint("close_terminal=", closeTerminal), func(t *testing.T) {
			testAutomaticStopDoesNotOvertakeInput(t, closeTerminal)
		})
	}
}

func testAutomaticStopDoesNotOvertakeInput(t *testing.T, closeTerminal bool) {
	n, f, _ := runningPane(t)
	tok := bindReadonlyReport(t, n.closingRun, pane, sidA)
	entered := make(chan struct{})
	var once sync.Once
	f.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "session.snapshot" {
			once.Do(func() { close(entered) })
		}
	})
	held := n.directory.Writes().Take(sidA)
	defer func() {
		if held != nil {
			held()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		_, err := n.stop(ctx, true, closeTerminal, proto.StopTaskCompleted)
		stopped <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("automatic stop did not refresh before its irreversible boundary")
	}
	input := make(chan error, 1)
	n.queueInput(ctx, input)
	if n.directory.Input().Idle(sidA, 0) {
		t.Fatal("the incoming message was not waiting behind the typing lock")
	}
	held()
	held = nil
	if err := <-input; err != nil {
		t.Fatal(err)
	}
	if code, _ := paneCheckRefusal(t, <-stopped); code != termflow.NotRetirable {
		t.Fatalf("automatic stop overtook the queued message: %s", code)
	}
	if calls := f.typedMethods("pane.send_keys"); len(calls) != 0 {
		t.Fatalf("incoming input was interrupted before the stop boundary: %v", calls)
	}
	if _, running := n.Agent(sidA); !running {
		t.Fatal("the Agent was stopped while input was queued")
	}
	if st, _ := recordtest.Get(n.state, sidA); st.StopCause.AllowsSupervisorResume() {
		t.Fatal("a refused stop granted automatic recovery")
	}
	if !n.readonlyReports.Get().Has(tok) {
		t.Fatal("a refused stop revoked its reporting grant")
	}
	noTerminalClose(t, f)
}

func TestAutomaticStopRechecksFreshRuntimeAndInputGrace(t *testing.T) {
	for _, change := range []string{"working", "recent input", "expired input", "explicit stop", "cancelled"} {
		t.Run(change, func(t *testing.T) {
			n, f, cwd := runningPane(t)
			tok := bindReadonlyReport(t, n.closingRun, pane, sidA)
			leavesOnQuit(f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			method := nodeproto.StopIfIdle
			if change == "working" {
				f.configureClaude(sidA, proto.StatusWorking, cwd)
			} else {
				unlock, err := n.directory.InputTurn(ctx, sidA, arrived(nil), arrived(nil))
				if err != nil {
					t.Fatal(err)
				}
				unlock()
				if change == "expired input" {
					// Advance the grace window in this fixture only.
					n.directory.Input().UseClock(func() time.Time { return time.Now().Add(termflow.StopInputIdle + time.Second) })
				} else if change == "explicit stop" {
					method = "session.stop"
				} else if change == "cancelled" {
					cancel()
				}
			}
			_, err := n.stop(ctx, method == nodeproto.StopIfIdle, false, proto.StopTaskCompleted)
			wantStop := change == "expired input" || change == "explicit stop"
			if wantStop {
				if err != nil || len(f.typedMethods("pane.send_keys")) != 2 {
					t.Fatalf("allowed stop: %v, keys=%v", err, f.typedMethods("pane.send_keys"))
				}
				wantCause := proto.StopTaskCompleted
				if change == "explicit stop" {
					wantCause = proto.StopUser
				}
				if st, _ := recordtest.Get(n.state, sidA); st.StopCause != wantCause {
					t.Fatalf("confirmed stop lost its provenance: %v, want %v", st.StopCause, wantCause)
				}
				if n.readonlyReports.Get().Has(tok) {
					t.Fatal("a confirmed stop kept its reporting grant")
				}
			} else {
				if err == nil || len(f.typedMethods("pane.send_keys")) != 0 {
					t.Fatalf("refused stop sent an interrupt: %v, keys=%v", err, f.typedMethods("pane.send_keys"))
				}
				if !n.readonlyReports.Get().Has(tok) {
					t.Fatal("a refused stop revoked its reporting grant")
				}
				if change == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled stop: %v", err)
				}
			}
			noTerminalClose(t, f)
		})
	}
}

func TestAutomaticRetirementRechecksRunningAgent(t *testing.T) {
	for _, tc := range []struct {
		closeTerminal bool
		afterKey      int32
		cause         proto.StopCause
	}{
		{true, 0, proto.StopTaskCompleted},
		{true, 1, proto.StopTaskCompleted},
		{true, 2, proto.StopTaskCompleted},
		{false, 1, proto.StopTaskCompleted},
		{true, 0, proto.StopIdle},
		{true, 1, proto.StopIdle},
	} {
		t.Run(fmt.Sprintf("%s/close_terminal=%t/input_after_key=%d", tc.cause, tc.closeTerminal, tc.afterKey), func(t *testing.T) {
			n, f, _ := runningPane(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var keys atomic.Int32
			input := make(chan error, 1)
			inspected := make(chan struct{})
			f.setBeforeAnswer(func(method string, _ json.RawMessage) {
				if method != "pane.send_keys" || keys.Add(1) != tc.afterKey {
					return
				}
				n.queueInput(ctx, input)
				if n.directory.Input().Idle(sidA, 0) {
					t.Error("input not queued after interrupt")
				}
				close(inspected)
			})
			out, err := n.stop(ctx, true, tc.closeTerminal, tc.cause)
			if tc.afterKey == 0 {
				if err != nil || !out || len(f.typedMethods("tab.close")) != 1 {
					t.Fatalf("idle Agent's terminal was not closed: %v, %v", out, err)
				}
				return
			}
			select {
			case <-inspected:
			case <-ctx.Done():
				t.Fatal("cleanup did not reach the interrupted-input boundary")
			}
			select {
			case inputErr := <-input:
				if inputErr != nil {
					t.Fatal(inputErr)
				}
			case <-ctx.Done():
				t.Fatal("queued input did not get its turn")
			}
			if err == nil || len(f.typedMethods("pane.send_keys")) != int(tc.afterKey) {
				t.Fatalf("cleanup passed renewed input: %v, %v", out, err)
			}
			if code, _ := paneCheckRefusal(t, err); code != termflow.NotRetirable {
				t.Fatalf("cleanup reported the wrong refusal: %s", code)
			}
			if !tc.closeTerminal {
				if _, running := n.Agent(sidA); !running {
					t.Fatal("the Agent was stopped with input pending")
				}
			}
			noTerminalClose(t, f)
			if st, _ := recordtest.Get(n.state, sidA); st.StopCause.AllowsSupervisorResume() {
				t.Fatal("a refused close granted automatic recovery")
			}
		})
	}
}
