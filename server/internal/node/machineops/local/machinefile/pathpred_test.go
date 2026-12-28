package machinefile_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

func TestDirectoryParentRoots(t *testing.T) {
	root := string(filepath.Separator)
	if filepath.Separator == '\\' {
		root = filepath.VolumeName(t.TempDir()) + `\`
	}
	cases := []struct{ path, want string }{
		{root, ""},
		{filepath.Join(root, "project"), root},
		{filepath.Join(root, "project", "src"), filepath.Join(root, "project")},
	}
	if filepath.Separator == '\\' {
		cases = append(cases, []struct{ path, want string }{
			{`C:\`, ""},
			{`C:/`, ""},
			{`\\server\share`, ""},
			{`\\server\share\`, ""},
			{`\\server\share\project`, `\\server\share\`},
		}...)
	}
	for _, tc := range cases {
		if got := machinefile.DirectoryParent(tc.path); got != tc.want {
			t.Errorf("DirectoryParent(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestDirIsSameOrSubdirAndSameDir(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	sub := filepath.Join(proj, "sub", "deep")
	sibling := filepath.Join(base, "proj2")
	for _, d := range []string{sub, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	projInfo, err := os.Lstat(proj)
	if err != nil {
		t.Fatal(err)
	}

	if !machinefile.DirIsSameOrSubdir(proj, proj, projInfo) {
		t.Fatal("expected DirIsSameOrSubdir to match exact directory")
	}
	if !machinefile.DirIsSameOrSubdir(sub, proj, projInfo) {
		t.Fatal("expected DirIsSameOrSubdir to match nested descendant")
	}
	if machinefile.DirIsSameOrSubdir(sibling, proj, projInfo) {
		t.Fatal("expected DirIsSameOrSubdir to reject prefix-sharing sibling directory")
	}
	if !machinefile.IsSameOrSubdir(`C:\Users\sub`, `C:\`, '\\') {
		t.Fatal("expected IsSameOrSubdir to match Windows drive root")
	}
	if !machinefile.SameRealDir(proj, proj) || machinefile.SameRealDir(proj, sibling) {
		t.Fatal("SameRealDir failed basic directory equality check")
	}

	// Symlink alias exercises the os.SameFile path even on case-sensitive Linux filesystems.
	if runtime.GOOS != "windows" {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(proj, alias); err != nil {
			t.Fatal(err)
		}
		if !machinefile.SameRealDir(proj, alias) {
			t.Fatal("expected SameRealDir to recognize symlinked directory alias via os.SameFile")
		}
		if !machinefile.DirIsSameOrSubdir(filepath.Join(alias, "sub", "deep"), proj, projInfo) {
			t.Fatal("expected DirIsSameOrSubdir to recognize descendant reached via aliased ancestor")
		}
	}
}

// macOS refusing the protected folders (TCC) says what to do; other errors and other folders pass through.
func TestExplainDenied(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "/Users/me/Desktop/a.png", Err: fs.ErrPermission}
	err := machinefile.ExplainDeniedFor("/Users/me/Desktop/a.png", "/Users/me", "", "", denied)
	if !strings.Contains(err.Error(), "「桌面」") || !strings.Contains(err.Error(), "完全磁盘访问权限") || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Desktop: %v", err)
	}
	if err := machinefile.ExplainDeniedFor("/Users/me/Downloads", "/Users/me", "", "", denied); !strings.Contains(err.Error(), "「下载」") {
		t.Fatalf("Downloads itself: %v", err)
	}
	for _, p := range []string{"/Users/me/code/a.png", "/Users/user/Desktop/a.png", "/Users/me"} {
		if err := machinefile.ExplainDeniedFor(p, "/Users/me", "", "", denied); err != denied {
			t.Fatalf("%s: rewrote %v", p, err)
		}
	}
	missing := &fs.PathError{Op: "open", Path: "/Users/me/Desktop/a.png", Err: fs.ErrNotExist}
	if err := machinefile.ExplainDeniedFor("/Users/me/Desktop/a.png", "/Users/me", "", "", missing); err != missing {
		t.Fatalf("not found: rewrote %v", err)
	}
}

// Who gets Full Disk Access depends on what started the node (#5944): TCC holds an ssh-started node's reads to
// sshd-keygen-wrapper, a LaunchAgent's to its own program.
func TestExplainDeniedSaysWhoToAllow(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "/Users/me/Documents/a.md", Err: fs.ErrPermission}
	for via, want := range map[string]string{
		"ssh":     "sshd-keygen-wrapper",
		"launchd": "加上 /Users/me/.persona/bin/personad 并打开它（Persona 后台服务由 launchd 启动，macOS 按这个服务运行的程序给权限",
		"":        "运行 Persona 的终端或 App",
	} {
		err := machinefile.ExplainDeniedFor("/Users/me/Documents/a.md", "/Users/me", via, "/Users/me/.persona/bin/personad", denied)
		if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "「文稿」") || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%q: %v", via, err)
		}
		if via != "ssh" && strings.Contains(err.Error(), "sshd-keygen-wrapper") {
			t.Errorf("%q names ssh: %v", via, err)
		}
	}
	if err := machinefile.ExplainDeniedFor("/Users/me/Documents/a.md", "/Users/me", "launchd", "", denied); !strings.Contains(err.Error(), "加上 personad") {
		t.Errorf("no executable: %v", err)
	}
	if err := machinefile.ExplainDeniedFor("/Users/me/code/a.md", "/Users/me", "launchd", "/x", denied); err != denied {
		t.Errorf("outside the protected folders: %v", err)
	}
}

func TestWithinTaskDirectoryAndHomeSubChain(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "task")
	if !machinefile.WithinTaskDirectory(root, root) {
		t.Fatal("root itself must be within task directory")
	}
	if !machinefile.WithinTaskDirectory(root, filepath.Join(root, "sub", "f.txt")) {
		t.Fatal("descendant must be within task directory")
	}
	if machinefile.WithinTaskDirectory(root, filepath.Join(base, "task2", "f.txt")) {
		t.Fatal("sibling must not be within task directory")
	}

	home := filepath.Join(base, "home")
	resolvedHome := filepath.Join(base, "realhome")
	prefix, comps, ok := machinefile.HomeSubChain(filepath.Join(home, ".local", "share"), home, resolvedHome)
	if !ok || prefix != home || !slices.Equal(comps, []string{".local", "share"}) {
		t.Fatalf("HomeSubChain(home) = (%q, %v, %v)", prefix, comps, ok)
	}
	prefix, comps, ok = machinefile.HomeSubChain(filepath.Join(resolvedHome, "xdg", "data"), home, resolvedHome)
	if !ok || prefix != resolvedHome || !slices.Equal(comps, []string{"xdg", "data"}) {
		t.Fatalf("HomeSubChain(resolved) = (%q, %v, %v)", prefix, comps, ok)
	}
	if _, _, ok := machinefile.HomeSubChain(home, home, resolvedHome); ok {
		t.Fatal("home itself must not match strict HomeSubChain")
	}
	if _, _, ok := machinefile.HomeSubChain(filepath.Join(base, "other", "x"), home, resolvedHome); ok {
		t.Fatal("outside path must not match HomeSubChain")
	}
}

func TestFileMatchesSHA256(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	body := []byte("echo 2\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	want := machinefile.SHA256HexBytes(body)
	if !machinefile.FileMatchesSHA256(path, want, 1024) {
		t.Fatal("expected matching hash")
	}
	if !machinefile.FileMatchesSHA256(path, strings.ToUpper(want), 1024) {
		t.Fatal("expected case-insensitive hash match")
	}
	if machinefile.FileMatchesSHA256(path, "0000", 1024) {
		t.Fatal("mismatched hash should fail")
	}
	if machinefile.FileMatchesSHA256(filepath.Join(dir, "missing"), want, 1024) {
		t.Fatal("missing file should fail")
	}
}
