package reclaim

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const testGrace = 10 * time.Minute

func TestFinishedHerdrTerminalHonorsManagerDecision(t *testing.T) {
	n, f, _ := keptAgent(t)
	reclaimManagerReplies(t, n, testGrace, true)
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace)          // the manager says no
	staysOpen(t, n, f, t0, testGrace+time.Minute) // it cannot be asked
	got := rounds(t, n, t0, testGrace+2*time.Minute)
	if !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("manager allowed reclaim but node closed %v", got[0])
	}
}

func reclaimManagerReplies(t *testing.T, n *fixture, grace time.Duration, includeError bool) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	n.peer = rpc.New("node", a)
	manager := rpc.New("manager", b)
	decisions := make(chan *bool, 3)
	allowed, denied := true, false
	decisions <- &denied
	if includeError {
		decisions <- nil
	}
	decisions <- &allowed
	manager.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		var q assistantwire.TerminalReclaimQuery
		if method != assistantwire.NodeTerminalReclaim || json.Unmarshal(raw, &q) != nil ||
			string(q.SessionID) != sidA || q.GraceOverride != n.override || q.GraceSeconds != int64(grace/time.Second) {
			return nil, errors.New("unexpected reclaim request")
		}
		select {
		case allowed := <-decisions:
			if allowed == nil {
				return nil, errors.New("manager could not check retention")
			}
			return assistantwire.TerminalReclaimReply{Allowed: *allowed}, nil
		default:
			return nil, errors.New("unexpected extra reclaim request")
		}
	}
	go n.peer.Serve(t.Context(), a)
	go manager.Serve(t.Context(), b)
}

// What comes to the terminal while its output is saved is seen by the last look before the close.
func TestFinishedHerdrTerminalLooksAgainAfterCapture(t *testing.T) {
	for name, comes := range map[string]func(n *fixture, f *fakeHerdr){
		"program in front": func(_ *fixture, f *fakeHerdr) {
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{
				"foreground_processes": []any{map[string]any{"pid": 1234, "name": "vim", "argv0": "vim"}},
			}})
		},
		"viewer of the pane":    func(n *fixture, _ *fakeHerdr) { n.terms.Set(panePrefix+"w1:p1", termhost.NewStream(func() {}, nil)) },
		"viewer of the session": func(n *fixture, _ *fakeHerdr) { n.terms.Set(sidA, termhost.NewStream(func() {}, nil)) },
		"Codex start":           func(n *fixture, _ *fakeHerdr) { markStarting(n, "w1:p1") },
	} {
		t.Run(name, func(t *testing.T) {
			n, f, _ := keptAgent(t)
			f.after(func(call herdrCall) {
				if call.Method == "pane.read" && call.Params["source"] == "recent" {
					comes(n, f)
				}
			})
			staysOpen(t, n, f, time.Now(), 0, testGrace)
			if !strings.Contains(strings.Join(f.trace("pane.read"), "\n"), `"source":"recent"`) {
				t.Fatal("the round ended before it saved the output")
			}
		})
	}
}

// markStarting is what a Codex start does to its pane until Codex shows there.
func markStarting(n *fixture, pane string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.panes.MarkStarting(pane)
}

func TestFinishedHerdrTerminalSavesTailBeforeClose(t *testing.T) {
	for failure, attempts := range map[string]int{"none": 1, "read": 2, "write": 2} {
		t.Run(failure, func(t *testing.T) {
			n, f, _ := keptAgent(t)
			dir, t0 := filepath.Join(n.dir, "finished-terminal-tails"), time.Now()
			f.setScreen("w1:p1", "terminal tail")
			f.after(func(c herdrCall) {
				if c.Method == "tab.close" || c.Method == "pane.close" {
					files, err := filepath.Glob(filepath.Join(dir, "*.txt"))
					if err != nil || len(files) != 1 {
						t.Errorf("expected one saved tail at close: %v, %v", files, err)
						return
					}
					if got, readErr := os.ReadFile(files[0]); readErr != nil || string(got) != "terminal tail" {
						t.Errorf("unexpected saved tail at close: %q, %v", got, readErr)
					}
				}
			})
			staysOpen(t, n, f, t0, 0)
			switch failure {
			case "read":
				f.handle("pane.read", func(p map[string]any) any {
					if p["source"] == "recent" {
						return herdrFail{Code: "internal", Message: "scrollback unavailable"}
					}
					return map[string]any{"read": map[string]any{"text": "terminal tail"}}
				})
				staysOpen(t, n, f, t0, testGrace)
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("unexpected storage after failed read: %v", err)
				}
				f.handle("pane.read", nil)
			case "write":
				if err := os.WriteFile(dir, nil, 0600); err != nil {
					t.Fatal(err)
				}
				staysOpen(t, n, f, t0, testGrace)
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
			got := rounds(t, n, t0, time.Duration(attempts)*testGrace)
			calls := f.trace("pane.read", "tab.close", "pane.close")
			if !slices.Equal(got[0], []string{"w1:p1"}) || len(f.trace("tab.close", "pane.close")) != 1 ||
				!strings.Contains(calls[len(calls)-1], ".close") || strings.Count(strings.Join(calls, "\n"), `"source":"recent"`) != attempts {
				t.Fatalf("expected recent tail read before close: %v, %v", got, calls)
			}
		})
	}
}

