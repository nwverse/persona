package archguard

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestTestGoroutinesAreJoined guards against test goroutines calling t.Error/t.Fatal/t.Fail/t.Log/t.Skip
// without synchronizing with the enclosing test (via WaitGroup.Wait, channel receive, defer, t.Cleanup,
// testing/synctest.Test, or returning the synchronization handle). An unjoined goroutine that reports after
// its test returns panics the whole test binary ("Fail/Log in goroutine after Test... has completed") and
// hides every later test.
func TestTestGoroutinesAreJoined(t *testing.T) {
	serverRoot := filepath.Join("..", "..")
	var violations []string
	err := filepath.WalkDir(serverRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == "testdata" || name == "vendor" || (name != "." && name != ".." && strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Fast path: skip parsing test files that launch no goroutines at all.
		if !bytes.Contains(src, []byte("go func")) && !bytes.Contains(src, []byte("\tgo ")) && !bytes.Contains(src, []byte(" go ")) {
			return nil
		}
		rel, err := filepath.Rel(serverRoot, path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		violations = append(violations, unjoinedTestGoroutines(fset, file, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(violations)
	for _, v := range violations {
		t.Error(v)
	}
}

var testGoroutineReportMethods = map[string]bool{
	"Error":   true,
	"Errorf":  true,
	"Fatal":   true,
	"Fatalf":  true,
	"Fail":    true,
	"FailNow": true,
	"Log":     true,
	"Logf":    true,
	"Skip":    true,
	"Skipf":   true,
	"SkipNow": true,
}

func unjoinedTestGoroutines(fset *token.FileSet, file *ast.File, relPath string) []string {
	var out []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		tVars := testingParamNames(fn.Type.Params)
		if len(tVars) == 0 {
			continue
		}
		inspectEnclosingFunc(fset, relPath, fn.Body, tVars, &out)
	}
	return out
}

func testingParamNames(fields *ast.FieldList) map[string]bool {
	out := map[string]bool{}
	if fields == nil {
		return out
	}
	for _, field := range fields.List {
		if !isTestingType(field.Type) {
			continue
		}
		for _, name := range field.Names {
			if name.Name != "" && name.Name != "_" {
				out[name.Name] = true
			}
		}
	}
	return out
}

func isTestingType(expr ast.Expr) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "testing" {
		return false
	}
	switch sel.Sel.Name {
	case "T", "B", "F", "TB":
		return true
	default:
		return false
	}
}

// isSynctestCall reports whether call is synctest.Test(...) or synctest.Run(...), whose bubble
// runtime enforces that every goroutine started inside it exits before returning.
func isSynctestCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "synctest" && (sel.Sel.Name == "Test" || sel.Sel.Name == "Run")
}

// inspectEnclosingFunc checks every go statement inside body (and nested closures that do not shadow t)
// against the synchronization signals present in body and its enclosing scopes.
func inspectEnclosingFunc(fset *token.FileSet, relPath string, body *ast.BlockStmt, tVars map[string]bool, out *[]string) {
	waits := collectWaitHandles(body)
	var walk func(n ast.Node, scopeTVars map[string]bool, enclosingWaits waitHandles)
	walk = func(n ast.Node, scopeTVars map[string]bool, enclosingWaits waitHandles) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if isSynctestCall(node) {
				// synctest.Test / synctest.Run requires all bubble goroutines to exit before returning.
				return
			}
		case *ast.FuncLit:
			childTVars := copyStringSet(scopeTVars)
			for _, name := range paramNames(node.Type.Params) {
				delete(childTVars, name)
			}
			for name := range testingParamNames(node.Type.Params) {
				childTVars[name] = true
			}
			childWaits := mergeWaitHandles(enclosingWaits, collectWaitHandles(node.Body))
			for _, stmt := range node.Body.List {
				walk(stmt, childTVars, childWaits)
			}
			return
		case *ast.GoStmt:
			lit, ok := node.Call.Fun.(*ast.FuncLit)
			if !ok || lit.Body == nil {
				return
			}
			goroutineTVars := copyStringSet(scopeTVars)
			for _, name := range paramNames(lit.Type.Params) {
				delete(goroutineTVars, name)
			}
			for name := range testingParamNames(lit.Type.Params) {
				goroutineTVars[name] = true
			}
			methods := calledTestMethods(lit.Body, goroutineTVars)
			if len(methods) == 0 {
				return
			}
			signals := collectGoroutineSignals(lit.Body)
			if !signals.joinedBy(enclosingWaits) {
				pos := fset.Position(node.Pos())
				*out = append(*out, fmt.Sprintf(
					"Violated: RULE test-goroutine-join %s:%d launches an unjoined goroutine calling %s. "+
						"Fix: Join the goroutine via t.Cleanup (or testkit.Go / wg.Wait / done channel) before the test returns, "+
						"or send errors to a channel checked on the test goroutine.",
					relPath, pos.Line, strings.Join(methods, ", "),
				))
			}
			return
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			switch c := child.(type) {
			case *ast.CallExpr:
				if isSynctestCall(c) {
					return false
				}
			case *ast.FuncLit, *ast.GoStmt:
				walk(child, scopeTVars, enclosingWaits)
				return false
			}
			return true
		})
	}
	for _, stmt := range body.List {
		walk(stmt, tVars, waits)
	}
}

