package node

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// homeTestSpaces are the workspaces of a computer with an Agent's project (w1) and docs (w2); with home, also the home
// space w3 with one plain shell tab (w3:t1, pane w3:p1).
func homeTestSpaces(cwd string, home bool) map[string]any {
	spaces := []any{map[string]any{"workspace_id": "w1", "label": "proj", "number": 1, "cwd": cwd},
		map[string]any{"workspace_id": "w2", "label": "docs", "number": 2}}
	tabs := []any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "agent-1", "number": 1}}
	agent := claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", cwd, "fix it")
	panes := []any{agent}
	if home {
		spaces = append(spaces, map[string]any{"workspace_id": "w3", "label": "~", "number": 3})
		tabs = append(tabs, map[string]any{"tab_id": "w3:t1", "workspace_id": "w3", "label": "shell", "number": 1})
		panes = append(panes, shellPane("w3:p1", "w3:t1", "w3", "", ""))
	}
	return snapshot(spaces, tabs, []any{agent}, panes)
}

// homeTestHerdr answers the snapshot with the home space only once workspace.create made it (made counts the creates).
func homeTestHerdr(f *fakeHerdr, cwd string) (made func() int) {
	var mu sync.Mutex
	n := 0
	f.handle("session.snapshot", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		return homeTestSpaces(cwd, n > 0)
	})
	f.handle("workspace.create", func(map[string]any) any {
		mu.Lock()
		defer mu.Unlock()
		n++
		return map[string]any{"workspace": map[string]any{"workspace_id": "w3"}, "tab": map[string]any{"tab_id": "w3:t1"},
			"root_pane": map[string]any{"pane_id": "w3:p1"}}
	})
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// The first call makes the home space: one workspace in the home folder labelled "~", not focused, its first tab named
// shell and answered; its panes get no persona_tab mark. The listing then marks that workspace home and says the
// classic herdr host keeps it. The next call with reuse opens nothing; without reuse a new shell tab opens there.
func TestHomeShellMakesTheSpaceOnFirstUse(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	made := homeTestHerdr(f, cwd)
	realHome, _ := filepath.EvalSymlinks(home)

	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil {
		t.Fatal(err)
	}
	if res["pane"] != "w3:p1" || res["terminal"] != "pane:w3:p1" || res["tab_id"] != "w3:t1" {
		t.Errorf("result = %v", res)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create", "tab.rename", "pane.report_metadata"), []string{
		call("workspace.create", map[string]any{"cwd": realHome, "label": "~", "focus": false}),
		call("tab.rename", map[string]any{"tab_id": "w3:t1", "label": "shell"}),
	})
	if _, err := n.terminalPane(context.Background(), "pane:w3:p1"); err != nil {
		t.Errorf("the new pane is not addressable: %v", err)
	}

	list, err := n.listPanes(context.Background())
	if err != nil || len(list.Hosts) != 1 {
		t.Fatalf("list: %+v, %v", list.Hosts, err)
	}
	roles := map[proto.PaneWorkspaceID]proto.PaneSpaceRole{}
	for _, s := range list.Hosts[0].Workspaces {
		roles[s.ID] = s.Role
	}
	if roles["w3"] != proto.PaneSpaceRoleHome || roles["w1"] != "" || roles["w2"] != "" {
		t.Errorf("roles = %v", roles)
	}
	if a := list.Hosts[0].Abilities; a == nil || !a.HomeSpace {
		t.Errorf("abilities = %+v, want home_space", a)
	}
	for _, p := range list.Hosts[0].Panes {
		if p.Pane == "w3:p1" && (p.Agent != "" || p.SessionID != "" || p.AgentSession != "") {
			t.Errorf("the home shell is not plain: %+v", p)
		}
	}

	f.reset()
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["pane"] != "w3:p1" || res["tab_id"] != "w3:t1" {
		t.Fatalf("reuse = %v, %v", res, err)
	}
	if got := f.trace("workspace.create", "tab.create", "tab.rename"); len(got) != 0 || made() != 1 {
		t.Fatalf("a reuse opened something: %v (%d spaces made)", got, made())
	}

	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w3:t2"}, "root_pane": map[string]any{"pane_id": "w3:p2"}})
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": false})
	if err != nil || res["pane"] != "w3:p2" || res["terminal"] != "pane:w3:p2" || res["tab_id"] != "w3:t2" {
		t.Fatalf("new = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realHome, "label": "shell-2", "focus": false}),
	})
}