// What a finished terminal still shows is lost with its pane: while the tail cannot be saved, the pane stays.
func TestFinishedHerdrTerminalKeepsPaneWhenTailSaveFails(t *testing.T) {
	n, f, _ := keptAgent(t)
	n.dir = t.TempDir()
	f.setScreen("w1:p1", "terminal tail")
	inTheWay := filepath.Join(n.dir, "finished-terminal-tails")
	if err := os.WriteFile(inTheWay, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace)
	if !slices.ContainsFunc(f.trace("pane.read"), func(call string) bool { return strings.Contains(call, `"source":"recent"`) }) {
		t.Fatal("the round never came to saving the tail")
	}
	staysOpen(t, n, f, t0, testGrace+time.Minute)
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if got := rounds(t, n, t0, 2*testGrace); len(got[0]) != 1 {
		t.Fatalf("with the tail saved the round closed %q", got)
	}
}

// zshInFront answers pane.process_info with a login zsh alone in front.
func zshInFront(f *fakeHerdr) {
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
		map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}})
}

// rounds runs Round at t0 + each offset and returns what each closed.
func rounds(t *testing.T, n *fixture, t0 time.Time, offsets ...time.Duration) [][]string {
	t.Helper()
	var out [][]string
	for _, d := range offsets {
		out = append(out, n.Automatic(n.grace, n.override).Round(t.Context(), t0.Add(d)))
	}
	return out
}

// staysOpen fails when a round at t0 + one of offsets closes a terminal.
func staysOpen(t *testing.T, n *fixture, f *fakeHerdr, t0 time.Time, offsets ...time.Duration) {
	t.Helper()
	for i, got := range rounds(t, n, t0, offsets...) {
		if len(got) != 0 {
			t.Fatalf("the round at %s closed %q", offsets[i], got)
		}
	}
	closesNothing(t, f)
}

// A finished Agent's terminal (marked for its session, only a shell in front, nobody watching) is closed once it has
// sat unchanged for the grace period, not before; a shell the user opened beside it is never closed (#10111).
func TestFinishedTerminalClosesAfterGrace(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w1:p1", "w1:t1", "w1", cwd, sidA), shellPane("w1:p2", "w1:t2", "w1", cwd, "")}))
	f.setScreen("w1:p1", "done.\n% ")
	f.setScreen("w1:p2", "% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace-time.Second)
	got := rounds(t, n, t0, testGrace)
	if !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("after the grace period closed %q", got[0])
	}
	if tr := f.trace("tab.close", "pane.close"); len(tr) != 1 || !strings.Contains(tr[0], "w1:t1") && !strings.Contains(tr[0], "w1:p1") {
		t.Fatalf("closed %q", tr)
	}
	// Later rounds never close the user's shell.
	f.reset()
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p2", "w1:t2", "w1", cwd, "")}))
	zshInFront(f)
	staysOpen(t, n, f, t0, 2*testGrace, 5*testGrace)
}

// Codex starts mark their tab before the thread is known ("agent"): those are Persona's too.
func TestFinishedTerminalWithoutSessionIDCloses(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w2:p1", "w2:t1", "w2", cwd, "agent")}))
	t0 := time.Now()
	if got := rounds(t, n, t0, 0, testGrace); !slices.Equal(got[1], []string{"w2:p1"}) {
		t.Fatalf("closed %q", got)
	}
}

