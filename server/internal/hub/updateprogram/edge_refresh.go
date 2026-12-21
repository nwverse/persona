package updateprogram

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/update"
)

// EdgeRefreshProof binds a successful installation to its running Edge and installed
// program. It is stored with the history entry, never used as evidence of idleness.
func EdgeRefreshProof(build update.Build, started time.Time, binary string) string {
	parent := os.Getppid()
	if parent <= 1 {
		return ""
	}
	return refreshProof(build, started, binary, parent, procinfo.StartMark(parent))
}

func refreshProof(build update.Build, started time.Time, binary string, parent int, mark string) string {
	if mark == "" || build.Number <= 0 || build.Version == "" || started.IsZero() || !filepath.IsAbs(binary) {
		return ""
	}
	before, err := os.Lstat(binary)
	if err != nil || !before.Mode().IsRegular() {
		return ""
	}
	hash, err := update.FileSHA256(binary)
	if err != nil {
		return ""
	}
	after, err := os.Lstat(binary)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return ""
	}
	data := fmt.Sprintf("%d/%s/%d/%q/%q/%d/%q/%d/%s", parent, mark, build.Number, build.Version, build.Commit, started.UnixNano(), binary, after.ModTime().UnixNano(), hash)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
}

// ResumeEdgeRefresh is only for a new process of a previously confirmed slot.
// An older Edge tracks confirmation per child and does not advertise NativeIdle.
// The replacement slot supplies its own final native check on the original pipe.
func ResumeEdgeRefresh(dir string, status hubedge.Msg, slot string, build update.Build, started time.Time, proof, binary string) bool {
	if status.T != hubedge.MsgStatus || status.Proto != hubedge.Proto || status.ExternalSlots || status.Held || !status.RecoveryGate || !status.EdgeRefresh || !status.EdgeReplaced ||
		status.Slot != slot || (slot != "a" && slot != "b") || status.PID != os.Getpid() || status.Build != build.Number || status.Version != build.Version ||
		status.Binary != binary || proof == "" || proof != EdgeRefreshProof(build, started, binary) {
		return false
	}
	if _, err := os.Lstat(update.RolledBackPath(dir)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return !update.HasPendingRecovery(dir) && UnfinishedInstall(dir) == ""
}
