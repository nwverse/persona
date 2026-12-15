package node

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// skipPOSIXOnWindows skips, on Windows, a test of what a macOS or Linux node does with a POSIX shell: bash or zsh as
// the login shell, launchers that are scripts on PATH found by their #! line and executable bit. A Windows node runs
// launchers, model lists and probes in PowerShell 7 and finds programs by PATHEXT, so the test has nothing to check
// there, and its fixtures are POSIX scripts that PowerShell would hand to Windows' "Choose an app" dialog (#32726). A
// bare bash found on PATH may be WSL's System32\bash.exe there, which runs in a Linux distro, and Git Bash splits a
// script on its command line by its own rules. A test of a fake CLI the node merely runs writes the fake with fakeexe
// instead, and runs on Windows too.
func skipPOSIXOnWindows(t testing.TB, what string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skipf("%s: macOS and Linux only, a Windows node runs PowerShell (#32726)", what)
	}
}

// fakeWriters are the calls that write a fake tool so that Windows starts it: fakeexe's, and this package's writers
// that send a #! body through it.
var fakeWriters = map[string]bool{"fakeexe.Write": true, "fakeexe.WriteMode": true, "writeScript": true,
	"writeExecutable": true, "writePathLauncher": true, "writeFakeCodexBin": true, "writeDeliveryScript": true}

// handWritten counts, per test file in dir built on Windows too, the #! scripts that do not go through fakeWriters.
func handWritten(t *testing.T, dir string) map[string]int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(file)
		if name == "posixfixture_test.go" || !builtOnWindows(name, string(b)) { // this file names #! to look for it
			continue
		}
		hand, err := scriptsByHand(name, b)
		if err != nil {
			t.Fatal(err)
		}
		if hand > 0 {
			found[name] = hand
		}
	}
	return found
}

// scriptsByHand counts the string literals in src that start with #! and are not on their way into a fake writer: an
// argument of one (in an expression: a concatenation, a fmt.Sprintf), or a variable or constant whose every use is.
func scriptsByHand(name string, src []byte) (int, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return 0, err
	}
	// Each node's parent, and what each name is used in.
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	// routed: n reaches a fake writer's arguments through expressions only.
	var routed func(n ast.Node, seen map[string]bool) bool
	routed = func(n ast.Node, seen map[string]bool) bool {
		for p := parents[n]; p != nil; n, p = p, parents[p] {
			switch p := p.(type) {
			case *ast.CallExpr:
				if fakeWriters[callName(p.Fun)] && n != p.Fun {
					return true
				}
			case *ast.BinaryExpr, *ast.ParenExpr, *ast.CompositeLit, *ast.KeyValueExpr:
			case *ast.ValueSpec, *ast.AssignStmt:
				return namesRouted(file, assigned(p, n), routed, seen)
			default:
				return false
			}
		}
		return false
	}
	hand := 0
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && strings.HasPrefix(strings.TrimLeft(lit.Value, "\"`"), "#!") && !routed(lit, map[string]bool{}) {
			hand++
		}
		return true
	})
	return hand, nil
}

// assigned is the name a value spec or assignment gives the expression holding n ("" when it can't tell).
func assigned(stmt ast.Node, n ast.Node) string {
	var names, values []ast.Expr
	switch s := stmt.(type) {
	case *ast.ValueSpec:
		for _, id := range s.Names {
			names = append(names, id)
		}
		values = s.Values
	case *ast.AssignStmt:
		names, values = s.Lhs, s.Rhs
	}
	for i, v := range values {
		if v == n && i < len(names) {
			if id, ok := names[i].(*ast.Ident); ok {
				return id.Name
			}
		}
	}
	return ""
}

// namesRouted says whether every use of name in file reaches a fake writer (a name it is assigned to in turn counts
// by its own uses).
func namesRouted(file *ast.File, name string, routed func(ast.Node, map[string]bool) bool, seen map[string]bool) bool {
	if name == "" || name == "_" {
		return false
	}
	if seen[name] {
		return true
	}
	seen[name] = true
	uses := 0
	ok := true
	ast.Inspect(file, func(n ast.Node) bool {
		id, isID := n.(*ast.Ident)
		if !isID || id.Name != name || !ok {
			return ok
		}
		if isDefinition(file, id) {
			return true
		}
		uses++
		ok = routed(id, seen)
		return ok
	})
	return ok && uses > 0
}

// isDefinition says whether id is the name being declared or assigned, not a use.
func isDefinition(file *ast.File, id *ast.Ident) bool {
	def := false
	ast.Inspect(file, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ValueSpec:
			for _, name := range s.Names {
				def = def || name == id
			}
		case *ast.AssignStmt:
			for _, lhs := range s.Lhs {
				def = def || lhs == id
			}
		}
		return !def
	})
	return def
}

func callName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
	}
	return ""
}