// Panes that are not a finished Agent's at rest are never closed, however long they stay: one with an Agent in it
// (working, idle or waiting for an answer), a marked one with another program in front, and one a client is watching.
func TestFinishedTerminalLeavesBusyPanes(t *testing.T) {
	agentThere := func(status string) func(*fixture, *fakeHerdr, string) {
		return func(_ *fixture, f *fakeHerdr, cwd string) {
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", cwd, "")},
				[]any{claudePane(sidA, "w1:p1", "w1:t1", "w1", cwd)}))
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(n *fixture, f *fakeHerdr, cwd string)
	}{
		{"working agent", agentThere(proto.StatusWorking)},
		{"waiting for an answer", agentThere(proto.StatusBlocked)},
		{"idle agent", agentThere(proto.StatusIdle)},
		{"program in front", func(n *fixture, f *fakeHerdr, cwd string) {
			f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
				map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}, map[string]any{"pid": 2, "name": "vim", "argv0": "vim"}}}})
		}},
		{"watched", func(n *fixture, f *fakeHerdr, cwd string) {
			n.terms.Set(panePrefix+"w1:p1", termhost.NewStream(func() {}, nil))
		}},
		{"watched by session", func(n *fixture, f *fakeHerdr, cwd string) {
			n.terms.Set(sidA, termhost.NewStream(func() {}, nil))
		}},
		{"kept for a retry", func(n *fixture, f *fakeHerdr, cwd string) {
			n.mu.Lock()
			n.keptPane = "w1:p1"
			n.mu.Unlock()
		}},
		{"bound to another session", func(n *fixture, f *fakeHerdr, cwd string) { n.panes.RestoreMissing(map[string]string{"w1:p1": sidB}) }},
		{"a Codex starting in it", func(n *fixture, f *fakeHerdr, cwd string) { markStarting(n, "w1:p1") }},
		{"a Codex starting in a worktree's first shell", func(n *fixture, f *fakeHerdr, cwd string) {
			f.reply("session.snapshot", snapshot(nil, nil, nil, []any{worktreeShell("w5:p1", "w5:t1", "w5", cwd)}))
			markStarting(n, "w5:p1")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd := keptAgent(t)
			tc.setup(n, f, cwd)
			staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
		})
	}
}

// New output on the screen starts the grace period again.
func TestFinishedTerminalScreenChangeRestartsClock(t *testing.T) {
	n, f, _ := keptAgent(t)
	f.setScreen("w1:p1", "% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0)
	f.setScreen("w1:p1", "% ls\nREADME.md\n% ")
	staysOpen(t, n, f, t0, testGrace, 2*testGrace-time.Second)
	if got := rounds(t, n, t0, 2*testGrace); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("closed %q", got)
	}
}

// A close that fails is tried again on a later round; nothing is lost meanwhile.
func TestFinishedTerminalCloseFailureRetries(t *testing.T) {
	n, f, _ := keptAgent(t)
	fail := herdrFail{Code: "internal_error", Message: "busy"}
	f.reply("tab.close", fail)
	f.reply("pane.close", fail)
	t0 := time.Now()
	if got := rounds(t, n, t0, 0, testGrace); len(got[1]) != 0 {
		t.Fatalf("reported a failed close as closed: %q", got)
	}
	f.handle("tab.close", func(map[string]any) any { return map[string]any{"type": "ok"} })
	f.handle("pane.close", func(map[string]any) any { return map[string]any{"type": "ok"} })
	if got := rounds(t, n, t0, testGrace+time.Minute); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("retry closed %q", got)
	}
}

// An engine that does not answer gets nothing closed, and its clocks are not advanced past what was seen.
func TestFinishedTerminalEngineDownClosesNothing(t *testing.T) {
	n, f, _ := keptAgent(t)
	t0 := time.Now()
	rounds(t, n, t0, 0)
	f.reply("session.snapshot", herdrFail{Code: "internal_error", Message: "down"})
	f.reply("session.list", herdrFail{Code: "internal_error", Message: "down"})
	f.reply("agent.list", herdrFail{Code: "internal_error", Message: "down"})
	staysOpen(t, n, f, t0, testGrace, 2*testGrace)
}

// With the grace period off the terminals stay, as before #10111.
func TestFinishedTerminalGraceOff(t *testing.T) {
	if g, err := TerminalGrace("off"); err != nil || g != 0 {
		t.Fatalf("grace = %s", g)
	}
	n, f, _ := keptAgent(t)
	n.grace, n.override = 0, true
	if got := n.Automatic(n.grace, n.override).Round(t.Context(), time.Now().Add(time.Hour)); len(got) != 0 {
		t.Fatal(got)
	}
	closesNothing(t, f)
}

