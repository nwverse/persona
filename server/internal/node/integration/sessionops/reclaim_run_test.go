package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
)

const testGrace = 10 * time.Minute

const (
	sidA = "0d000000-0000-4000-8000-00000000000a"
	sidB = "0d000000-0000-4000-8000-00000000000b"
)

// A real pane book, report grants and record store share the close. Simulate
// the last discovery lookup so the replacement arrives after both reads of
// the missing pane and before the store commits its conditional detach.
type closingRun struct {
	sync.Mutex
	panes           panes.PaneBook
	state           *record.Store
	readonlyReports readonlyreport.Holder
	boot            struct{ node, host time.Time }
	peer            *rpc.Peer
	engine          *classic.Host
	sock, dir       string
	afterGone       func()
	reads           atomic.Int32
}

func keptAgent(t *testing.T) (*closingRun, string) {
	t.Helper()
	home := testhome.ShortTempDir(t)
	f := (&testNode{t: t, codexHome: filepath.Join(home, ".codex")}).listenTerminal()
	cwd := t.TempDir()
	f.configureClaude(sidA, proto.StatusIdle, cwd)
	f.mu.Lock()
	f.finishedWithNeighbor = true
	f.agentLeft = true
	f.mu.Unlock()
	n := &closingRun{dir: home, sock: filepath.Join(home, "herdr.sock"), state: recordtest.New(nil)}
	n.engine = classic.NewHost(&herdr.Client{Socket: n.sock}, nil)
	f.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "tab.close" || method == "pane.close" {
			f.markGone()
		}
		if method == "session.snapshot" {
			f.mu.Lock()
			if f.gone {
				n.reads.Add(1)
			}
			f.mu.Unlock()
		}
	})
	return n, cwd
}

func (n *closingRun) RefreshHostInventory(ctx context.Context, _ bool, _ ...host.Host) error {
	l, err := n.engine.Snapshot(ctx)
	if err != nil {
		return err
	}
	return n.panes.AcceptLayout(n.panes.View().Epoch(), host.Herdr, 0, panes.NewLayout(nil, nil, l.Panes, l.PaneIndex, time.Now()))
}
func (n *closingRun) RefreshPaneStrict(ctx context.Context, _ string) error {
	return n.RefreshHostInventory(ctx, true, n.engine)
}
func (n *closingRun) RestartBoundaryForPane(pane string) time.Time {
	return record.RestartBoundary(n.boot.node, n.boot.host, n.engine.ServerStartedAtCached(pane))
}
func (n *closingRun) StartingSession(string) bool {
	if n.reads.Load() == 2 && n.afterGone != nil {
		n.afterGone()
	}
	return false
}
func (*closingRun) Kept(string) bool     { return false }
func (*closingRun) Starting(string) bool { return false }

func rounds(t *testing.T, n *closingRun, now time.Time, offsets ...time.Duration) [][]string {
	t.Helper()
	local := reclaim.NewLocal(&n.Mutex, &reclaim.Book{}, &n.panes, n.state, &termhost.Streams{}, n, n, nil, "pane:")
	flow := reclaim.New(local, host.NewRegistry(n.engine), sessionexec.NewDirectory(), nil, readonlyreport.NewPaneGrants(&n.readonlyReports), n, nil, nil, n.peer, n.dir, n.boot.node)
	auto := flow.Automatic(testGrace, false)
	var closed [][]string
	for _, d := range offsets {
		closed = append(closed, auto.Round(t.Context(), now.Add(d)))
	}
	return closed
}

func bindReadonlyReport(t *testing.T, n *closingRun, pane, id string) string {
	t.Helper()
	grants := readonlyreport.NewPaneGrants(&n.readonlyReports)
	n.panes.Bind(grants, pane, id)
	tok, err := n.readonlyReports.Make().Issue("")
	if err != nil {
		t.Fatal(err)
	}
	n.panes.BindGrant(grants, tok, pane, id, 0)
	return tok
}

func boundTo(n *closingRun, pane string) string { return n.panes.View().Session(pane) }

type listedGrants struct{ panes.GrantStore }

func (listedGrants) Sweep(panes.View) {}

