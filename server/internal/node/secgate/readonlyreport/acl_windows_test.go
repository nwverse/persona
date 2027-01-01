//go:build windows

package readonlyreport

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestReadonlyCodexSocketRejectsBroadSIDs(t *testing.T) {
	for _, sid := range []string{"S-1-1-0", "S-1-5-32-545", "S-1-5-21-1-2-3", "S-1-5-21-1-2-3-4294967296", ""} {
		home := t.TempDir()
		body, _ := json.Marshal(map[string]string{"readonly": sid})
		if err := os.WriteFile(filepath.Join(home, "cap_sid"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := CodexSID(home); err == nil {
			t.Fatalf("accepted broad or malformed capability %q", sid)
		}
	}
	if _, err := CodexSID(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("missing capability did not remain distinguishable: %v", err)
	}
}

func TestReadonlyCodexSocketOnlyChangesSocketObject(t *testing.T) {
	// Keep the AF_UNIX path under the Windows socket length limit.
	dir, err := os.MkdirTemp("", "prs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "tools.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	sid, _ := windows.StringToSid("S-1-5-21-100-200-300-400")
	group, _ := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	dacl := func(path string) string {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		return sd.String()
	}
	beforeParent := dacl(dir)
	regular := filepath.Join(dir, "project.txt")
	if err := os.WriteFile(regular, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeFile := dacl(regular)
	for _, target := range []string{dir, regular} {
		if err := GrantReadonlySocketData(target, sid, group); err == nil {
			t.Fatalf("granted socket permissions to %s", target)
		}
	}
	if err := GrantReadonlySocketData(path, sid, group); err != nil {
		t.Fatal(err)
	}
	if dacl(dir) != beforeParent || dacl(regular) != beforeFile {
		t.Fatal("socket grant changed a directory or project file ACL")
	}
}
