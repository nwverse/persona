package all

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	standaloneRecordingOnce sync.Once
	standaloneRecordingBin  string
	standaloneRecordingErr  error
)

// standaloneRecordingBinary compiles the standalone extensions/recording
// package once per test binary run so process-level recording tests exercise
// the real standalone extension binary instead of a retired bundled copy.
func standaloneRecordingBinary(t testing.TB) string {
	t.Helper()
	standaloneRecordingOnce.Do(func() {
		extDir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "extensions", "recording"))
		if err != nil {
			standaloneRecordingErr = err
			return
		}
		dir, err := os.MkdirTemp("", "rec-bin-*")
		if err != nil {
			standaloneRecordingErr = err
			return
		}
		bin := filepath.Join(dir, "recording")
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = extDir
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			standaloneRecordingErr = fmt.Errorf("build extensions/recording: %w: %s", err, out)
			return
		}
		standaloneRecordingBin = bin
	})
	if standaloneRecordingErr != nil {
		t.Fatal(standaloneRecordingErr)
	}
	return standaloneRecordingBin
}