// fakeOrca is an Orca-like host for the in-memory ownership: no metadata marks, no foreground names; whether a pane
// holds its shell at rest (restingShell) by pane, unknown (an error) for the others. An agent process (procs) is no
// answer either way: the grace close never asks it (#17039).
type fakeOrca struct {
	host.Host
	host.Launcher
	host.Organizer
	panes  []host.Agent
	procs  map[string][]int
	rest   map[string]bool
	closed []string
}

func (h *fakeOrca) Kind() string { return host.Orca }
func (h *fakeOrca) Snapshot(context.Context) (*host.Layout, error) {
	return &host.Layout{Panes: slices.Clone(h.panes)}, nil
}
func (h *fakeOrca) Agents(context.Context) ([]host.Agent, error) { return nil, nil }
func (h *fakeOrca) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "% ", nil
}
func (h *fakeOrca) PaneProcesses(_ context.Context, p host.PaneRef) ([]int, error) {
	return h.procs[p.String()], nil
}
func (h *fakeOrca) PaneShellAtRest(_ context.Context, p host.PaneRef) (bool, error) {
	rest, ok := h.rest[p.String()]
	if !ok {
		return false, errors.New("cannot tell")
	}
	return rest, nil
}
func (h *fakeOrca) Close(_ context.Context, p host.PaneRef, _, _ string) error {
	h.closed = append(h.closed, p.String())
	return nil
}

// On Orca, which keeps no marks, only the terminals the node itself opened for Agents are closed, and only when Orca
// proves the shell at rest in them: not one running something else (busy), not one Orca cannot read (quiet: no agent
// process, but a quiet dev server or an editor looks the same to the scan), and never an Orca terminal the user
// opened.
func TestFinishedOrcaTerminalUsesNodeRecord(t *testing.T) {
	n := newFixture(t)
	cwd := t.TempDir()
	agentPane, userPane, busyPane, quietPane := "orca:wt1:a", "orca:wt1:u", "orca:wt1:b", "orca:wt1:q"
	o := &fakeOrca{rest: map[string]bool{agentPane: true, userPane: true, busyPane: false}}
	for _, p := range []string{agentPane, userPane, busyPane, quietPane} {
		o.panes = append(o.panes, host.Agent{PaneID: p, TabID: p + "-tab", WorkspaceID: "wt1", Cwd: cwd})
	}
	n.hosts = host.NewRegistry(o)
	for _, p := range []string{agentPane, busyPane, quietPane} {
		n.Opened(o, host.ParsePane(p), sidA)
	}
	t0 := time.Now()
	got := rounds(t, n, t0, 0, testGrace, 3*testGrace)
	if !slices.Equal(got[1], []string{agentPane}) || len(got[2]) != 0 || !slices.Equal(o.closed, []string{agentPane}) {
		t.Fatalf("closed %q (host %q)", got, o.closed)
	}
	// A restarted node has no record: nothing is guessed.
	n.mu.Lock()
	n.book.agentTerms = nil
	n.mu.Unlock()
	o.rest = map[string]bool{busyPane: true, quietPane: true, userPane: true}
	if got := rounds(t, n, t0, 4*testGrace, 6*testGrace); len(got[0]) != 0 || len(got[1]) != 0 {
		t.Fatalf("closed an unrecorded terminal: %q", got)
	}
}

// herdr keeps the mark itself: the node records nothing for it (a pane id herdr reuses after a restart must not
// inherit the record).
func TestAgentTerminalOpenedSkipsMarkingHosts(t *testing.T) {
	n, _, _ := keptAgent(t)
	n.Opened(n.hosts.Get(host.Herdr).(host.Launcher), host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}, sidA)
	if len(n.book.agentTerms) != 0 {
		t.Fatalf("recorded %v", n.book.agentTerms)
	}
}

// claudePane is the pane entry of a Claude running in a pane Persona marked for its session.
func claudePane(session, pane, tab, ws, cwd string) map[string]any {
	p := shellPane(pane, tab, ws, cwd, session)
	p["agent"] = "claude"
	return p
}

// A Codex start marks its tab "agent" before the thread is known; once it is, the mark names the thread, as a Claude
// start's names its session (#10111). A mark naming another session is not overwritten.
func TestNamePersonaTabUpgradesAgentMark(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w2:p1", "w2:t1", "w2", cwd, "agent"), shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	f.reset()
	n.NameTab(t.Context(), "w2:p1", sidB)
	n.NameTab(t.Context(), "w1:p1", sidB)
	got := f.trace("pane.report_metadata")
	if len(got) != 1 || !strings.Contains(got[0], `"pane_id":"w2:p1"`) || !strings.Contains(got[0], sidB) {
		t.Fatalf("report_metadata %q", got)
	}
}