// Reuse takes the home space's highest-numbered tab whose every pane is a plain shell (no agent, no agent session, not
// a stopped agent's terminal), its first pane; with none, a new shell tab. Another workspace's shells never count.
func TestHomeShellReusesTheNewestPlainShell(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	snap := func(withPlain bool) map[string]any {
		tabs := []any{
			map[string]any{"tab_id": "w5:t2", "workspace_id": "w5", "label": "agent-1", "number": 2},
			map[string]any{"tab_id": "w5:t4", "workspace_id": "w5", "label": "shell-3", "number": 4},
			map[string]any{"tab_id": "w5:t5", "workspace_id": "w5", "label": "split", "number": 5},
			map[string]any{"tab_id": "w1:t9", "workspace_id": "w1", "label": "shell", "number": 9},
		}
		agent := claudeAgent(sidA, proto.StatusIdle, "w5:p2", "w5:t2", "w5", home, "an agent")
		panes := []any{agent,
			shellPane("w5:p4", "w5:t4", "w5", home, sidB), // a stopped agent's terminal
			shellPane("w5:p5", "w5:t5", "w5", home, ""), claudeAgent(sidA, proto.StatusIdle, "w5:p6", "w5:t5", "w5", home, "split"),
			shellPane("w1:p9", "w1:t9", "w1", home, ""), // a plain shell elsewhere
		}
		if withPlain {
			tabs = append(tabs, map[string]any{"tab_id": "w5:t1", "workspace_id": "w5", "label": "shell", "number": 1},
				map[string]any{"tab_id": "w5:t3", "workspace_id": "w5", "label": "shell-2", "number": 3})
			panes = append(panes, shellPane("w5:p1", "w5:t1", "w5", home, ""),
				shellPane("w5:p8", "w5:t3", "w5", home, ""), shellPane("w5:p7", "w5:t3", "w5", home, ""))
		}
		return snapshot([]any{map[string]any{"workspace_id": "w5", "label": "~", "number": 1},
			map[string]any{"workspace_id": "w1", "label": "proj", "number": 2}}, tabs, []any{agent}, panes)
	}
	f.reply("session.snapshot", snap(true))
	listSessions(t, n)
	f.reset()
	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["tab_id"] != "w5:t3" || res["pane"] != "w5:p7" {
		t.Fatalf("reuse = %v, %v; want tab w5:t3, its first pane w5:p7", res, err)
	}
	if got := f.trace("workspace.create", "tab.create"); len(got) != 0 {
		t.Fatalf("reuse opened %v", got)
	}

	// Only an Agent's tab, a stopped Agent's terminal and a tab shared with an Agent: a new shell tab.
	f.reply("session.snapshot", snap(false))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w5:t6"}, "root_pane": map[string]any{"pane_id": "w5:p10"}})
	f.reset()
	res, err = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true})
	if err != nil || res["pane"] != "w5:p10" {
		t.Fatalf("reuse without a plain shell = %v, %v", res, err)
	}
	realHome, _ := filepath.EvalSymlinks(home)
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w5", "cwd": realHome, "label": "shell", "focus": false}),
	})
}

// A new tab in a folder: the folder asked for, checked as panes.new checks it (the read guard, a folder); a refused one
// opens nothing and asks herdr nothing. On a computer without the space yet, the space is still made in the home folder
// and the folder's shell opens beside its first tab.
func TestHomeShellOpensANewTabInTheFolderAsked(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	realProj, _ := filepath.EvalSymlinks(cwd)
	realHome, _ := filepath.EvalSymlinks(home)
	homeTestHerdr(f, cwd)
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w3:t2"}, "root_pane": map[string]any{"pane_id": "w3:p2"}})

	res, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": "~/proj"})
	if err != nil || res["pane"] != "w3:p2" || res["tab_id"] != "w3:t2" {
		t.Fatalf("result = %v, %v", res, err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("workspace.create", map[string]any{"cwd": realHome, "label": "~", "focus": false}),
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realProj, "label": "shell-2", "focus": false}),
	})

	f.reset()
	if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": cwd}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace("workspace.create", "tab.create"), []string{
		call("tab.create", map[string]any{"workspace_id": "w3", "cwd": realProj, "label": "shell-2", "focus": false}),
	})

	mkdir(t, filepath.Join(home, ".ssh"))
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.reset()
	for _, bad := range []string{"~/.ssh", "~/proj/a.txt", "~/proj/nope"} {
		if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"cwd": bad, "reuse": true}); err == nil {
			t.Errorf("opened a shell in %s", bad)
		}
	}
	if got := f.trace(); len(got) != 0 {
		t.Errorf("herdr was asked for a refused folder: %v", got)
	}
}

// Two calls at once still make one space: each looks at herdr afresh, one at a time.
func TestHomeShellCallsAtOnceMakeOneSpace(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t, true)
	made := homeTestHerdr(f, mkdir(t, filepath.Join(home, "proj")))
	var wg sync.WaitGroup
	results := make([]map[string]any, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true}) })
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i]["pane"] != "w3:p1" {
			t.Errorf("call %d = %v, %v", i, results[i], errs[i])
		}
	}
	if made() != 1 {
		t.Fatalf("%d home spaces made, want 1", made())
	}
}