// After the close the pane can go to another session, or the session can start in another pane. The finishing step then
// leaves the binding, the grant and the record alone. Each case comes at the last lookup before that step.
func TestFinishedHerdrTerminalKeepsWhatCameAfterClose(t *testing.T) {
	for _, tc := range []struct {
		name                string
		came                func(t *testing.T, n *closingRun, grant string) string // returns the grant to look at
		pane, owner, record string
	}{
		{"nothing", func(_ *testing.T, _ *closingRun, grant string) string { return grant }, "w1:p1", "", ""},
		{"another session in the pane", func(t *testing.T, n *closingRun, _ string) string {
			return bindReadonlyReport(t, n, "w1:p1", sidB)
		}, "w1:p1", sidB, "w1:p1"},
		{"the session bound to another pane", func(t *testing.T, n *closingRun, _ string) string {
			n.state.RecordBinding(sidA, "w1:p2", func(record func(time.Time)) string {
				prev := n.panes.Bind(readonlyreport.NewPaneGrants(&n.readonlyReports), "w1:p2", sidA)
				record(time.Now())
				return prev
			})
			return bindReadonlyReport(t, n, "w1:p2", sidA)
		}, "w1:p2", sidA, "w1:p2"},
		{"the session listed in another pane, not bound yet", func(t *testing.T, n *closingRun, _ string) string {
			v := n.panes.View()
			rows := map[string]host.Agent{sidA: {PaneID: "w1:p2", Agent: "claude"}}
			n.panes.CommitScan(listedGrants{readonlyreport.NewPaneGrants(&n.readonlyReports)}, panes.NewScanPlan(v, v.Epoch(), 0, rows, nil, panes.AgyScan{}))
			return bindReadonlyReport(t, n, "w1:p1", sidA)
		}, "w1:p1", sidA, "w1:p1"},
		{"the same run confirmed again during the close", func(t *testing.T, n *closingRun, _ string) string {
			n.state.ConfirmPaneRun(sidA, "w1:p1", n.boot.node)
			return bindReadonlyReport(t, n, "w1:p1", sidA)
		}, "w1:p1", sidA, "w1:p1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, cwd := keptAgent(t)
			n.boot.node = time.Now().Add(-time.Hour)
			recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: n.boot.node.Add(-time.Hour)})
			n.state.ConfirmPaneRun(sidA, "w1:p1", n.boot.node)
			grant := bindReadonlyReport(t, n, "w1:p1", sidA)
			var once sync.Once
			n.afterGone = func() { once.Do(func() { grant = tc.came(t, n, grant) }) }
			if got := rounds(t, n, time.Now(), 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
				t.Fatal("the terminal was not closed")
			}
			once.Do(func() { t.Fatal("nothing looked for the session after the close") })
			st, _ := recordtest.Get(n.state, sidA)
			if boundTo(n, tc.pane) != tc.owner || n.readonlyReports.Make().Has(grant) != (tc.owner != "") ||
				st.Pane != tc.record || st.ReclaimedHerdr != (tc.record == "") {
				t.Fatalf("%s is bound to %q, grant kept: %v, record in %q, reclaimed: %v", tc.pane, boundTo(n, tc.pane),
					n.readonlyReports.Make().Has(grant), st.Pane, st.ReclaimedHerdr)
			}
		})
	}
}

func TestFinishedHerdrTerminalRunningDuringReclaimQueryKeepsPane(t *testing.T) {
	n, cwd := keptAgent(t)
	n.boot.node = time.Now().Add(-time.Hour)
	recordtest.Put(n.state, sidA, recordtest.Row{
		Pane: "w1:p1", Launcher: "claude", Cwd: cwd,
		StartedAt: n.boot.node.Add(-time.Hour), RanAt: n.boot.node.Add(-2 * time.Hour).Unix(),
	})
	n.state.ConfirmPaneRun(sidA, "w1:p1", n.boot.node)
	var writes []recordtest.Row
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		if id == sidA {
			writes = append(writes, v)
		}
	})

	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	n.peer = rpc.New("node", a)
	manager := rpc.New("manager", b)
	manager.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != assistantwire.NodeTerminalReclaim {
			return nil, errors.New("unexpected request")
		}
		// A retried start cache observes the run while the manager query is in flight.
		n.state.ObserveRunning(sidA, time.Now())
		return assistantwire.TerminalReclaimReply{Allowed: true}, nil
	}
	go n.peer.Serve(t.Context(), a)
	go manager.Serve(t.Context(), b)

	var grant string
	var once sync.Once
	n.afterGone = func() { once.Do(func() { grant = bindReadonlyReport(t, n, "w1:p1", sidA) }) }
	if got := rounds(t, n, time.Now(), 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
		t.Fatal("the terminal was not closed")
	}

	st, _ := recordtest.Get(n.state, sidA)
	if st.Pane != "w1:p1" || st.ReclaimedHerdr {
		t.Fatalf("a run observed during the query was reclaimed: %+v", st)
	}
	if boundTo(n, "w1:p1") != sidA || !n.readonlyReports.Make().Has(grant) {
		t.Fatalf("binding or grant lost: bound %q, grant kept %v", boundTo(n, "w1:p1"), n.readonlyReports.Make().Has(grant))
	}
	for _, v := range writes {
		if v.Pane == "" {
			t.Fatalf("a detach write was persisted after the run changed: %+v", v)
		}
	}
}

