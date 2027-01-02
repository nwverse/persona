package node

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestOtherAgentStartTypesForThePaneShell(t *testing.T) {
	for shell, want := range map[string]string{
		"/bin/zsh":  "traex 'a b\nc'",
		"/bin/tcsh": "traex 'a b c'",
	} {
		t.Run(shell, func(t *testing.T) {
			withPaneShell(t, shell)
			n, f, home := herdrNode(t)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" {
					cancel()
				}
			})
			_, _ = n.startOtherAgent(ctx, n.hosts.Get(host.Herdr).(*herdrHost), home, traexAgent, traexAgent, "a\tb\nc", "", "w1", "", modelExecution{})
			if shell == "/bin/zsh" {
				want = inAgentEnv(n.dir, want, shellQuote)
			}
			wantCall := call("pane.send_input", map[string]any{"pane_id": "w1:p2", "keys": []string{"Enter"}, "text": want})
			if got := f.trace("pane.send_input"); len(got) != 1 || got[0] != wantCall {
				t.Errorf("typed %v, want %s", got, wantCall)
			}
			for _, c := range f.calls() {
				if c.Method == "pane.send_input" && (c.Typed != "") != (shell == "/bin/zsh") {
					t.Errorf("typed %q: a start file only for zsh", c.Typed)
				}
			}
		})
	}
}

// Orca reports no shell, so the login shell is the guess: one that sources a file gets the start file, which keeps the
// first message's line break as herdr's does (#5450); for csh, where a typed line break would run what follows it,
// the command is typed with the message on one line. The generic compatible-CLI path is exercised with omp; the retired
// TRAE-specific model/effort flags are covered by the flag removal rather than asserted here.
func TestOtherAgentStartFlattensForAGuessedShell(t *testing.T) {
	for shell, want := range map[string]string{
		"/bin/zsh":  "omp 'a\nb'",
		"/bin/tcsh": "omp 'a b'",
	} {
		t.Run(shell, func(t *testing.T) {
			withPaneShell(t, shell)
			n, _, o, _, home := orcaNode(t)
			projDir := filepath.Join(home, "my-project")
			mkdir(t, projDir)
			o.SetWorktrees(orcarttest.Worktree("repo1::"+projDir, projDir, "refs/heads/main"))
			starts := orcaTypedStarts(o)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // until the agent would show up
			defer cancel()
			_, _ = n.start(ctx, projDir, ompAgent, "a\nb", "", "", "", "", "", "", "", modelExecution{})
			ran := starts()
			for _, p := range o.Params("terminal.send") {
				if text, _ := p["text"].(string); strings.Contains(text, ompAgent+" ") {
					if strings.Contains(text, "\n") {
						t.Errorf("a line break typed: %q", text)
					}
					ran = append(ran, strings.TrimSuffix(text, "\r"))
				}
			}
			if len(ran) != 1 || !strings.HasSuffix(ran[0], " "+want) {
				t.Errorf("ran %q, want one command ending %q", ran, want)
			}
		})
	}
}

// Resuming a non-Claude terminal session outside its space keeps the kept record's folder inside that space (#12216).
func TestOtherAgentResumeKeepsRecordFolderInSpace(t *testing.T) {
	const run = "0a1b2c3d-7777-4f60-8a7b-9c0d1e2f3a44"
	n, f, home := herdrNode(t)
	charts := mkdir(t, filepath.Join(home, ".persona", "health", "charts"))
	elsewhere := mkdir(t, filepath.Join(home, "elsewhere"))
	recordtest.Put(n.state, run, recordtest.Row{Launcher: "codex-wrap", Cwd: charts, Model: "m1", ModelEffort: "high"})

	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.reply("session.snapshot", snapshot(nil, nil, []any{map[string]any{
		"agent":         "codex",
		"agent_status":  "idle",
		"pane_id":       "w1:p2",
		"tab_id":        "w1:t2",
		"workspace_id":  "w1",
		"cwd":           elsewhere,
		"agent_session": map[string]any{"kind": "id", "value": run},
	}}, nil))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := n.startOtherAgent(ctx, n.hosts.Get(host.Herdr).(*herdrHost), elsewhere, "codex-wrap", "codex", "", run, "w1", ""); err != nil {
		t.Fatalf("startOtherAgent resume: %v", err)
	}
	st, ok := recordtest.Get(n.state, run)
	if !ok {
		t.Fatal("missing session state after resume")
	}
	if st.Cwd != charts {
		t.Fatalf("record Cwd = %q, want %q (stay in health space)", st.Cwd, charts)
	}
}
