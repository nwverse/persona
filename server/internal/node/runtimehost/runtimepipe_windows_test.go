//go:build windows

package runtimehost

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"golang.org/x/sys/windows"
)

// The pipe's DACL is protected and allows this account alone.
func TestRuntimePipeOnlyThisAccount(t *testing.T) {
	sd, err := currentUserOnlySDDL()
	if err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if want := "D:P(A;;GA;;;" + u.User.Sid.String() + ")"; sd != want {
		t.Fatalf("SDDL %q, want %q", sd, want)
	}
}

func TestRuntimeHostWaitClosedReturnsOnTimeout(t *testing.T) {
	var buf bytes.Buffer
	rh := &Host{logger: log.New(&buf, "", 0), closeWait: 50 * time.Millisecond}
	rh.bgWG.Add(1)
	t.Cleanup(func() { rh.bgWG.Done() })

	started := time.Now()
	rh.WaitClosed()
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("WaitClosed blocked for %s, want bounded return around %s", elapsed, rh.closeWait)
	}
	if !strings.Contains(buf.String(), "timed out") {
		t.Fatalf("WaitClosed timeout log = %q, want timeout warning", buf.String())
	}
}

func TestRuntimePipeHandoverRejectsInvalidPipeNames(t *testing.T) {
	for _, bad := range []string{"", `\\.\pipe\other-0123456789abcdef`, `\\.\pipe\persona-runtime-short`,
		`\\.\pipe\persona-runtime-0123456789ABCDEF`, `\\.\pipe\persona-runtime-0123456789abcdef\..\x`} {
		if agy.ValidRuntimePipeName(bad) {
			t.Errorf("ValidRuntimePipeName(%q) = true, want false", bad)
		}
	}
	dir := filepath.Join(t.TempDir(), "handover")
	if err := agy.SaveRuntimePipeHandover(dir, `\\.\pipe\evil`, nodekit.EnsurePrivateDir); err == nil {
		t.Fatal("SaveRuntimePipeHandover accepted an invalid pipe name")
	}
	if err := nodekit.EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, agy.RuntimePipeHandoverFile), []byte(`{"pipe":"\\\\.\\pipe\\evil"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := agy.TakeRuntimePipeHandover(dir); err != nil || got != "" {
		t.Fatalf("TakeRuntimePipeHandover on invalid record = (%q, %v), want empty", got, err)
	}
}