// builtOnWindows says whether a Go file named name is compiled for windows/amd64: by its file name's OS suffix and its
// //go:build line.
func builtOnWindows(name, src string) bool {
	stem := strings.TrimSuffix(strings.TrimSuffix(name, ".go"), "_test")
	for _, goos := range []string{"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux",
		"netbsd", "openbsd", "plan9", "solaris", "wasip1"} {
		if strings.HasSuffix(stem, "_"+goos) {
			return false
		}
	}
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return true
		}
		return expr.Eval(func(tag string) bool {
			return tag == "windows" || tag == "amd64" || tag == "gc" || strings.HasPrefix(tag, "go1.")
		})
	}
	return true
}

func TestHandWrittenFakeGuard(t *testing.T) {
	for _, body := range []string{
		"os.WriteFile(p, []byte(\"#!/bin/sh\\nexit 0\\n\"), 0o755)",
		"script := `#!/bin/sh\necho hi\n`\n\tos.WriteFile(bin, []byte(script), 0o700)",
		"writeFile(t, p, \"#!/bin/sh\\n\")",
		"script := \"#!/bin/sh\\n\"\n\tfakeexe.Write(t, p, script)\n\twriteFile(t, q, script)", // one use by hand
		"_ = os.WriteFile(p, []byte(fmt.Sprintf(\"#!/bin/sh\\necho %s\\n\", v)), 0o755)",
	} {
		if hand, err := scriptsByHand("x_test.go", []byte("package node\n\nfunc f() {\n\t"+body+"\n}\n")); err != nil || hand != 1 {
			t.Errorf("the guard misses a hand-written fake (%v):\n%s", err, body)
		}
	}
	for _, body := range []string{
		"fakeexe.Write(t, filepath.Join(bin, \"gh\"), \"#!/bin/sh\\nexit 0\\n\")",
		"writeScript(t, p, \"#!/bin/sh\\nexit 0\\n\", 0o755)",
		"fakeexe.Write(t, p, fmt.Sprintf(\"#!/bin/sh\\necho %s\\n\", v))",
		"fakeexe.WriteMode(t, p, \"#!/bin/sh\\n\"+body, 0o700)",
		"script := `#!/bin/sh\necho hi\n`\n\tbin := fakeexe.Write(t, p, script)",
		"os.WriteFile(p, b, 0o755) // a #! line",
	} {
		if hand, err := scriptsByHand("x_test.go", []byte("package node\n\nfunc f() {\n\t"+body+"\n}\n")); err != nil || hand != 0 {
			t.Errorf("the guard flags what is no hand-written fake (%v):\n%s", err, body)
		}
	}
	for name, src := range map[string]string{
		"a_linux_test.go":   "package node\n",
		"a_darwin_test.go":  "package node\n",
		"b_other_test.go":   "//go:build !windows\n\npackage node\n",
		"c_test.go":         "//go:build linux || darwin\n\npackage node\n",
		"d_unix_test.go":    "//go:build unix\n\npackage node\n",
		"herdrlive_test.go": "//go:build herdrlive\n\npackage node\n",
	} {
		if builtOnWindows(name, src) {
			t.Errorf("%s is not built on Windows", name)
		}
	}
	for name, src := range map[string]string{
		"a_test.go":         "package node\n",
		"a_windows_test.go": "//go:build windows\n\npackage node\n",
		"b_test.go":         "//go:build windows || linux\n\npackage node\n",
	} {
		if !builtOnWindows(name, src) {
			t.Errorf("%s is built on Windows", name)
		}
	}
}

// New tests write their fake tools with fakeexe, which makes a program Windows starts too, not as a #! file written
// by hand (#32726); a file that writes fewer of them by hand lowers its count in handWrittenFakes.
func TestNodeTestsWriteFakeToolsWithFakeexe(t *testing.T) {
	found := handWritten(t, ".")
	var more, fewer []string
	for name, n := range found {
		if n > handWrittenFakes[name] {
			more = append(more, fmt.Sprintf("%s (%d, allowed %d)", name, n, handWrittenFakes[name]))
		}
	}
	for name, n := range handWrittenFakes {
		if found[name] < n {
			fewer = append(fewer, fmt.Sprintf("%q: %d", name, found[name]))
		}
	}
	slices.Sort(more)
	slices.Sort(fewer)
	if len(more) > 0 {
		t.Errorf("write fake tools with fakeexe.Write (or a writer of fakeWriters), or skip on Windows with "+
			"skipPOSIXOnWindows, not as a #! file written by hand (#32726): %s", strings.Join(more, ", "))
	}
	if len(fewer) > 0 {
		t.Errorf("these write fewer #! files by hand now: lower their counts in handWrittenFakes (posixfixture_baseline_test.go), "+
			"0 takes a file off: %s", strings.Join(fewer, ", "))
	}
}