// herdr that does not answer is engine_missing, with nothing made; a computer whose engine has no classic herdr host
// (Herdr App's herdr-core, Orca) is refused home_space_unavailable without a call to any engine, and lists no ability.
func TestHomeShellRefusals(t *testing.T) {
	streamingHerdr()
	n, f, _ := herdrNode(t)
	f.reply("session.snapshot", herdrFail{Code: "internal", Message: "down"})
	if _, err := request(t, n, nodeproto.MethodPanesHome, map[string]any{"reuse": true}); !isRefusal(err, engineMissing) {
		t.Fatalf("err %v, want engine_missing", err)
	}
	if got := f.trace("workspace.create", "tab.create"); len(got) != 0 {
		t.Fatalf("made %v without herdr", got)
	}

	hn, hf, hc, home := hcNode(t)
	hc.setTerminals(hcTerminal("t1", "", "", 0, "", home, "~", "shell", ""))
	if _, err := request(t, hn, nodeproto.MethodPanesHome, map[string]any{"reuse": true}); !isCode(err, homeSpaceUnavailable) {
		t.Fatalf("herdr-core: err %v, want %s", err, homeSpaceUnavailable)
	}
	if got := hf.trace(); len(got) != 0 {
		t.Fatalf("classic herdr was asked: %v", got)
	}
	if got := hc.trace(); len(got) != 0 {
		t.Fatalf("herdr-core was changed: %v", got)
	}
	list, err := hn.listPanes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range list.Hosts {
		if h.Abilities != nil && h.Abilities.HomeSpace {
			t.Errorf("%s keeps a home space", h.Kind)
		}
		for _, s := range h.Workspaces {
			if s.Role != "" {
				t.Errorf("%s: workspace %+v has a role", h.Kind, s)
			}
		}
	}

	on, _, _, oh := orcaPlainNode(t)
	if on.paneAbilities(oh).HomeSpace || keepsHomeSpace(oh) {
		t.Error("Orca keeps a home space")
	}
	if _, err := request(t, on, nodeproto.MethodPanesHome, map[string]any{}); !isCode(err, homeSpaceUnavailable) {
		t.Fatalf("Orca: err %v, want %s", err, homeSpaceUnavailable)
	}
}

// isCode says whether err is an rpc error with code.
func isCode(err error, code string) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == code
}

// Only a workspace of the own classic herdr server labelled exactly "~" is the home space, the lowest id of several;
// a named session's (its id qualified) and herdr-core's never are.
func TestHomeSpaceIsTheOwnServersTildeWorkspace(t *testing.T) {
	spaces := []host.Space{{ID: "@work:w1", Label: "~"}, {ID: "w7", Label: "~"}, {ID: "w4", Label: "~"},
		{ID: "w2", Label: "~/"}, {ID: "w3", Label: "home"}, {ID: "w1", Label: " ~"}}
	if got := homeSpaceAmong(&herdrHost{}, spaces); got != "w4" {
		t.Errorf("home space = %q, want w4", got)
	}
	if homeSpaceCandidate(&herdrHost{}, host.Space{ID: "@work:w1", Label: "~"}) {
		t.Error("a named session's workspace was taken for the home space")
	}
	if got := homeSpaceAmong(&herdrCoreHost{}, spaces); got != "" {
		t.Errorf("herdr-core home space = %q", got)
	}
}