func paramNames(fields *ast.FieldList) []string {
	if fields == nil {
		return nil
	}
	var names []string
	for _, f := range fields.List {
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
	}
	return names
}

func copyStringSet(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func calledTestMethods(body *ast.BlockStmt, tVars map[string]bool) []string {
	found := map[string]bool{}
	var walk func(n ast.Node, active map[string]bool)
	walk = func(n ast.Node, active map[string]bool) {
		if n == nil || len(active) == 0 {
			return
		}
		switch node := n.(type) {
		case *ast.BlockStmt:
			local := copyStringSet(active)
			for _, stmt := range node.List {
				if assign, ok := stmt.(*ast.AssignStmt); ok && assign.Tok == token.DEFINE {
					for _, lhs := range assign.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							delete(local, id.Name)
						}
					}
				}
				walk(stmt, local)
			}
			return
		case *ast.FuncLit:
			local := copyStringSet(active)
			for _, name := range paramNames(node.Type.Params) {
				delete(local, name)
			}
			for name := range testingParamNames(node.Type.Params) {
				local[name] = true
			}
			walk(node.Body, local)
			return
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && active[id.Name] && testGoroutineReportMethods[sel.Sel.Name] {
					found[id.Name+"."+sel.Sel.Name] = true
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == nil || child == n {
				return true
			}
			switch child.(type) {
			case *ast.BlockStmt, *ast.FuncLit, *ast.CallExpr:
				walk(child, active)
				return false
			}
			return true
		})
	}
	walk(body, tVars)
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type goroutineSignals struct {
	waitGroups map[string]bool
	channels   map[string]bool
}

func (s goroutineSignals) joinedBy(w waitHandles) bool {
	for wg := range s.waitGroups {
		if w.waitGroups[wg] || w.escaped[wg] {
			return true
		}
	}
	for ch := range s.channels {
		if w.channels[ch] || w.escaped[ch] {
			return true
		}
	}
	return false
}

func collectGoroutineSignals(body *ast.BlockStmt) goroutineSignals {
	sig := goroutineSignals{
		waitGroups: map[string]bool{},
		channels:   map[string]bool{},
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Done" && len(node.Args) == 0 {
				if key := exprKey(sel.X); key != "" {
					sig.waitGroups[key] = true
				}
			}
			if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "close" && len(node.Args) == 1 {
				if key := exprKey(node.Args[0]); key != "" {
					sig.channels[key] = true
				}
			}
		case *ast.SendStmt:
			if key := exprKey(node.Chan); key != "" {
				sig.channels[key] = true
			}
		}
		return true
	})
	return sig
}

type waitHandles struct {
	waitGroups map[string]bool
	channels   map[string]bool
	escaped    map[string]bool
}

func mergeWaitHandles(a, b waitHandles) waitHandles {
	out := waitHandles{
		waitGroups: copyStringSet(a.waitGroups),
		channels:   copyStringSet(a.channels),
		escaped:    copyStringSet(a.escaped),
	}
	for k := range b.waitGroups {
		out.waitGroups[k] = true
	}
	for k := range b.channels {
		out.channels[k] = true
	}
	for k := range b.escaped {
		out.escaped[k] = true
	}
	return out
}

