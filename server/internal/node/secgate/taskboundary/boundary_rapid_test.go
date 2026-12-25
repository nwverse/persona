package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestBoundaryWritableRootsAndSymlinkEscapeProperty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink property test")
	}
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(allowed, "dir_link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dangling.txt"), filepath.Join(allowed, "dangling_link")); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z][a-z0-9_-]{0,10}\.txt`).Draw(t, "filename")
		sub := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`).Draw(t, "subdir")

		// In-root path must be allowed.
		inRoot := filepath.Join(allowed, sub, name)
		inRaw, _ := json.Marshal(map[string]any{"file_path": inRoot})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", inRaw, nil, nil); dec.Denied() {
			t.Fatalf("valid in-root path %q denied: %s", inRoot, dec.Reason())
		}

		// Out-of-root, traversal, dir-symlink, and dangling-symlink paths must ALWAYS be denied.
		escapes := []string{
			filepath.Join(outside, name),
			filepath.Join(allowed, "..", "outside", name),
			filepath.Join(allowed, "dir_link", name),
			filepath.Join(allowed, "dangling_link"),
		}
		for _, target := range escapes {
			raw, _ := json.Marshal(map[string]any{"file_path": target})
			dec := taskboundary.Evaluate(bc, home, repo, repo, "Write", "", raw, nil, nil)
			if !dec.Denied() || dec.Code() != "writable_roots" {
				t.Fatalf("escape path %q must be denied with writable_roots, got denied=%v code=%q", target, dec.Denied(), dec.Code())
			}
		}
	})
}

func TestBoundaryMonotonicTighteningProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	tools := []string{"Write", "Edit", "Read", "Bash", "WebFetch", "mcp__persona__mail_send", "mcp__persona__report_to_supervisor"}
	cmds := []string{
		"git status",
		"git push origin main",
		"git merge dev",
		"echo hi > " + filepath.Join(cwd, "out.txt"),
		"curl -X POST https://example.test -d x",
		"gh issue view 38920 --repo nwverse/persona",
		"gh pr merge 123",
	}

	rapid.Check(t, func(t *rapid.T) {
		genBC := func(prefix string) *proto.BoundaryConstraints {
			noWrites := rapid.Bool().Draw(t, prefix+"_nw")
			noGit := rapid.Bool().Draw(t, prefix+"_ng")
			noOut := rapid.Bool().Draw(t, prefix+"_no")
			var roots []string
			if !noWrites && rapid.Bool().Draw(t, prefix+"_wr") {
				roots = []string{cwd}
			}
			var denied []string
			if rapid.Bool().Draw(t, prefix+"_dt") {
				denied = []string{rapid.SampledFrom([]string{"webfetch", "mail_send", "bash"}).Draw(t, prefix+"_tool")}
			}
			bc := &proto.BoundaryConstraints{
				NoFileWrites:   noWrites,
				NoGitPushMerge: noGit,
				NoOutwardSend:  noOut,
				WritableRoots:  roots,
				DeniedTools:    denied,
			}
			norm, err := bc.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			return norm
		}

		a := genBC("a")
		b := genBC("b")
		merged := proto.MergeBoundaryConstraints(a, b)

		tool := rapid.SampledFrom(tools).Draw(t, "call_tool")
		var raw json.RawMessage
		if tool == "Bash" {
			cmd := rapid.SampledFrom(cmds).Draw(t, "bash_cmd")
			raw, _ = json.Marshal(map[string]any{"command": cmd})
		} else {
			raw, _ = json.Marshal(map[string]any{"file_path": filepath.Join(cwd, "a.go")})
		}

		decA := taskboundary.Evaluate(a, home, cwd, cwd, tool, "", raw, nil, nil)
		decB := taskboundary.Evaluate(b, home, cwd, cwd, tool, "", raw, nil, nil)
		decM := taskboundary.Evaluate(merged, home, cwd, cwd, tool, "", raw, nil, nil)

		if (decA.Denied() || decB.Denied()) && !decM.Denied() {
			t.Fatalf("merged boundary weakened denial: a=%+v b=%+v merged=%+v tool=%s raw=%s", a, b, merged, tool, raw)
		}
	})
}

func TestBoundaryGitPushMergeWrapperProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	bc := &proto.BoundaryConstraints{NoGitPushMerge: true}

	rapid.Check(t, func(t *rapid.T) {
		sub := rapid.SampledFrom([]string{"push", "merge"}).Draw(t, "git_sub")
		branch := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}`).Draw(t, "branch")
		wrapper := rapid.IntRange(0, 4).Draw(t, "wrapper")
		var cmd string
		switch wrapper {
		case 0:
			cmd = "git " + sub + " origin " + branch
		case 1:
			cmd = "git -C " + cwd + " " + sub + " " + branch
		case 2:
			cmd = "bash -c 'git " + sub + " " + branch + "'"
		case 3:
			cmd = "eval 'git " + sub + " " + branch + "'"
		default:
			cmd = "echo ok && /usr/bin/git " + sub + " " + branch
		}
		raw, _ := json.Marshal(map[string]any{"command": cmd})
		dec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", raw, nil, nil)
		if !dec.Denied() || dec.Code() != "no_git_push_merge" {
			t.Fatalf("git %s command %q must be denied, got denied=%v code=%q", sub, cmd, dec.Denied(), dec.Code())
		}

		// Commit messages containing "push" or "merge" must NOT trigger false positives.
		msg := strings.ReplaceAll(branch, "'", "")
		safeCmd := `git commit -m "document ` + sub + ` ` + msg + `"`
		safeRaw, _ := json.Marshal(map[string]any{"command": safeCmd})
		if safeDec := taskboundary.Evaluate(bc, home, cwd, cwd, "Bash", "", safeRaw, nil, nil); safeDec.Denied() {
			t.Fatalf("safe commit command %q falsely denied: %s", safeCmd, safeDec.Reason())
		}
	})
}

func TestBoundaryDeniedToolsNormalizationProperty(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(t *rapid.T) {
		base := rapid.StringMatching(`[a-z]{3,8}_[a-z]{3,8}`).Draw(t, "tool_name")
		bc := &proto.BoundaryConstraints{DeniedTools: []string{base}}

		variants := []string{
			base,
			strings.ToUpper(base),
			strings.ReplaceAll(base, "_", "-"),
			"mcp__persona__" + base,
			"mcp__custom__" + strings.ToUpper(base),
		}
		for _, v := range variants {
			dec := taskboundary.Evaluate(bc, home, cwd, cwd, v, "", json.RawMessage(`{}`), nil, nil)
			if !dec.Denied() || dec.Code() != "denied_tool" {
				t.Fatalf("variant %q of denied tool %q must be denied, got denied=%v code=%q", v, base, dec.Denied(), dec.Code())
			}
		}
	})
}
