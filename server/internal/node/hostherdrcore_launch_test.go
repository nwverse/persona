//go:build !node_shard || node_host

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/startfile"
)

// Pure CoreHost layout/conflict/shell-run white-box tests live in
// agentexec/termhost/herdr/hostherdrcore_launch_test.go. This file keeps the
// Node-driven RPC and session-start integration tests.

// docOf is the fake's layout document as JSON-decoded maps.
func docOf(t *testing.T, hc *fakeHC) map[string]any {
	t.Helper()
	hc.mu.Lock()
	b, _ := json.Marshal(hc.doc)
	hc.mu.Unlock()
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func layoutSpaces(d map[string]any) []map[string]any {
	var out []map[string]any
	for _, s := range d["spaces"].([]any) {
		out = append(out, s.(map[string]any))
	}
	return out
}

func layoutTabs(space map[string]any) []map[string]any {
	var out []map[string]any
	for _, t := range space["tabs"].([]any) {
		out = append(out, t.(map[string]any))
	}
	return out
}

// A start on a Herdr App machine opens a shell the way the app does (kept, its terminal identity, the app's labels)
// as a new tab of the app's space for the directory, written into the layout document with everything else in it
// kept; the launcher goes into it through the start file. A start whose claude never comes up closes that terminal.
func TestHerdrCoreStartsInTheAppsSpace(t *testing.T) {
	n, _, hc, home := hcNode(t)
	n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake shell never runs claude
	proj := mkdir(t, filepath.Join(home, "proj"))
	hc.doc = appDoc(proj)
	hc.setTerminals(hcTerminal("t1", "", "", 50, "zsh", proj, "S1", "T1", "proj / 1"))
	const id = "0e000000-0000-4000-8000-000000002532"

	_, err := request(t, n, "session.start", map[string]any{"session_id": id, "cwd": proj, "prompt": "hi"})
	if err == nil {
		t.Fatal("started without a claude")
	}
	runs := hc.trace("terminal.run")
	if len(runs) != 1 {
		t.Fatalf("terminal.run %v (%v)", runs, err)
	}
	var run map[string]any
	_ = json.Unmarshal([]byte(strings.TrimPrefix(runs[0], "terminal.run ")), &run)
	labels, _ := run["labels"].(map[string]any)
	env, _ := run["env"].(map[string]any)
	if run["cwd"] != proj || run["keep"] != true || run["no_parent"] != true || run["argv"] != nil ||
		labels[herdrSpaceLabel] != "S1" || !strings.HasPrefix(str(labels[herdrTabLabel]), "tb") ||
		labels[herdrWhereLabel] != "proj / 2" || labels[herdrSeenLabel] != "0" ||
		env["TERM"] != "xterm-256color" || env["TERM_PROGRAM"] != "ghostty" {
		t.Errorf("terminal.run %s", runs[0])
	}

	d := docOf(t, hc)
	sp := layoutSpaces(d)
	if len(sp) != 1 || d["sidebar"] == nil {
		t.Fatalf("document %v", d)
	}
	tabs := layoutTabs(sp[0])
	if len(tabs) != 2 || tabs[0]["id"] != "T1" || tabs[1]["id"] != labels[herdrTabLabel] || tabs[1]["name"] != "agent-1" {
		t.Fatalf("tabs %v", tabs)
	}
	root := tabs[1]["root"].(map[string]any)
	block := root["children"].([]any)[0].(map[string]any)
	if root["id"] != tabs[1]["id"] || root["type"] != "row" || block["type"] != "block" ||
		!strings.HasPrefix(str(block["id"]), "p") || block["content"].(map[string]any)["terminal"] != "t101" {
		t.Errorf("new tab %v", tabs[1])
	}

	sends := hc.trace("terminal.send")
	if len(sends) != 1 || !strings.Contains(sends[0], `"terminal":"t101"`) || !strings.Contains(sends[0], `"text":". `) ||
		!strings.Contains(sends[0], startfile.StartScriptPrefix) {
		t.Errorf("terminal.send %v", sends)
	}
	if k := hc.trace("terminal.kill"); len(k) != 1 || !strings.Contains(k[0], "t101") {
		t.Errorf("failed start's terminal not closed: %v", k)
	}
}

// space.rename and a session's tab name write the app's layout document.
func TestHerdrCoreRename(t *testing.T) {
	n, _, hc, home := hcNode(t)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 4242, sidA)
	hc.doc = appDoc(hcCwd)
	hc.setTerminals(hcTerminal("t1", "claude-code", "idle", 4242, "claude", hcCwd, "S1", "T1", "hcproj / 1"))
	if m := byID(listSessions(t, n)); m[sidA].SlotID != "T1" {
		t.Fatalf("not listed: %v", m)
	}
	if _, err := request(t, n, "space.rename", map[string]any{"workspace_id": "S1", "name": "backend"}); err != nil {
		t.Fatal(err)
	}
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": sidA, "tab_name": "review"}); err != nil {
		t.Fatal(err)
	}
	sp := layoutSpaces(docOf(t, hc))
	if sp[0]["name"] != "backend" || layoutTabs(sp[0])[0]["name"] != "review" {
		t.Errorf("document %v", sp)
	}
}

func TestHerdrCoreSpaceFolderIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, folder, title, cwd string
		spaces                   int
	}{
		{"renamed", "/work/api", "Backend", "/work/api", 1},
		{"same basename", "/first/api", "api", "/second/api", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, hc, _ := hcNode(t)
			hc.doc = appDoc(tc.folder)
			layoutSpaces(hc.doc.(map[string]any))[0]["name"] = tc.title
			h := hcHost(hc)
			ctx := context.Background()
			ws, err := n.workspaceFor(ctx, h, tc.cwd)
			if err != nil {
				t.Fatal(err)
			}
			created, err := n.newTab(ctx, h, tc.cwd, ws, "agent", "")
			if err != nil {
				t.Fatal(err)
			}
			spaces := layoutSpaces(docOf(t, hc))
			if len(spaces) != tc.spaces {
				t.Fatalf("spaces %v", spaces)
			}
			for _, space := range spaces {
				if space["id"] == created.SpaceID && space["folder"] != tc.cwd {
					t.Errorf("started in %v for %s", space, tc.cwd)
				}
			}
		})
	}
}

func TestHerdrCoreStartUsesCoreShell(t *testing.T) {
	for _, tc := range []struct{ node, core string }{{"/bin/zsh", "/usr/bin/fish"}, {"/usr/bin/fish", "/bin/zsh"}} {
		t.Run(filepath.Base(tc.core), func(t *testing.T) {
			n, _, hc, home := hcNode(t)
			withPaneShell(t, tc.node)
			n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond
			proj := mkdir(t, filepath.Join(home, "project"))
			hc.doc = appDoc(proj)
			hc.handle("terminal.run", func(p map[string]any) any {
				term := hcTerminal("t101", "", "", 50, tc.core, proj, "", "", "")
				term["argv"], term["labels"] = []string{tc.core}, p["labels"]
				hc.setTerminals(term)
				return term
			})
			var line, script string
			hc.handle("terminal.send", func(p map[string]any) any {
				line = str(p["text"])
				files, _ := filepath.Glob(filepath.Join(n.dir, startfile.StartScriptPrefix+"*"))
				if len(files) == 1 {
					b, err := os.ReadFile(files[0])
					if err != nil {
						return hcFail{"unavailable"}
					}
					script = string(b)
				}
				return map[string]any{}
			})
			_, _ = request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": proj})
			prefix := ". "
			fish := filepath.Base(tc.core) == "fish"
			if fish {
				prefix = "source "
			}
			if !strings.HasPrefix(line, prefix) || script == "" || strings.Contains(script, "\nunset ") == fish {
				t.Errorf("core %s, node %s: line %q, script %q", tc.core, tc.node, line, script)
			}
		})
	}
}

func TestHerdrCoreShellForProbeAndAdoptedPane(t *testing.T) {
	for _, shell := range []string{"/bin/zsh", "/usr/bin/fish"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			hc := newFakeHC(t)
			hc.handle("terminal.run", func(map[string]any) any {
				term := hcTerminal("t1", "", "", 50, shell, "/work", "", "", "")
				term["argv"] = []string{shell}
				return term
			})
			created, err := hcHost(hc).CreateSpace(context.Background(), "/work", "work")
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if probe := (&Node{}).probeFor(ctx, startID, "claude", paneShells(ctx, created)); probe.PaneShell() != filepath.Base(shell) {
				t.Errorf("probe shell %q", probe.PaneShell())
			}
			ctx = withAdoptedPane(ctx, created, []string{"/bin/bash"})
			if shells := paneShells(ctx, created); len(shells) != 1 || shells[0] != "/bin/bash" {
				t.Errorf("adopted shell %v", shells)
			}
		})
	}
}
