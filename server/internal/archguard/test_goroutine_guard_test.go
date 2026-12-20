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
	"strconv"
	"strings"
	"testing"
)

// TestTestGoroutinesAreJoined guards against test goroutines calling t.Error/t.Fatal/t.Fail/t.Log/t.Skip
// without synchronizing with the enclosing test (via WaitGroup.Wait, channel receive, defer, t.Cleanup,
// testing/synctest.Test, a caller-owned parameter/receiver handle, a same-file helper wait method, returning
// the synchronization handle, or an explicit `// test-goroutine-join: <reason>` exemption). An unjoined
// goroutine that reports after its test returns panics the whole test binary ("Fail/Log in goroutine after
// Test... has completed") and hides every later test.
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
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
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

type synctestImport struct {
	aliases map[string]bool
	dot     bool
}

func parseSynctestImport(file *ast.File) synctestImport {
	res := synctestImport{aliases: map[string]bool{}}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "testing/synctest" {
			continue
		}
		if imp.Name == nil {
			res.aliases["synctest"] = true
		} else if imp.Name.Name == "." {
			res.dot = true
		} else if imp.Name.Name != "_" {
			res.aliases[imp.Name.Name] = true
		}
	}
	return res
}

type methodFieldWaits struct {
	waitGroups map[string]bool
	channels   map[string]bool
}

func collectFileMethodWaits(file *ast.File) map[string]methodFieldWaits {
	methods := map[string]methodFieldWaits{}
	// Two passes resolve one hop of helper-method delegation (e.g., close() calling wait()).
	for pass := 0; pass < 2; pass++ {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			recvNames := paramNames(fn.Recv)
			if len(recvNames) == 0 {
				continue
			}
			w := collectWaitHandles(fn.Body, methods)
			mw, exists := methods[fn.Name.Name]
			if !exists {
				mw = methodFieldWaits{
					waitGroups: map[string]bool{},
					channels:   map[string]bool{},
				}
			}
			for _, recv := range recvNames {
				if recv == "" || recv == "_" {
					continue
				}
				prefix := recv + "."
				for k := range w.waitGroups {
					if strings.HasPrefix(k, prefix) {
						mw.waitGroups[strings.TrimPrefix(k, prefix)] = true
					}
				}
				for k := range w.channels {
					if strings.HasPrefix(k, prefix) {
						mw.channels[strings.TrimPrefix(k, prefix)] = true
					}
				}
				for k := range w.escaped {
					if strings.HasPrefix(k, prefix) {
						field := strings.TrimPrefix(k, prefix)
						mw.waitGroups[field] = true
						mw.channels[field] = true
					}
				}
			}
			if len(mw.waitGroups) > 0 || len(mw.channels) > 0 {
				methods[fn.Name.Name] = mw
			}
		}
	}
	return methods
}

func unjoinedTestGoroutines(fset *token.FileSet, file *ast.File, relPath string) []string {
	var out []string
	st := parseSynctestImport(file)
	methodWaits := collectFileMethodWaits(file)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		tVars := testingParamNames(fn.Type.Params)
		if len(tVars) == 0 {
			continue
		}
		callerHandles := map[string]bool{}
		for _, name := range paramNames(fn.Type.Params) {
			if name != "" && name != "_" && !tVars[name] {
				callerHandles[name] = true
			}
		}
		for _, name := range paramNames(fn.Recv) {
			if name != "" && name != "_" {
				callerHandles[name] = true
			}
		}
		inspectEnclosingFunc(fset, file.Comments, relPath, fn.Body, tVars, callerHandles, st, methodWaits, &out)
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

// isSynctestCall reports whether call is synctest.Test(...) or synctest.Run(...) from "testing/synctest",
// whose bubble runtime enforces that every goroutine started inside it exits before returning.
func isSynctestCall(call *ast.CallExpr, st synctestImport) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		return ok && st.aliases[pkg.Name] && (fun.Sel.Name == "Test" || fun.Sel.Name == "Run")
	case *ast.Ident:
		return st.dot && (fun.Name == "Test" || fun.Name == "Run")
	}
	return false
}

func hasValidExemptionDirective(commentText string) bool {
	text := strings.TrimSpace(commentText)
	if strings.HasPrefix(text, "//") {
		text = strings.TrimPrefix(text, "//")
	} else if strings.HasPrefix(text, "/*") {
		text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
	}
	_, after, ok := strings.Cut(text, "test-goroutine-join:")
	if !ok {
		return false
	}
	return strings.TrimSpace(after) != ""
}

