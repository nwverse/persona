package node

import (
	"os"
	"testing"
)

// A process's executable is the kernel's, whatever the process calls itself (the Paseo bridge's Node.js, #8134).
func TestProcessExecutableIsTheKernels(t *testing.T) {
	want, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := processExecutable(os.Getpid()); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := processExecutable(-1); got != "" {
		t.Fatalf("no such process: %q", got)
	}
}