// worktreeShell is a herdr pane entry for the first shell of a worktree the assistant made for an Agent.
func worktreeShell(pane, tab, ws, cwd string) map[string]any {
	return map[string]any{"pane_id": pane, "tab_id": tab, "workspace_id": ws, "cwd": cwd,
		"tokens": map[string]any{WorktreeToken: "1"}}
}

// The first shell of an Agent's worktree closes with the Agent's finished terminal once the grace period is over, so
// the whole workspace goes (#10624).
func TestWorktreeShellClosesWithItsFinishedAgent(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		worktreeShell("w5:p1", "w5:t1", "w5", cwd), shellPane("w5:p2", "w5:t2", "w5", cwd, sidA)}))
	t0 := time.Now()
	got := rounds(t, n, t0, 0, testGrace-time.Second, testGrace)
	if len(got[0]) != 0 || len(got[1]) != 0 {
		t.Fatalf("closed within the grace period: %q", got)
	}
	slices.Sort(got[2])
	if !slices.Equal(got[2], []string{"w5:p1", "w5:p2"}) {
		t.Fatalf("after the grace period closed %q", got[2])
	}
}

// The worktree's first shell stays while anything else is in its workspace: a working, idle or waiting Agent, or a
// pane the user opened there. A worktree the user made (no mark) is never closed, even alone.
func TestWorktreeShellStaysWhileItsWorkspaceIsInUse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		panes func(cwd string) (agents, panes []any)
		want  []string // what the round after the grace period closes
	}{
		{"working agent", func(cwd string) ([]any, []any) {
			return []any{claudeAgent(sidA, proto.StatusWorking, "w5:p2", "w5:t2", "w5", cwd, "")},
				[]any{worktreeShell("w5:p1", "w5:t1", "w5", cwd), claudePane(sidA, "w5:p2", "w5:t2", "w5", cwd)}
		}, nil},
		{"waiting agent", func(cwd string) ([]any, []any) {
			return []any{claudeAgent(sidA, proto.StatusBlocked, "w5:p2", "w5:t2", "w5", cwd, "")},
				[]any{worktreeShell("w5:p1", "w5:t1", "w5", cwd), claudePane(sidA, "w5:p2", "w5:t2", "w5", cwd)}
		}, nil},
		{"user's pane beside it", func(cwd string) ([]any, []any) {
			return nil, []any{worktreeShell("w5:p1", "w5:t1", "w5", cwd), shellPane("w5:p2", "w5:t2", "w5", cwd, sidA),
				shellPane("w5:p3", "w5:t3", "w5", cwd, "")}
		}, []string{"w5:p2"}},
		{"user's own worktree", func(cwd string) ([]any, []any) {
			return nil, []any{shellPane("w6:p1", "w6:t1", "w6", cwd, "")}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd := keptAgent(t)
			agents, panes := tc.panes(cwd)
			f.reply("session.snapshot", snapshot(nil, nil, agents, panes))
			got := rounds(t, n, time.Now(), 0, testGrace, 3*testGrace)
			if len(got[0]) != 0 || !slices.Equal(got[1], tc.want) || len(got[2]) != 0 {
				t.Fatalf("closed %q, want %q after the grace period", got, tc.want)
			}
		})
	}
}

// The resting-state classifier: a pane gone or finished is busy (its clock dropped), an engine error is unknown.
func TestFinishedAtRestStates(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "% ")
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	cs := n.finishedPanes(time.Time{}, "w1:p1", nil, nil)
	if len(cs) != 1 {
		t.Fatalf("finished panes %v", cs)
	}
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restAtRest {
		t.Fatalf("at rest = %v", st)
	}
	f.reply("pane.process_info", herdrFail{Code: "pane_not_found", Message: "pane not found"})
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restBusy {
		t.Fatalf("gone pane = %v", st)
	}
	f.reply("pane.process_info", herdrFail{Code: "internal", Message: "boom"})
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restUnknown {
		t.Fatalf("engine error = %v", st)
	}
	zshInFront(f)
	f.handle("pane.read", func(map[string]any) any { return herdrFail{Code: "internal", Message: "boom"} })
	if _, st := n.finishedAtRest(t.Context(), cs[0]); st != restUnknown {
		t.Fatalf("unreadable screen = %v", st)
	}
}