func hasGoroutineJoinExemption(fset *token.FileSet, comments []*ast.CommentGroup, goLine int) bool {
	for _, group := range comments {
		if group == nil || len(group.List) == 0 {
			continue
		}
		endLine := fset.Position(group.End()).Line
		if endLine == goLine-1 {
			for _, c := range group.List {
				if hasValidExemptionDirective(c.Text) {
					return true
				}
			}
		}
		for _, c := range group.List {
			if fset.Position(c.Pos()).Line == goLine && hasValidExemptionDirective(c.Text) {
				return true
			}
		}
	}
	return false
}

// inspectEnclosingFunc checks every go statement inside body (and nested closures that do not shadow t)
// against the synchronization signals present in body and its enclosing scopes.
func inspectEnclosingFunc(
	fset *token.FileSet,
	comments []*ast.CommentGroup,
	relPath string,
	body *ast.BlockStmt,
	tVars map[string]bool,
	callerHandles map[string]bool,
	st synctestImport,
	methodWaits map[string]methodFieldWaits,
	out *[]string,
) {
	waits := collectWaitHandles(body, methodWaits)
	var walk func(n ast.Node, scopeTVars map[string]bool, scopeCallerHandles map[string]bool, enclosingWaits waitHandles)
	walk = func(n ast.Node, scopeTVars map[string]bool, scopeCallerHandles map[string]bool, enclosingWaits waitHandles) {
		if n == nil {
			return
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if isSynctestCall(node, st) {
				// synctest.Test / synctest.Run requires all bubble goroutines to exit before returning.
				return
			}
		case *ast.FuncLit:
			childTVars := copyStringSet(scopeTVars)
			childCallerHandles := copyStringSet(scopeCallerHandles)
			litTVars := testingParamNames(node.Type.Params)
			for _, name := range paramNames(node.Type.Params) {
				delete(childTVars, name)
				if name != "" && name != "_" && !litTVars[name] {
					childCallerHandles[name] = true
				}
			}
			for name := range litTVars {
				childTVars[name] = true
				delete(childCallerHandles, name)
			}
			childWaits := mergeWaitHandles(enclosingWaits, collectWaitHandles(node.Body, methodWaits))
			for _, stmt := range node.Body.List {
				walk(stmt, childTVars, childCallerHandles, childWaits)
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
			pos := fset.Position(node.Pos())
			if hasGoroutineJoinExemption(fset, comments, pos.Line) {
				return
			}
			signals := collectGoroutineSignals(lit.Body)
			if !signals.joinedBy(enclosingWaits, scopeCallerHandles) {
				*out = append(*out, fmt.Sprintf(
					"Violated: RULE test-goroutine-join %s:%d launches an unjoined goroutine calling %s. "+
						"Fix: Join the goroutine via t.Cleanup (or testkit.Go / wg.Wait / done channel) before the test returns, "+
						"send errors to a channel checked on the test goroutine, or document an external join with // test-goroutine-join: <reason>.",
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
				if isSynctestCall(c, st) {
					return false
				}
			case *ast.FuncLit, *ast.GoStmt:
				walk(child, scopeTVars, scopeCallerHandles, enclosingWaits)
				return false
			}
			return true
		})
	}
	for _, stmt := range body.List {
		walk(stmt, tVars, callerHandles, waits)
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

func rootIdent(key string) string {
	if idx := strings.IndexByte(key, '.'); idx >= 0 {
		return key[:idx]
	}
	return key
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

func (s goroutineSignals) joinedBy(w waitHandles, callerHandles map[string]bool) bool {
	for wg := range s.waitGroups {
		if w.waitGroups[wg] || w.escaped[wg] || callerHandles[wg] || callerHandles[rootIdent(wg)] {
			return true
		}
	}
	for ch := range s.channels {
		if w.channels[ch] || w.escaped[ch] || callerHandles[ch] || callerHandles[rootIdent(ch)] {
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

func applyMethodWaits(w *waitHandles, sel *ast.SelectorExpr, methodWaits map[string]methodFieldWaits) {
	if methodWaits == nil {
		return
	}
	mw, ok := methodWaits[sel.Sel.Name]
	if !ok {
		return
	}
	recvKey := exprKey(sel.X)
	if recvKey == "" {
		return
	}
	for field := range mw.waitGroups {
		w.waitGroups[recvKey+"."+field] = true
	}
	for field := range mw.channels {
		w.channels[recvKey+"."+field] = true
	}
}

// collectWaitHandles finds synchronization handles awaited, received from, passed to t.Cleanup,
// joined via a same-file helper method, or returned outside any go statement in body. Also resolves
// the standard Go pattern `go func() { wg.Wait(); close(done) }()` when `done` is awaited in body.
func collectWaitHandles(body *ast.BlockStmt, methodWaits map[string]methodFieldWaits) waitHandles {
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
				applyMethodWaits(&w, sel, methodWaits)
				if sel.Sel.Name == "Cleanup" && len(node.Args) == 1 {
					// t.Cleanup(wg.Wait) or t.Cleanup(s.wait)
					if argSel, ok := node.Args[0].(*ast.SelectorExpr); ok {
						if argSel.Sel.Name == "Wait" {
							if key := exprKey(argSel.X); key != "" {
								w.waitGroups[key] = true
							}
						}
						applyMethodWaits(&w, argSel, methodWaits)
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
					sub := collectWaitHandles(lit.Body, methodWaits)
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
			name: "synctest_imported_under_alias",
			src: `package sample
import (
	"testing"
	st "testing/synctest"
)
func TestSynctestAlias(t *testing.T) {
	st.Test(t, func(t *testing.T) {
		go func() {
			t.Log("x")
		}()
		st.Wait()
	})
}
`,
			wantCount: 0,
		},
		{
			name: "receive_inside_helper_method",
			src: `package sample
import "testing"
type harness struct{ results chan int }
func (h *harness) await() int { return <-h.results }
func TestX(t *testing.T) {
	h := &harness{results: make(chan int)}
	go func() { t.Log("computing"); h.results <- 1 }()
	if h.await() != 1 { t.Fatal("bad") }
}
`,
			wantCount: 0,
		},
		{
			name: "waitgroup_param_waited_by_caller",
			src: `package sample
import (
	"sync"
	"testing"
)
func spawn(t *testing.T, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() { defer wg.Done(); t.Log("x") }()
}
func TestX(t *testing.T) {
	var wg sync.WaitGroup
	spawn(t, &wg)
	wg.Wait()
}
`,
			wantCount: 0,
		},
		{
			name: "done_channel_param_received_by_caller",
			src: `package sample
import "testing"
func runAsync(t *testing.T, done chan<- struct{}) {
	go func() { defer close(done); t.Log("x") }()
}
func TestX(t *testing.T) {
	done := make(chan struct{})
	runAsync(t, done)
	<-done
}
`,
			wantCount: 0,
		},
		{
			name: "waitgroup_waited_through_receiver_method",
			src: `package sample
import (
	"sync"
	"testing"
)
type srv struct{ wg sync.WaitGroup }
func (s *srv) wait() { s.wg.Wait() }
func TestX(t *testing.T) {
	s := &srv{}
	s.wg.Add(1)
	go func() { defer s.wg.Done(); t.Log("x") }()
	s.wait()
}
`,
			wantCount: 0,
		},
		{
			name: "receiver_field_handle_joined_by_caller",
			src: `package sample
import (
	"sync"
	"testing"
)
type runner struct{ wg sync.WaitGroup }
func (r *runner) start(t *testing.T) {
	r.wg.Add(1)
	go func() { defer r.wg.Done(); t.Log("x") }()
}
`,
			wantCount: 0,
		},
		{
			name: "exemption_comment_above_with_reason",
			src: `package sample
import "testing"
func TestExemptAbove(t *testing.T) {
	// test-goroutine-join: joined via cross-file harness.Close() in t.Cleanup
	go func() {
		t.Error("joined externally")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "exemption_comment_same_line_with_reason",
			src: `package sample
import "testing"
func TestExemptInline(t *testing.T) {
	go func() { // test-goroutine-join: joined by caller via Stop()
		t.Log("joined externally")
	}()
}
`,
			wantCount: 0,
		},
		{
			name: "exemption_comment_without_reason_is_rejected",
			src: `package sample
import "testing"
func TestExemptNoReason(t *testing.T) {
	// test-goroutine-join:
	go func() {
		t.Error("missing reason")
	}()
}
`,
			wantCount: 1,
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
			file, err := parser.ParseFile(fset, "sample_test.go", tc.src, parser.ParseComments|parser.SkipObjectResolution)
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
