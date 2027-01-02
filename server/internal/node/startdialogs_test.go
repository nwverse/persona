package node

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// autoModeOffer is a guess at Claude Code 2.1.330's first-run offer to make auto mode the default, with choices as
// given (each a whole row, cursor included): no real screen of it was captured, so the tests try several wordings.
func autoModeOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Make auto mode your default permission mode?\n\n" +
		" Auto mode lets Claude decide which actions are safe to run without asking.\n\n" +
		strings.Join(choices, "\n") + "\n\n" +
		" Enter to confirm · Esc to cancel\n"
}

// A start whose claude stops on a dialog the node does not know ends within seconds, not claudeReadyWait later: as
// agent_start_stalled, saying so, with the whole screen (every choice) in its text and data, and the tab kept.
func TestHerdrStartOnAnUnknownDialogReportsItsScreen(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	withStartWaits(n, time.Minute, time.Minute)
	n.readyPoll = 20 * time.Millisecond
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2"}}})
	f.setScreen("w1:p2", screenFixture(t, "claude-2.1.312-model-picker-162.txt"))
	began := time.Now()
	_, err := request(t, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "prompt": "hi"})
	if err == nil || !strings.Contains(err.Error(), "an unrecognized dialog blocks the start:") || runtimeextras.RPCCode(err) != proto.CodeAgentStartStalled {
		t.Fatalf("start: %v", err)
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("waited %s for an unknown dialog", d)
	}
	for _, want := range []string{"Select model", "1. Default (recommended)", "6. Fable 5.1 (disabled)", "Enter to set as default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if data := refusalData(t, err); !strings.Contains(data, "Select model") || !strings.Contains(data, "Esc to cancel") ||
		!strings.Contains(data, `"pane":"w1:p2"`) || !strings.Contains(data, `"kept_until":`) {
		t.Errorf("data %s", data)
	}
	if got := f.trace("pane.send_keys"); len(got) != 0 {
		t.Errorf("pressed keys on an unknown dialog: %v", got)
	}
	if got := f.trace("tab.close"); len(got) != 0 {
		t.Errorf("closed the tab: %v", got)
	}
}

// A start that meets the offer to make auto mode the default declines it ("No", down and enter) and goes on: the
// first message goes in once claude's input box shows. Before, it waited out claudeReadyWait on the offer.
func TestHerdrStartDeclinesTheAutoModeOffer(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.screenSteps("w1:p2", isKeys(), autoModeOffer(" ❯ 1. Yes, make auto mode my default", "   2. No, keep current mode"),
		screenFixture(t, "claude-2.1.312-empty-162.txt"))
	promptLands(t, f, home, cwd)
	if _, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1", "prompt": "fix the build"}); err != nil {
		t.Fatal(err)
	}
	n.firstWait.Wait()
	got := f.trace("pane.send_keys", "agent.prompt")
	if len(got) != 2 || got[0] != sendKeys("w1:p2", "down", "enter") ||
		got[1] != call("agent.prompt", map[string]any{"target": "w1:p2", "text": "fix the build"}) {
		t.Errorf("trace %v", got)
	}
}

func externalImportsOffer(choices ...string) string {
	return "──────────────────────────────────────────────────────────────\n" +
		" Allow external CLAUDE.md file imports?\n\n" +
		strings.Join(choices, "\n") + "\n\n Enter to confirm · Esc to cancel\n"
}

