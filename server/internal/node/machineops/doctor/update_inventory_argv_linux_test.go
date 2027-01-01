package doctor_test

import (
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

func TestUpdateProcessKernelArgv(t *testing.T) {
	args, err := doctor.ProcessArgv(os.Getpid())
	if err != nil || !slices.Equal(args, os.Args) {
		t.Fatalf("kernel arguments differ from the live process: %v", err)
	}
}

func TestProcessExecPathLinux(t *testing.T) {
	want, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	got, err := osproc.ProcessExecPath(os.Getpid())
	if err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
	if got, err := osproc.ProcessExecPath(-1); err == nil || got != "" {
		t.Fatalf("invalid pid returned %q (%v)", got, err)
	}
}