// collectWaitHandles finds synchronization handles awaited, received from, passed to t.Cleanup,
// or returned outside any go statement in body. Also resolves the standard Go pattern
// `go func() { wg.Wait(); close(done) }()` when `done` is awaited in body.
func collectWaitHandles(body *ast.BlockStmt) waitHandles {
	w := waitHandles{
		waitGroups: map[string]bool{},
		channels:   map[string]bool{},
		escaped:    map[string]bool{},
	}
	if body == nil {
		return w
	}
	type bridgedWG struct {
		wg string
		ch string
	}
	var bridges []bridgedWG

	ast.Inspect(body, func(n ast.Node) bool {
		if goStmt, isGo := n.(*ast.GoStmt); isGo {
			if lit, ok := goStmt.Call.Fun.(*ast.FuncLit); ok && lit.Body != nil {
				// Recognize `go func() { wg.Wait(); close(done) }()` bridging a WaitGroup to a channel.
				var waitedWGs, closedChs []string
				ast.Inspect(lit.Body, func(gn ast.Node) bool {
					if call, ok := gn.(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Wait" && len(call.Args) == 0 {
							if key := exprKey(sel.X); key != "" {
								waitedWGs = append(waitedWGs, key)
							}
						}
						if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "close" && len(call.Args) == 1 {
							if key := exprKey(call.Args[0]); key != "" {
								closedChs = append(closedChs, key)
							}
						}
					}
					return true
				})
				for _, wg := range waitedWGs {
					for _, ch := range closedChs {
						bridges = append(bridges, bridgedWG{wg: wg, ch: ch})
					}
				}
			}
			return false
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "Wait" && len(node.Args) == 0 {
					if key := exprKey(sel.X); key != "" {
						w.waitGroups[key] = true
					}
				}
				if sel.Sel.Name == "Cleanup" && len(node.Args) == 1 {
					// t.Cleanup(wg.Wait)
					if argSel, ok := node.Args[0].(*ast.SelectorExpr); ok && argSel.Sel.Name == "Wait" {
						if key := exprKey(argSel.X); key != "" {
							w.waitGroups[key] = true
						}
					}
				}
			}
			// A helper call outside the goroutine receiving a channel or waitgroup (e.g. awaitDone(t, done)).
			for _, arg := range node.Args {
				if key := exprKey(arg); key != "" {
					if _, isCall := arg.(*ast.CallExpr); !isCall {
						w.escaped[key] = true
					}
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.ARROW {
				if key := exprKey(node.X); key != "" {
					w.channels[key] = true
				}
			}
		case *ast.RangeStmt:
			if key := exprKey(node.X); key != "" {
				w.channels[key] = true
			}
		case *ast.ReturnStmt:
			for _, res := range node.Results {
				if key := exprKey(res); key != "" {
					w.escaped[key] = true
				}
				// Returning a closure that waits on wg/ch (e.g., return func() { <-done }).
				if lit, ok := res.(*ast.FuncLit); ok {
					sub := collectWaitHandles(lit.Body)
					w = mergeWaitHandles(w, sub)
				}
			}
		}
		return true
	})

	for _, b := range bridges {
		if w.channels[b.ch] || w.escaped[b.ch] {
			w.waitGroups[b.wg] = true
		}
	}
	return w
}

func exprKey(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		base := exprKey(e.X)
		if base == "" {
			return ""
		}
		return base + "." + e.Sel.Name
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return exprKey(e.X)
		}
	case *ast.IndexExpr:
		return exprKey(e.X)
	case *ast.ParenExpr:
		return exprKey(e.X)
	}
	return ""
}

func TestTestGoroutinesAreJoinedPlanted(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "pre_35665_answerPhoneSettingsCard_unjoined",
			src: `package assistant
import "testing"
func answerPhoneSettingsCard(t *testing.T, s int, allow bool) {
	t.Helper()
	go func() {
		if allow {
			t.Error("missing phone confirmation card")
			return
		}
		t.Errorf("answer failed: %v", s)
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "post_35665_answerPhoneSettingsCard_tCleanup_channel",
			src: `package assistant
import "testing"
func answerPhoneSettingsCard(t *testing.T, s int, allow bool) {
	t.Helper()
	answered := make(chan error, 1)
	t.Cleanup(func() {
		if err := <-answered; err != nil {
			t.Errorf("answer = %v", err)
		}
	})
	go func() {
		answered <- nil
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "tCleanup_joined_done_channel",
			src: `package sample
import "testing"
func TestJoinedCleanup(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		t.Log("safe while t.Cleanup waits")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "tCleanup_joined_waitgroup",
			src: `package sample
import (
	"sync"
	"testing"
)
func TestJoinedWG(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(wg.Wait)
	go func() {
		defer wg.Done()
		t.Error("safe while wg.Wait runs in cleanup")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "bridged_waitgroup_to_done_channel",
			src: `package sample
import (
	"sync"
	"testing"
)
func TestBridgedWG(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t.Errorf("ok")
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	<-done
}
`,
			wantCount: 0,
		},
		{
			name: "synctest_bubble_joins_goroutines",
			src: `package sample
import (
	"testing"
	"testing/synctest"
)
func TestSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		go func() {
			t.Errorf("ok inside synctest")
		}()
		synctest.Wait()
	})
}
`,
			wantCount: 0,
		},
		{
			name: "signals_done_but_nobody_waits",
			src: `package sample
import "testing"
func TestForgottenWait(t *testing.T) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t.Error("nobody receives from done")
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "ticker_receive_is_not_a_join",
			src: `package sample
import (
	"testing"
	"time"
)
func TestTickerNotJoin(t *testing.T) {
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		<-tick.C
		t.Error("still unjoined")
	}()
}
`,
			wantCount: 1,
		},
		{
			name: "goroutine_without_t_report_is_not_flagged",
			src: `package sample
import "testing"
func TestNoTCall(t *testing.T) {
	go func() {
		_ = t.Name()
	}()
}
`,
			wantCount: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "sample_test.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			got := unjoinedTestGoroutines(fset, file, "internal/sample/sample_test.go")
			if len(got) != tc.wantCount {
				t.Fatalf("got %d violation(s), want %d:\n%s", len(got), tc.wantCount, strings.Join(got, "\n"))
			}
		})
	}
}