func TestHerdrStartExternalImports(t *testing.T) {
	const pane = "w1:p2"
	for _, tc := range []struct {
		name     string
		worktree bool
	}{
		{"plugin worktree", true},
		{"ordinary workspace", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSignedInClaudeProbe(t)
			n, f, home := herdrNode(t)
			withStartWaits(n, 5*time.Second, 5*time.Second)
			n.readyPoll = 20 * time.Millisecond
			cwd := mkdir(t, filepath.Join(home, "project"))
			offer := externalImportsOffer(" ❯ 1. Yes, allow external imports", "   2. No, continue without external imports")
			f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
			f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": pane, "tab_id": "w1:t2"}}})
			if tc.worktree {
				cwd = mkdir(t, filepath.Join(n.dir, program.DirName, "plugin", "worktree"))
				startHerdr(f, pane, proto.StatusIdle)
				f.screenSteps(pane, isKeys("down", "enter"), offer, screenFixture(t, "claude-2.1.312-empty-162.txt"))
			} else {
				startHerdr(f, pane, proto.StatusBlocked)
				f.setScreen(pane, offer)
			}

			_, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"})
			keys := f.trace("pane.send_keys")
			if tc.worktree {
				if err != nil {
					t.Fatalf("worktree did not reach ready: %v", err)
				}
				if !slices.Equal(keys, []string{sendKeys(pane, "down", "enter")}) {
					t.Errorf("worktree keys = %v", keys)
				}
				return
			}
			if err == nil || runtimeextras.RPCCode(err) != proto.CodeAgentStartStalled ||
				!strings.Contains(err.Error(), "an unrecognized dialog blocks the start:") ||
				!strings.Contains(err.Error(), "Allow external CLAUDE.md file imports?") {
				t.Fatalf("ordinary workspace start = %v", err)
			}
			if len(keys) != 0 || len(f.trace("tab.close")) != 0 {
				t.Errorf("ordinary workspace dialog was handled: keys %v, closes %v", keys, f.trace("tab.close"))
			}
		})
	}
}

func autoCompactNotice(options string) string {
	return "────────────────────────────────────────────────────────────────────────────────\n" +
		"  Autocompact now defaults to 400k tokens\n\n" +
		"  Auto will now compact near 400k tokens instead of 1M.\n" +
		"  You can change your model's compaction threshold at any time with\n" +
		"  /autocompact.\n\n" + options + "\n\n" +
		"  Enter to confirm · Esc to close\n"
}

const autoCompactNoticeOptions = "  ❯ Apply (all models)\n    Apply (Opus 5.5 only)\n    Keep 1M"

func TestHerdrStartKeepsAutoCompactSetting(t *testing.T) {
	useSignedInClaudeProbe(t)
	const pane = "w1:p2"
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), "{}")
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
	startHerdr(f, pane, proto.StatusIdle)
	f.screenSteps(pane, isKeys("down", "down", "enter"), autoCompactNotice(autoCompactNoticeOptions),
		screenFixture(t, "claude-2.1.312-empty-162.txt"))
	if _, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.trace("pane.send_keys"); !slices.Equal(got, []string{sendKeys(pane, "down", "down", "enter")}) {
		t.Fatalf("unexpected startup keys: %v", got)
	}
}

func TestHerdrStartStopsAnsweringPersistentAutoCompactOffer(t *testing.T) {
	useSignedInClaudeProbe(t)
	const pane = "w1:p2"
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), "{}")
	withStartWaits(n, 7*time.Second, 7*time.Second)
	n.readyPoll = 20 * time.Millisecond
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
	f.reply("pane.list", map[string]any{"panes": []any{map[string]any{"pane_id": pane, "tab_id": "w1:t2"}}})
	startHerdr(f, pane, proto.StatusIdle)
	f.setScreen(pane, autoCompactNotice(autoCompactNoticeOptions))
	_, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "workspace_id": "w1"})
	want := sendKeys(pane, "down", "down", "enter")
	if got := f.trace("pane.send_keys"); !slices.Equal(got, []string{want, want, want}) {
		t.Errorf("startup keys = %v, want three attempts to keep the threshold", got)
	}
	if err == nil || runtimeextras.RPCCode(err) != proto.CodeAgentStartStalled || !strings.Contains(err.Error(), "/autocompact") {
		t.Fatalf("start = %v, want a stalled /autocompact notice", err)
	}
	if data := refusalData(t, err); !strings.Contains(data, "Keep 1M") || !strings.Contains(data, `"kept_until":`) {
		t.Errorf("expected the kept pane and prompt screen: %s", data)
	}
	if got := f.trace("tab.close"); len(got) != 0 {
		t.Errorf("closed the tab: %v", got)
	}
}