// One failed engine read in the middle of the grace period neither closes the terminal nor restarts its clock.
func TestFinishedTerminalTransientErrorKeepsClock(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, sidA)}))
	f.setScreen("w1:p1", "done.\n% ")
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0)
	f.reply("pane.process_info", herdrFail{Code: "internal", Message: "engine busy"})
	staysOpen(t, n, f, t0, testGrace/2, testGrace)
	zshInFront(f)
	if got := rounds(t, n, t0, testGrace+time.Second); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("the failed reads restarted the grace period: closed %q", got[0])
	}
}

// A pane whose persona_tab report failed when Persona opened it is still reclaimed through the node's own mark for
// that herdr server; a mark from an earlier herdr server (a restart can reuse pane ids) is dropped, never trusted.
func TestFinishedTerminalHerdrTabMarkFallback(t *testing.T) {
	t.Run("same server", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
		f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "not now"})
		f.setScreen("w1:p1", "% ")
		hh := n.hosts.Get(host.Herdr).(*classic.Host)
		n.mu.Lock()
		n.book.herdrTabMarks = map[string]herdrTabMark{"w1:p1": {server: hh.Client().ServerID(), id: sidA}}
		n.mu.Unlock()
		if got := rounds(t, n, time.Now(), 0, testGrace); !slices.Equal(got[1], []string{"w1:p1"}) {
			t.Fatalf("closed %q", got)
		}
		n.mu.Lock()
		_, left := n.book.herdrTabMarks["w1:p1"]
		n.mu.Unlock()
		if left {
			t.Error("the mark outlived the pane it was for")
		}
	})
	t.Run("earlier server", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
		f.setScreen("w1:p1", "% ")
		n.mu.Lock()
		n.panes = &panes.PaneBook{}
		n.book.herdrTabMarks = map[string]herdrTabMark{"w1:p1": {server: "1", id: sidA}}
		n.mu.Unlock()
		staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
		n.mu.Lock()
		_, left := n.book.herdrTabMarks["w1:p1"]
		n.mu.Unlock()
		if left {
			t.Error("kept a mark from an earlier herdr server")
		}
	})
}

// A user's own shell with no persona_tab mark and no node mark is never closed (no false ownership).
func TestFinishedTerminalUnmarkedShellStays(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
	f.setScreen("w1:p1", "% ")
	n.mu.Lock()
	n.panes = &panes.PaneBook{}
	n.mu.Unlock()
	staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
}

func TestFinishedClockSnapshot(t *testing.T) {
	since := time.Now().Add(-time.Hour)
	old := Book{finishedSince: map[string]finishedClock{"w1:p1": {since: since, screen: [32]byte{1}}}}
	carry := old.Snapshot()
	delete(old.finishedSince, "w1:p1")
	next := Book{finishedSince: map[string]finishedClock{"w1:p9": {since: time.Now()}}}
	next.Adopt(carry)
	if c := next.finishedSince["w1:p1"]; !c.since.Equal(since) || c.screen != [32]byte{1} || time.Since(c.since) < 30*time.Minute {
		t.Fatalf("grace clock reset or not carried: %+v", next.finishedSince)
	}
	if _, ok := next.finishedSince["w1:p9"]; !ok {
		t.Fatal("dropped the new connection's own clock")
	}
}

func TestExplicitGraceAlsoGovernsTheManagerQuery(t *testing.T) {
	n, f, _ := keptAgent(t)
	n.override = true
	reclaimManagerReplies(t, n, testGrace, false)
	now := time.Now()
	// The manager denies the first request. An early query at the manager's
	// default minimum would consume that denial and close the pane too soon.
	staysOpen(t, n, f, now, 0, time.Minute, testGrace)
	if got := rounds(t, n, now, testGrace+time.Minute); !slices.Equal(got[0], []string{"w1:p1"}) {
		t.Fatalf("manager did not see the explicit grace: %v", got)
	}
}

// AfterExit closing the workspace's only tab must fall back to workspace.close when herdr refuses
// pane.close as the last tab, while non-last-tab failures keep the workspace untouched.
func TestAfterExitLastTabReapsWorkspace(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w9:p1", "w9:t1", "w9", cwd, sidA)}))
	f.reply("pane.close", herdrFail{Code: "tab_close_failed", Message: "cannot close the last tab in a workspace"})
	f.reply("workspace.close", map[string]any{"type": "ok"})
	st, _ := n.state.Get(sidA)
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	closed, err := n.AfterExit(t.Context(), sidA, st, nil)
	if err != nil || !closed {
		t.Fatalf("AfterExit last tab = (%v, %v), want (true, nil)", closed, err)
	}
	if got := f.trace("workspace.close"); len(got) != 1 || !strings.Contains(got[0], `"workspace_id":"w9"`) {
		t.Fatalf("workspace.close trace = %v", got)
	}
}

