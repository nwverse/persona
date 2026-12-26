package assistant_test

import (
	"io"
	"os/exec"
	"path/filepath"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

func TestAssistantStderrStartFailure(t *testing.T) {
	cmd := exec.Command(filepath.Join(t.TempDir(), "missing-executable"))
	stderr, closeWriter, err := nodeassistant.StderrPipe(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	startErr := cmd.Start()
	closeWriter()
	if startErr == nil {
		t.Fatal("missing executable started")
	}
	if data, err := io.ReadAll(stderr); err != nil || len(data) != 0 {
		t.Fatalf("parent pipe after failed Start: bytes=%d err=%v", len(data), err)
	}
}
