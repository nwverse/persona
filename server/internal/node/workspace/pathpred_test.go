package workspace_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

func TestCheckNameMatchesMachinefile(t *testing.T) {
	names := []string{
		"",
		"   ",
		"\t\n",
		".",
		"..",
		"a/b",
		"a\x00b",
		"plain.txt",
		"with spaces.md",
		".hidden",
		"file.name.tar.gz",
		// Windows-specific edge cases checked against current GOOS parity.
		`a\b`,
		"a:b",
		"trailing.",
		"trailing ",
		"CON",
		"nul.txt",
		"COM1",
		"LPT9.log",
		"COM0",
		"console",
	}
	for _, name := range names {
		got := workspace.CheckName(name)
		want := machinefile.CheckEntryName(name)
		if (got == nil) != (want == nil) {
			t.Errorf("CheckName(%q) err = %v, want %v", name, got, want)
			continue
		}
		if got != nil && got.Error() != want.Error() {
			t.Errorf("CheckName(%q) error text = %q, want %q", name, got.Error(), want.Error())
		}
		if got != nil && got.Error() != fmt.Sprintf("%q can't be a file's name", name) {
			t.Errorf("CheckName(%q) unexpected error format: %q", name, got.Error())
		}
	}

	// On non-Windows hosts, still verify the underlying Windows rules used by CheckEntryName.
	for _, name := range []string{`a\b`, "a:b", "trailing.", "trailing ", "CON", "nul.txt", "COM1", "LPT9.log"} {
		if _, err := machinefile.ValidateEntryNameForOS(name, true); err == nil {
			t.Errorf("ValidateEntryNameForOS(%q, true) expected error", name)
		}
	}
}

func TestDisplayPathHelpersMatchMachinefile(t *testing.T) {
	inFolderCases := []struct{ dir, name, want string }{
		{"", "notes.txt", "notes.txt"},
		{"/", "notes.txt", "/notes.txt"},
		{"~/", "notes.txt", "~/notes.txt"},
		{"~/a/b", "c", "~/a/b/c"},
		{"~/a/b/", "c", "~/a/b/c"},
	}
	for _, tc := range inFolderCases {
		got := workspace.InFolder(tc.dir, tc.name)
		want := machinefile.InFolder(tc.dir, tc.name)
		if got != want || got != tc.want {
			t.Errorf("InFolder(%q, %q) = %q (machinefile %q), want %q", tc.dir, tc.name, got, want, tc.want)
		}
	}

	folderOfCases := []struct{ shown, want string }{
		{"", ""},
		{"notes.txt", ""},
		{"/notes.txt", "/"},
		{"/", "/"},
		{"~/a/b/c", "~/a/b"},
		{"~/a/b/", "~/a/b"},
	}
	for _, tc := range folderOfCases {
		got := workspace.FolderOf(tc.shown)
		want := machinefile.FolderOf(tc.shown)
		if got != want || got != tc.want {
			t.Errorf("FolderOf(%q) = %q (machinefile %q), want %q", tc.shown, got, want, tc.want)
		}
	}
}