// A transient pane.report_metadata failure when marking an agent worktree's first shell must not
// permanently strand that shell and its workspace; the same herdr server reconciles and reclaims it,
// while a restarted herdr server drops the fallback mark so reused pane IDs are never misclaimed.
func TestWorktreeShellFallbackMarkReconcilesOnSameServerOnly(t *testing.T) {
	t.Run("same server", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		h := n.hosts.Get(host.Herdr)
		f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "busy"})
		created := &host.Created{SpaceID: "w5", SlotID: "w5:t1", Pane: host.PaneRef{Kind: host.Herdr, ID: "w5:p1"}}
		n.MarkWorktreeShell(WithAgentWorktree(t.Context(), true), h, created)

		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
			shellPane("w5:p1", "w5:t1", "w5", cwd, ""),
			shellPane("w5:p2", "w5:t2", "w5", cwd, sidA),
		}))
		f.setScreen("w5:p1", "% ")
		f.setScreen("w5:p2", "% ")
		t0 := time.Now()
		got := rounds(t, n, t0, 0, testGrace)
		slices.Sort(got[1])
		if !slices.Equal(got[1], []string{"w5:p1", "w5:p2"}) {
			t.Fatalf("same-server worktree fallback closed %v, want [w5:p1 w5:p2]", got[1])
		}
	})
	t.Run("restarted server drops fallback", func(t *testing.T) {
		n, f, cwd := keptAgent(t)
		h := n.hosts.Get(host.Herdr)
		f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "busy"})
		created := &host.Created{SpaceID: "w5", SlotID: "w5:t1", Pane: host.PaneRef{Kind: host.Herdr, ID: "w5:p1"}}
		n.MarkWorktreeShell(WithAgentWorktree(t.Context(), true), h, created)
		// Simulate herdr restart by advancing the socket mtime so ServerID changes.
		later := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(f.sock, later, later); err != nil {
			t.Fatal(err)
		}
		f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
			shellPane("w5:p1", "w5:t1", "w5", cwd, ""),
		}))
		f.setScreen("w5:p1", "% ")
		staysOpen(t, n, f, time.Now(), 0, testGrace, 3*testGrace)
	})
}

func TestAfterExitNonLastTabErrorDoesNotCloseWorkspace(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w9:p1", "w9:t1", "w9", cwd, sidA)}))
	f.reply("pane.close", herdrFail{Code: "tab_close_failed", Message: "tab is busy"})
	f.reply("workspace.close", map[string]any{"type": "ok"})
	st, _ := n.state.Get(sidA)
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if closed, err := n.AfterExit(t.Context(), sidA, st, nil); err == nil || closed {
		t.Fatalf("AfterExit non-last-tab failure = (%v, %v), want (false, error)", closed, err)
	}
	if got := f.trace("workspace.close"); len(got) != 0 {
		t.Fatalf("must not close workspace on non-last-tab failure: %v", got)
	}
}

func TestSamePaneDirWindowsCaseAndSlashes(t *testing.T) {
	if !samePaneDirForOS(`C:\Users\Dev\Repo`, `c:/users/dev/repo/`, true) {
		t.Fatal("Windows samePaneDirForOS should match differing drive/path case and slash spellings")
	}
	if samePaneDirForOS(`C:\Users\Dev\Repo`, `C:\Users\Dev\Other`, true) {
		t.Fatal("Windows samePaneDirForOS matched distinct directories")
	}
	if samePaneDirForOS(`/tmp/Repo`, `/tmp/repo`, false) {
		t.Fatal("Unix samePaneDirForOS should stay case-sensitive for non-existent paths")
	}
}

