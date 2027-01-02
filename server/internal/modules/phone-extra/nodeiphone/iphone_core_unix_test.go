//go:build unix

package nodeiphone

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
)

func TestIPhoneSaveImageRemovesTempFileOnWriteError(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestIPhoneSaveImageWriteErrorHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_IPHONE_SAVE_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("leaked temp files after Write error: %v", entries)
	}
}

func TestIPhoneSaveImageWriteErrorHelper(t *testing.T) {
	dir := os.Getenv("PERSONA_TEST_IPHONE_SAVE_DIR")
	if dir == "" {
		t.Skip("helper subprocess only")
	}
	signal.Ignore(syscall.SIGXFSZ)
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Fatal(err)
	}
	lim.Cur = 4
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Fatal(err)
	}
	if got := iphoneSaveImage(dir, []byte("0123456789abcdef")); got != "" {
		t.Fatalf("expected empty path on Write error, got %q", got)
	}
}