func TestIsSameOrSubdirMatchesMachinefile(t *testing.T) {
	cases := []struct {
		dir, parent string
		sep         byte
		want        bool
	}{
		{"/a/b", "", '/', false},
		{"", "", '/', false},
		{"/a/b", "/a/b", '/', true},
		{"/a/b/c", "/a/b", '/', true},
		{"/a/b/c", "/a/b/", '/', true},
		{"/a/bc", "/a/b", '/', false},
		{"/a/b", "/", '/', true},
		{`C:\Users\sub`, `C:\`, '\\', true},
		{`C:\Users2\sub`, `C:\Users`, '\\', false},
	}
	for _, tc := range cases {
		got := workspace.IsSameOrSubdir(tc.dir, tc.parent, tc.sep)
		want := machinefile.IsSameOrSubdir(tc.dir, tc.parent, tc.sep)
		if got != want || got != tc.want {
			t.Errorf("IsSameOrSubdir(%q, %q, %q) = %v (machinefile %v), want %v", tc.dir, tc.parent, tc.sep, got, want, tc.want)
		}
	}
}

func TestSameRealDirAndDirIsSameOrSubdirMatchMachinefile(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	sub := filepath.Join(proj, "sub", "deep")
	sibling := filepath.Join(base, "proj2")
	missing := filepath.Join(base, "missing")
	for _, d := range []string{sub, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	projInfo, err := os.Stat(proj)
	if err != nil {
		t.Fatal(err)
	}

	sameCases := []struct {
		a, b string
		want bool
	}{
		{proj, proj, true},
		{missing, missing, true},
		{proj, missing, false},
		{missing, proj, false},
		{proj, sibling, false},
	}
	containsCases := []struct {
		dir    string
		parent string
		info   os.FileInfo
		want   bool
	}{
		{proj, proj, projInfo, true},
		{sub, proj, projInfo, true},
		{sibling, proj, projInfo, false},
		{"", proj, projInfo, false},
		{sub, "", projInfo, true},
		{sibling, proj, nil, false},
	}
	if runtime.GOOS != "windows" {
		alias := filepath.Join(base, "alias")
		if err := os.Symlink(proj, alias); err != nil {
			t.Fatal(err)
		}
		sameCases = append(sameCases,
			struct {
				a, b string
				want bool
			}{proj, alias, true},
			struct {
				a, b string
				want bool
			}{alias, proj, true},
			struct {
				a, b string
				want bool
			}{alias, sibling, false},
		)
		containsCases = append(containsCases,
			struct {
				dir    string
				parent string
				info   os.FileInfo
				want   bool
			}{alias, proj, projInfo, true},
			struct {
				dir    string
				parent string
				info   os.FileInfo
				want   bool
			}{filepath.Join(alias, "sub", "deep"), proj, projInfo, true},
		)
	}

	for _, tc := range sameCases {
		got := workspace.SameRealDir(tc.a, tc.b)
		want := machinefile.SameRealDir(tc.a, tc.b)
		if got != want || got != tc.want {
			t.Errorf("SameRealDir(%q, %q) = %v (machinefile %v), want %v", tc.a, tc.b, got, want, tc.want)
		}
	}
	for _, tc := range containsCases {
		got := workspace.DirIsSameOrSubdir(tc.dir, tc.parent, tc.info)
		want := machinefile.DirIsSameOrSubdir(tc.dir, tc.parent, tc.info)
		if got != want || got != tc.want {
			t.Errorf("DirIsSameOrSubdir(%q, %q, info!=nil:%v) = %v (machinefile %v), want %v", tc.dir, tc.parent, tc.info != nil, got, want, tc.want)
		}
	}
}

func TestTrashIDAndLedgerValidation(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "report.txt")
	valid := machinefile.TrashID{
		Name:  "report.txt",
		Real:  target,
		Shown: "~/work/report.txt",
	}
	encoded := valid.Encode()
	got, err := machinefile.DecodeTrashID(encoded)
	if err != nil {
		t.Fatalf("DecodeTrashID(valid) unexpected error: %v", err)
	}
	if got != valid {
		t.Fatalf("DecodeTrashID(valid) = %+v, want %+v", got, valid)
	}

	if err := workspace.CheckName(got.Name); err != nil {
		t.Fatalf("workspace.CheckName(%q) failed for valid trash ID: %v", got.Name, err)
	}

	root := string(filepath.Separator)
	invalid := []struct {
		label string
		raw   string
	}{
		{"bad base64", "%%%"},
		{"empty name", (machinefile.TrashID{Name: "", Real: target, Shown: "~/x"}).Encode()},
		{"slash name", (machinefile.TrashID{Name: "a/b", Real: target, Shown: "~/x"}).Encode()},
		{"dotdot name", (machinefile.TrashID{Name: "..", Real: target, Shown: "~/x"}).Encode()},
		{"relative real", (machinefile.TrashID{Name: "report.txt", Real: "relative/report.txt", Shown: "~/x"}).Encode()},
		{"unclean real", (machinefile.TrashID{Name: "report.txt", Real: base + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "report.txt", Shown: "~/x"}).Encode()},
		{"root real", (machinefile.TrashID{Name: "report.txt", Real: root, Shown: "/"}).Encode()},
	}
	for _, tc := range invalid {
		if _, err := machinefile.DecodeTrashID(tc.raw); err == nil || err.Error() != "bad trash_id" {
			t.Errorf("DecodeTrashID(%s) = %v, want %q", tc.label, err, "bad trash_id")
		}
	}

	var ledger machinefile.TrashLedger
	ledger.Remember(encoded, target, 128)
	realPath, bytes, ok := ledger.Take(encoded)
	if !ok || realPath != target || bytes != 128 {
		t.Fatalf("TrashLedger.Take(valid) = (%q, %d, %v), want (%q, 128, true)", realPath, bytes, ok, target)
	}
	if _, _, ok := ledger.Take(encoded); ok {
		t.Fatal("TrashLedger.Take should only yield an entry once")
	}
}
