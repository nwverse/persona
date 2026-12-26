package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoNewNoCtxExec scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_EXECGUARD_BASELINE=1 to regenerate the
// baseline; new files and raised counts are refused.
func TestExtensionsNoNewNoCtxExec(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanExecExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanExecExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_EXECGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: execBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(ExecBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ExecBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(ExecBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d context-less exec.Command call(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadExecBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateExecBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadExecBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+ExecBaselineFilename)
	out, err := cmd.Output()
	if err != nil {
		// Baseline did not exist at baseRef (the PR introducing the ratchet).
		return Baseline{}, false
	}
	var b Baseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}

func TestPlantedNoContextExecCommand(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "default exec import",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("/bin/sh", "-c", "hi")
}
`,
		},
		{
			name: "explicit package alias",
			src: `package p

import osexec "os/exec"

func f() {
	_ = osexec.Command("/bin/sh")
}
`,
		},
		{
			name: "dot import",
			src: `package p

import . "os/exec"

func f() {
	_ = Command("/bin/sh")
}
`,
		},
		{
			name: "call inside function literal",
			src: `package p

import "os/exec"

func f() {
	go func() {
		_ = exec.Command("/bin/sh")
	}()
}
`,
		},
		{
			name: "package-level variable initializer",
			src: `package p

import "os/exec"

var cmd = exec.Command("/bin/sh")
`,
		},
		{
			name: "package-level variable group initializer",
			src: `package p

import "os/exec"

var (
	cmd  = exec.Command("/bin/sh")
	also = exec.Command("/bin/ls")
)
`,
		},
		{
			name: "multiple calls in one function",
			src: `package p

import "os/exec"

func f() {
	_ = exec.Command("one")
	_ = exec.Command("two")
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) == 0 {
				t.Fatalf("expected at least one finding, got none")
			}
			for _, finding := range findings {
				if finding.Kind != KindNoContextExecCommand {
					t.Fatalf("kind = %q, want %q", finding.Kind, KindNoContextExecCommand)
				}
				if !strings.Contains(finding.Detail, "CommandContext") {
					t.Fatalf("detail must point at CommandContext: %q", finding.Detail)
				}
			}
		})
	}

	// Exact counts for the cases that should produce a fixed number.
	countCases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "two package-level calls",
			src: `package p

import "os/exec"

var (
	a = exec.Command("a")
	b = exec.Command("b")
)
`,
			want: 2,
		},
	}
	for _, tc := range countCases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("got %d findings, want %d: %v", len(findings), tc.want, findings)
			}
		})
	}
}

func TestPlantedContextExecAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "CommandContext with default import",
			src: `package p

import (
	"context"
	"os/exec"
)

func f(ctx context.Context) {
	_ = exec.CommandContext(ctx, "/bin/sh")
}
`,
		},
		{
			name: "CommandContext with explicit alias",
			src: `package p

import (
	"context"
	osexec "os/exec"
)

func f(ctx context.Context) {
	_ = osexec.CommandContext(ctx, "/bin/sh")
}
`,
		},
		{
			name: "CommandContext with dot import",
			src: `package p

import (
	"context"
	. "os/exec"
)

func f(ctx context.Context) {
	_ = CommandContext(ctx, "/bin/sh")
}
`,
		},
		{
			name: "local variable shadows exec",
			src: `package p

import "os/exec"

type fakeRunner struct{}

func (fakeRunner) Command(string) int { return 0 }

func f() {
	exec := fakeRunner{}
	_ = exec.Command("/bin/sh")
}
`,
		},
		{
			name: "parameter shadows exec",
			src: `package p

import "os/exec"

type runner interface {
	Command(string) int
}

func f(exec runner) {
	_ = exec.Command("/bin/sh")
}
`,
		},
		{
			name: "receiver named exec",
			src: `package p

import "os/exec"

type runner struct{}

func (exec runner) Command(string) int { return 0 }

func f(r runner) {
	_ = r.Command("/bin/sh")
}
`,
		},
		{
			name: "non-os-exec package with same name",
			src: `package p

import "example.com/fake/exec"

func f() {
	_ = exec.Command("/bin/sh")
}
`,
		},
		{
			name: "different selector method",
			src: `package p

import "os/exec"

func f() {
	_ = exec.CommandContext
}
`,
		},
		{
			name: "dot import shadowed by local Command",
			src: `package p

import . "os/exec"

func f() {
	Command := func(string) {}
	Command("/bin/sh")
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p

// exec.Command is forbidden without a context.
const note = "exec.Command(\"sh\")"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanExecFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanExecFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestExecScopeIsolation(t *testing.T) {
	src := `package p

import "os/exec"

func outer() {
	{
		exec := fakeRunner{}
		_ = exec.Command("inside-block")
	}
	_ = exec.Command("after-block")
}

func withLiteral() {
	_ = func(exec fakeRunner) {
		_ = exec.Command("literal-param")
	}
	_ = exec.Command("after-literal")
}

func capturesOuter() {
	_ = func() {
		_ = exec.Command("captured-outer")
	}
}
`
	findings, err := ScanExecFile("extensions/planted/scopes.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanExecFile: %v", err)
	}

	lines := map[int]bool{}
	for _, finding := range findings {
		lines[finding.Line] = true
	}

	lineOf := func(marker string) int {
		for i, line := range strings.Split(src, "\n") {
			if strings.Contains(line, marker) {
				return i + 1
			}
		}
		t.Fatalf("marker %q not found in source", marker)
		return 0
	}

	// Calls that resolve to the imported package must be reported.
	for _, marker := range []string{"after-block", "after-literal", "captured-outer"} {
		if !lines[lineOf(marker)] {
			t.Errorf("expected finding for %q at line %d; got lines %v", marker, lineOf(marker), lines)
		}
	}
	// Shadowing inside a block or a function literal parameter must not be
	// reported and must not leak into the surrounding scope.
	for _, marker := range []string{"inside-block", "literal-param"} {
		if lines[lineOf(marker)] {
			t.Errorf("shadowed call %q at line %d was reported; got lines %v", marker, lineOf(marker), lines)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 findings, got %d: %v", len(lines), findings)
	}
}

func TestExecExtensionsDirSkipsTestFilesAndVendoredDirs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "sample")
	if err := os.MkdirAll(filepath.Join(dir, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}

	nonTest := `package sample

import "os/exec"

func Run() {
	_ = exec.Command("sh")
}
`
	testFile := `package sample

import "os/exec"

func TestRun() {
	_ = exec.Command("sh")
}
`
	vendored := `package vendor

import "os/exec"

func Run() {
	_ = exec.Command("sh")
}
`
	files := map[string]string{
		filepath.Join(dir, "run.go"):           nonTest,
		filepath.Join(dir, "run_test.go"):      testFile,
		filepath.Join(dir, "vendor", "run.go"): vendored,
	}
	for path, src := range files {
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	findings, checked, err := ScanExecExtensionsDir(root)
	if err != nil {
		t.Fatalf("ScanExecExtensionsDir: %v", err)
	}
	if checked != 1 {
		t.Fatalf("checked = %d, want only the non-test file outside vendor", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly one finding from run.go, got %v", findings)
	}
	if findings[0].File != "extensions/sample/run.go" {
		t.Fatalf("finding file = %q, want extensions/sample/run.go", findings[0].File)
	}
}

func TestExecBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/ats/node.go":        1,
		"extensions/enkeep-memory/x.go": 2,
	}

	exact := []Finding{
		{File: "extensions/ats/node.go", Line: 657, Kind: KindNoContextExecCommand, Detail: "sh"},
		{File: "extensions/enkeep-memory/x.go", Line: 10, Kind: KindNoContextExecCommand, Detail: "a"},
		{File: "extensions/enkeep-memory/x.go", Line: 20, Kind: KindNoContextExecCommand, Detail: "b"},
	}
	if problems := EvaluateExecBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/tool.go", Line: 12, Kind: KindNoContextExecCommand, Detail: "sh",
	})
	problems := EvaluateExecBaseline(unlisted, baseline)
	if len(problems) != 1 ||
		!strings.Contains(problems[0], "extensions/new/tool.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "CommandContext") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/enkeep-memory/x.go", Line: 40, Kind: KindNoContextExecCommand, Detail: "c",
	})
	problems = EvaluateExecBaseline(grown, baseline)
	if len(problems) != 1 ||
		!strings.Contains(problems[0], "extensions/enkeep-memory/x.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems = EvaluateExecBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/ats/node.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/enkeep-memory/x.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, ExecBaselineFilename) {
			t.Errorf("tighten message must name the baseline file: %s", p)
		}
		if !strings.Contains(p, "UPDATE_EXECGUARD_BASELINE=1") {
			t.Errorf("tighten message must name the update command: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: ats=%v enkeep=%v in %v", sawA, sawB, problems)
	}

	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/ats/node.go":        1,
		"extensions/enkeep-memory/x.go": 1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/ats/node.go": 2,
		"extensions/new/tool.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}