// An Agent's start never lands in the home space, not even from a folder named "~": workspaceFor never picks it, and the
// workspace a start (newTab's createStartSpaceWithDir) or Open Terminal Here (newShellSpace) then makes for that folder
// is labelled "<parent>/~", never "~" (ordinarySpaceLabel), so it never becomes a home space candidate: the listing's
// role stays on the home space, and the next start in that folder finds the new workspace again. Open Terminal Here
// with no workspace (firstLaunchSpace) never picks the home space either.
func TestAutomaticPlacementLeavesTheHomeSpaceOut(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	ctx := context.Background()
	proj := mkdir(t, filepath.Join(home, "proj"))
	tilde := mkdir(t, filepath.Join(home, "~"))
	realTilde, _ := filepath.EvalSymlinks(tilde)
	made := filepath.Join(filepath.Base(filepath.Dir(realTilde)), "~") // what the folder's new workspace is called
	created := func() []string {
		var labels []string
		for _, c := range f.calls() {
			if c.Method == "workspace.create" {
				labels = append(labels, str(c.Params["label"]))
			}
		}
		return labels
	}
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "~"},
		map[string]any{"workspace_id": "w2", "label": "proj"}}})
	launch := n.hosts.Get(host.Herdr).(host.Launcher)
	for cwd, want := range map[string]string{tilde: "", proj: "w2"} {
		if ws, err := n.workspaceFor(ctx, launch, cwd); err != nil || ws != want {
			t.Errorf("workspaceFor(%s) = %q, %v; want %q", cwd, ws, err, want)
		}
	}
	f.reset()
	if _, err := createStartSpaceWithDir(ctx, launch, n.dir, tilde, filepath.Base(tilde)); err != nil {
		t.Fatal(err)
	}
	if got := created(); !slices.Equal(got, []string{made}) {
		t.Errorf("a start in the ~ folder made workspaces %q, want %q", got, made)
	}

	f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "~", "number": 1}}, nil, nil, nil))
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatal(err)
	}
	if ws := n.firstLaunchSpace(host.Herdr); ws != "" {
		t.Errorf("firstLaunchSpace = %q with only the home space", ws)
	}
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w2"},
		"tab": map[string]any{"tab_id": "w2:t1"}, "root_pane": map[string]any{"pane_id": "w2:p1"}})
	f.reset()
	if res, err := request(t, n, "panes.new", map[string]any{"kind": host.Herdr, "cwd": tilde}); err != nil || res["pane"] != "w2:p1" {
		t.Fatalf("Open Terminal Here in the ~ folder = %v, %v", res, err)
	}
	if got := created(); !slices.Equal(got, []string{made}) {
		t.Errorf("Open Terminal Here in the ~ folder made workspaces %q, want %q", got, made)
	}

	f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "~", "number": 1},
		map[string]any{"workspace_id": "w2", "label": made, "number": 2, "cwd": realTilde}}, nil, nil, nil))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "~"},
		map[string]any{"workspace_id": "w2", "label": made}}})
	if err := n.refreshHosts(ctx); err != nil {
		t.Fatal(err)
	}
	if ws := n.firstLaunchSpace(host.Herdr); ws != "w2" {
		t.Errorf("firstLaunchSpace = %q, want w2", ws)
	}
	if ws, err := n.workspaceFor(ctx, launch, tilde); err != nil || ws != "w2" {
		t.Errorf("the next start in the ~ folder: workspaceFor = %q, %v; want its own w2", ws, err)
	}
	list, err := n.listPanes(ctx)
	if err != nil || len(list.Hosts) != 1 {
		t.Fatalf("list: %+v, %v", list.Hosts, err)
	}
	roles := map[proto.PaneWorkspaceID]proto.PaneSpaceRole{}
	for _, s := range list.Hosts[0].Workspaces {
		roles[s.ID] = s.Role
	}
	if roles["w1"] != proto.PaneSpaceRoleHome || roles["w2"] != "" {
		t.Errorf("roles = %v, want w1 home and w2 ordinary", roles)
	}
}

// The workspace catalog (workspaces.list: the Agents workspace tree, the board, the task and composer pickers) has no
// row for the home space, nor for another "~" workspace of the own server that could take over from it; every other
// workspace keeps its row.
func TestWorkspaceCatalogLeavesTheHomeSpaceOut(t *testing.T) {
	streamingHerdr()
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	snap := homeTestSpaces(cwd, true)
	spaces := snap["snapshot"].(map[string]any)["workspaces"].([]any)
	snap["snapshot"].(map[string]any)["workspaces"] = append(spaces,
		map[string]any{"workspace_id": "w9", "label": "~", "number": 9}, map[string]any{"workspace_id": "w4", "label": "~/", "number": 4})
	f.reply("session.snapshot", snap)
	got, err := n.listWorkspaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, w := range got.Workspaces {
		titles[w.ID] = w.Title
	}
	if want := map[string]string{"w1": "proj", "w2": "docs", "w4": "~/"}; !maps.Equal(titles, want) {
		t.Errorf("catalog = %v, want %v", titles, want)
	}
}

// A label the node gives a new workspace is never the home space's: a folder named "~" (or a task titled "~") gets its
// parent folder's name in front; every other label is kept as it is.
func TestOrdinarySpaceLabelIsNeverTheHomeSpaces(t *testing.T) {
	for _, c := range []struct{ label, cwd, want string }{
		{"proj", "/a/proj", "proj"},
		{"~", "/a/code/~", "code/~"},
		{"~", "/~", "/~"},
		{"~", "", "/~"},
		{" ~", "/a/ ~", " ~"},
		{"", "/a", ""},
	} {
		if got := ordinarySpaceLabel(c.label, filepath.FromSlash(c.cwd)); got != filepath.FromSlash(c.want) {
			t.Errorf("ordinarySpaceLabel(%q, %q) = %q, want %q", c.label, c.cwd, got, c.want)
		}
	}
}
