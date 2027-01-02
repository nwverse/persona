package termhost_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Persona does not close an agent's terminal when it stops it (#4754, docs/integrations/engines.md "Agents run in a terminal"): session.stop and session.retire quit the agent and keep its pane.
// Only the functions below close a pane or tab (Stops.Close, or a host's Close with a pane, workspace and tab): for a user ask, a failed start, or a finished Agent's terminal after its grace period. A new closer fails here: stop the agent instead (quitAgent), or add it with the reason.
// The scan covers internal/node, internal/node/sessionexec/terminal, internal/node/sessionexec/startflow, internal/node/agentexec/termhost, and internal/node/agentexec/codex/codexstart so a move cannot hide a closer.
var paneClosers = map[string]string{
	"handleMethod":            "session.close: the user's Close, or a session with no terminal (hub supervise_leader.go)",
	"closePane":               "panes.close: the user closes a pane or tab",
	"Stops.Retire":            "session.retire with close_terminal: the user's Archive and close, or the owner's close-on-end setting (#10355)",
	"Stops.Close":             "session.close or requested retirement, with a final check before closing a live or exited terminal",
	"CloseLive":               "the verified live host close for Stops.Close, after saving the stop cause",
	"CloseExited":             "session.retire with after_exit: the owner's close-on-end setting, once the Agent quit (#10355)",
	"Stops.CloseIdle":         "the owner's close-on-end setting after a guarded task stop, with a final activity check (#6819, #10355)",
	"AfterExit":               "session.close after its Agent exits: the user's Close of its marked shell (#9648)",
	"closeStoppedOrca":        "close of the original idle Orca shell after verification (#17041)",
	"closeOrcaTaskTerminal":   "the owner's opted-in Orca task terminal after durable acceptance (#17041)",
	"CloseVerified":           "the Orca host's verified close primitive in termhost/orcahost, called only by the documented Orca closers after the same checks (#17041)",
	"CloseTaskTerminal":       "session.close_task_terminal: the owner's opted-in task tab after durable acceptance (#10201)",
	"CloseStart":              "a Codex start abandoned before Codex ran (codexstart; node's closeCodexStart until #35871)",
	"CloseNewTab":             "a start whose command never ran",
	"closeRejectedBackendTab": "a newly created backend terminal that failed directory verification before the first message",
	"CloseFinished":           "panes.close_finished: the user's Close finished terminals (finished_close.go)",
	"closeFinishedPane":       "a finished Agent's terminal after its grace period, rechecked under its recovery lock (finished_close.go, #10111)",
	"CloseStalledTab":         "the user's retry of a stalled Orca start: its kept tab, with no agent in it, whose one launch is used (#9534)",
	"PaneDriver.Close":        "the pane driver's own close; whoever builds one with NewPaneCloseDriver counts as a closer here",
	"CloseWorktreeShells":     "the empty first shell of an Agent's worktree, no Agent in it, once that Agent's own tab is open there (reclaim/book.go)",
}
var nCloseMethods = []string{"close", "closeWithCause", "closeWithCauseChecked", "closeIdleTerminal"}

func TestOnlyUserActionsClosePanes(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	_ = filepath.WalkDir(filepath.Join("..", "..", ".."), func(p string, d os.DirEntry, err error) error {
		if s := filepath.ToSlash(p); err == nil && !d.IsDir() && (strings.Contains(s, "/termhost/") || strings.Contains(s, "/sessionexec/terminal/") || strings.Contains(s, "/sessionexec/startflow/") || strings.Contains(s, "/codex/codexstart/")) && !strings.Contains(s, "/testdata/") && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			files = append(files, p)
		}
		return nil
	})
	fset := token.NewFileSet()
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			nodeMethod, keptClaimMethod := false, false
			name := fn.Name.Name
			if fn.Recv != nil {
				if typ, ok := fn.Recv.List[0].Type.(*ast.Ident); ok && typ.Name == "Stops" {
					name = "Stops." + name
				}
				if ptr, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
					typ, _ := ptr.X.(*ast.Ident)
					nodeMethod, keptClaimMethod = typ != nil && typ.Name == "Node", typ != nil && (typ.Name == "keptClaim" || typ.Name == "Claim" && f.Name.Name == "startflow")
					if typ != nil && typ.Name == "PaneDriver" {
						name = "PaneDriver." + name
					}
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := c.Fun.(*ast.SelectorExpr)
				if !ok {
					// A plain call: the driver's constructor from inside its own package.
					if id, _ := c.Fun.(*ast.Ident); id != nil && id.Name == "NewPaneCloseDriver" && !slices.Contains(found, name) {
						found = append(found, name)
					}
					return true
				}
				recv, _ := sel.X.(*ast.Ident)
				closes := sel.Sel.Name == "CloseExited" || sel.Sel.Name == "AfterExit" ||
					sel.Sel.Name == "CloseLive" || sel.Sel.Name == "CloseIdle" ||
					recv != nil && recv.Name == "n" && slices.Contains(nCloseMethods, sel.Sel.Name) ||
					(sel.Sel.Name == "PaneClose" || sel.Sel.Name == "PaneCloseIf") && (nodeMethod || f.Name.Name == "reclaim") || sel.Sel.Name == "CloseVerified" ||
					sel.Sel.Name == "NewPaneCloseDriver" ||
					(sel.Sel.Name == "guardedClose" || sel.Sel.Name == "GuardedClose") && (nodeMethod || keptClaimMethod) || sel.Sel.Name == "Close" && len(c.Args) == 4 // host.Organizer.Close or Stops.Close
				if closes && !slices.Contains(found, name) {
					found = append(found, name)
				}
				return true
			})
		}
	}
	for _, fn := range found {
		if _, ok := paneClosers[fn]; !ok {
			t.Errorf("%s closes a pane or tab: Persona only stops agents on its own (quitAgent); see docs/integrations/engines.md \"Agents run in a terminal\"", fn)
		}
	}
	for fn := range paneClosers {
		if !slices.Contains(found, fn) {
			t.Errorf("%s no longer closes a pane: drop it from paneClosers", fn)
		}
	}
}