// After its terminal is closed, the user's Resume brings the Agent back with its conversation in a new tab, which
// starts marked as an Agent's terminal.
func TestResumeAfterFinishedTerminalClosedOpensNewTab(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     proto.StopCause
		hotReload bool
	}{
		{"finished", proto.StopUnknown, false},
		{"idle", proto.StopIdle, false},
		{"finished-after-hot-restart", proto.StopUnknown, true},
		{"idle-after-hot-restart", proto.StopIdle, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, cwd := keptAgent(t)
			now := time.Now().UTC()
			if tc.hotReload {
				hostBoot := now.Add(-6 * time.Hour)
				n.boot.host = hostBoot
				n.boot.node = now.Add(-5 * time.Minute)
				if err := os.Chtimes(n.sock, hostBoot, hostBoot); err != nil {
					t.Fatal(err)
				}
				st := recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: hostBoot.Add(time.Hour)}
				if tc.cause != proto.StopUnknown {
					st.StopCause = tc.cause
					st.StopCauseAt = n.boot.node.Add(-time.Minute).UnixNano()
				}
				recordtest.Put(n.state, sidA, st)
			} else {
				n.boot.node = now.Add(-time.Hour)
				recordtest.Put(n.state, sidA, recordtest.Row{Pane: "w1:p1", Launcher: "claude", Cwd: cwd, StartedAt: n.boot.node.Add(-time.Hour)})
				n.state.ConfirmPaneRun(sidA, "w1:p1", n.boot.node)
				n.state.Stopped(sidA, tc.cause)
			}
			before, _ := recordtest.Get(n.state, sidA)
			token := bindReadonlyReport(t, n, "w1:p1", sidA)
			if got := rounds(t, n, now, 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
				t.Fatalf("closed %q", got)
			}
			if st, _ := recordtest.Get(n.state, sidA); boundTo(n, "w1:p1") != "" || n.readonlyReports.Make().Has(token) || st.Pane != "" || !st.ReclaimedHerdr || st.StopCause != tc.cause || st.StopCauseAt != before.StopCauseAt {
				t.Fatalf("lost stop revision or retained a reclaimed pane: %+v", st)
			}
			st, _ := recordtest.Get(n.state, sidA)
			checkFreshTab(t, cwd, recordtest.Saved(sidA, st))
		})
	}
}

// Give the manager's saved record to the real start path. A shell alone
// cannot prove a resume. Check both the creation request and what was typed.
func checkFreshTab(t *testing.T, cwd string, saved record.Saved) {
	t.Helper()
	n := startNodeWith(t, nil, map[string]any{sidA: saved})
	n.mu.Lock()
	n.heard = n.saveStatePut
	n.mu.Unlock()
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	writeClaudeTranscript(t, filepath.Dir(n.codexHome), cwd, sidA, claudeUserLine(cwd, "old turn"))
	h := n.listenTerminal()
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"), claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(sidA, proto.StatusIdle, cwd)
		}
	})
	n.configure()
	result := n.call("session.start", map[string]any{"resume_session_id": sidA})
	h.mu.Lock()
	created := slices.Clone(h.created)
	h.mu.Unlock()
	if len(created) == 0 {
		t.Fatalf("no new tab: %v, %v", h.got(), result)
	}
	_, body, _ := strings.Cut(created[0], " ")
	var params struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(body), &params); err != nil || params.Env["PERSONA_AGENT"] != "1" {
		t.Errorf("the new tab's shell has no PERSONA_AGENT: %v", created[0])
	}
	var typed string
	for _, call := range h.got() {
		if raw, ok := strings.CutPrefix(call, "pane.send_input "); ok {
			var input struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(raw), &input); err != nil {
				t.Fatal(err)
			}
			typed += input.Text
		}
	}
	if script := h.startScript(); script != "" {
		typed += script
	}
	if !strings.Contains(typed, "--resume "+sidA) || !strings.Contains(typed, "PERSONA_AGENT=1 ") {
		t.Errorf("typed %q", typed)
	}
}