func TestAllShellsWindowsPromptShells(t *testing.T) {
	if !allShellsForOS([]string{`C:\Program Files\PowerShell\7\pwsh.exe`, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`}, true) {
		t.Fatal("allShellsForOS(windows=true) should accept pwsh.exe and powershell.exe")
	}
	if allShellsForOS([]string{`C:\Windows\System32\cmd.exe`}, true) {
		t.Fatal("allShellsForOS(windows=true) must keep cmd.exe out of prompt shells")
	}
	if allShellsForOS([]string{"codex.exe"}, true) {
		t.Fatal("allShellsForOS(windows=true) must reject non-shell programs")
	}
}

func TestCloseWorktreeShellsUsesSameServerFallbackOnly(t *testing.T) {
	n, f, cwd := keptAgent(t)
	h := n.hosts.Get(host.Herdr)
	launch := h.(host.Launcher)
	f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "busy"})
	created := &host.Created{SpaceID: "w5", SlotID: "w5:t1", Pane: host.PaneRef{Kind: host.Herdr, ID: "w5:p1"}}
	n.MarkWorktreeShell(WithAgentWorktree(t.Context(), true), h, created)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w5:p1", "w5:t1", "w5", cwd, ""),
		shellPane("w5:p2", "w5:t2", "w5", cwd, sidA),
	}))
	if err := n.RefreshHostInventory(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	f.reset()
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": "w5:p1", "tab_id": "w5:t1"}}})
	n.CloseWorktreeShells(t.Context(), launch, "w5", "w5:p2")
	if got := f.trace("tab.close"); len(got) != 1 || !strings.Contains(got[0], `"tab_id":"w5:t1"`) {
		t.Fatalf("CloseWorktreeShells did not close fallback-marked shell: %v", got)
	}
}

func TestFinishedTerminalLastTabReapsWorkspaceAndLeavesUserShell(t *testing.T) {
	n, f, cwd := keptAgent(t)
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{
		shellPane("w9:p1", "w9:t1", "w9", cwd, sidA),
		shellPane("w10:p1", "w10:t1", "w10", cwd, ""),
	}))
	f.setScreen("w9:p1", "done.\n% ")
	f.setScreen("w10:p1", "% ")
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": "w9:p1", "tab_id": "w9:t1"}}})
	f.reply("tab.close", herdrFail{Code: "tab_close_failed", Message: "cannot close the last tab in a workspace"})
	f.reply("workspace.close", map[string]any{"type": "ok"})
	t0 := time.Now()
	staysOpen(t, n, f, t0, 0, testGrace-time.Second)
	got := rounds(t, n, t0, testGrace)
	if !slices.Equal(got[0], []string{"w9:p1"}) {
		t.Fatalf("closed %v, want [w9:p1]", got[0])
	}
	if ws := f.trace("workspace.close"); len(ws) != 1 || !strings.Contains(ws[0], `"workspace_id":"w9"`) {
		t.Fatalf("expected workspace.close for w9, got %v", ws)
	}
	// User's unmarked workspace w10 stays open forever.
	f.reset()
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w10:p1", "w10:t1", "w10", cwd, "")}))
	zshInFront(f)
	staysOpen(t, n, f, t0, 2*testGrace, 5*testGrace)
}

func TestWorktreeMarksSnapshotAdopt(t *testing.T) {
	old := Book{herdrWorktreeMarks: map[string]string{"w5:p1": "srv1", "w5:p2": "srv1"}}
	carry := old.Snapshot()
	delete(old.herdrWorktreeMarks, "w5:p1")
	next := Book{herdrWorktreeMarks: map[string]string{"w5:p2": "srv2", "w6:p1": "srv2"}}
	next.Adopt(carry)
	if got := next.herdrWorktreeMarks["w5:p1"]; got != "srv1" {
		t.Fatalf("adopted w5:p1 = %q, want srv1", got)
	}
	if got := next.herdrWorktreeMarks["w5:p2"]; got != "srv2" {
		t.Fatalf("Adopt overwrote newer w5:p2 mark: got %q, want srv2", got)
	}
	if got := next.herdrWorktreeMarks["w6:p1"]; got != "srv2" {
		t.Fatalf("Adopt dropped new connection mark w6:p1: got %q, want srv2", got)
	}
}

func TestFinishedTerminalPrunesStaleWorktreeMarks(t *testing.T) {
	n, f, cwd := keptAgent(t)
	hh := n.hosts.Get(host.Herdr).(*classic.Host)
	f.reply("pane.report_metadata", herdrFail{Code: "internal", Message: "busy"})
	n.mu.Lock()
	n.book.RememberWorktree("w5:p1", hh.Client().ServerID())
	n.mu.Unlock()
	// Fresh snapshot no longer lists w5:p1, so Round must prune its pending worktree mark.
	f.reply("session.snapshot", snapshot(nil, nil, nil, []any{shellPane("w1:p1", "w1:t1", "w1", cwd, "")}))
	rounds(t, n, time.Now(), 0)
	n.mu.Lock()
	_, left := n.book.herdrWorktreeMarks["w5:p1"]
	n.mu.Unlock()
	if left {
		t.Fatal("stale herdrWorktreeMarks entry survived after pane disappeared from fresh layout")
	}
}
