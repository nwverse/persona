package update

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/managerconf"
)

// DeployedCommitsAsset is the release's optional, uncompressed deployment history.
type DeployedCommitsAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (a *DeployedCommitsAsset) validate(data []byte, head string) error {
	if int64(len(data)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != a.SHA256 {
		return fmt.Errorf("%w: %s", errMismatch, DeployedCommitsName)
	}
	if releaseDeploymentHistory(string(data), head) == nil {
		return fmt.Errorf("%s does not start at the release commit", DeployedCommitsName)
	}
	return nil
}

func releaseDeploymentHistory(text, head string) *DeploymentHistory {
	if !IsFullCommitSHA(head) {
		return nil
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if sha, _, _ := strings.Cut(line, " "); sha == head {
			return parseDeployedCommits(text)
		}
		break
	}
	return nil
}

func readReleaseDeployedCommits(dir string) ([]byte, error) {
	path := filepath.Join(dir, DeployedCommitsName)
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxDeployedManifestSize {
		return nil, fmt.Errorf("invalid %s file", DeployedCommitsName)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxDeployedManifestSize+1))
	if err == nil && len(data) > maxDeployedManifestSize {
		err = fmt.Errorf("%s exceeds the size limit", DeployedCommitsName)
	}
	return data, err
}

// StageReleaseDeployedCommits fetches the history from the same release as the Hub binary.
func StageReleaseDeployedCommits(ctx context.Context, client *http.Client, base string, m *Manifest, dir string) error {
	a := m.DeployedCommits
	if a == nil || a.Name != DeployedCommitsName || a.Size <= 0 || a.Size > maxDeployedManifestSize || !IsFullCommitSHA(m.Commit) {
		return fmt.Errorf("invalid %s descriptor", DeployedCommitsName)
	}
	if pinned := releaseBase(base, m.Version); pinned != "" {
		base = pinned
	}
	data, err := get(ctx, client, strings.TrimSuffix(base, "/")+"/"+DeployedCommitsName, a.Size)
	if err != nil {
		return err
	}
	if err := a.validate(data, m.Commit); err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(filepath.Join(dir, DeployedCommitsName), data, 0o600)
}

// InstallReleaseDeployedCommits publishes verified history after the new Hub
// confirms. The old build keeps its local history while rollback is possible.
func InstallReleaseDeployedCommits(dir, staged, head string, a *DeployedCommitsAsset) error {
	data, err := readReleaseDeployedCommits(staged)
	if err != nil {
		return err
	}
	if err := a.validate(data, head); err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(filepath.Join(dir, DeployedCommitsName), data, 0o600)
}

var packagedDeploymentHistory = sync.OnceValue(func() *DeploymentHistory {
	return parseDeployedCommits(packagedDeployedCommits)
})

// PackagedDeploymentHistory is available on the first startup after an
// upgrade from a Hub that did not download the history asset.
func PackagedDeploymentHistory(commit string) *DeploymentHistory {
	if history := packagedDeploymentHistory(); history != nil && history.Head() == commit {
		return history
	}
	return nil
}

// InstallPackagedDeployedCommits persists the fallback without overwriting any
// deployment history that already matches the running build.
func InstallPackagedDeployedCommits(dir, commit string) error {
	if PackagedDeploymentHistory(commit) == nil || new(DeploymentFiles).For(commit, DeployedCommitPaths(dir)) != nil {
		return nil
	}
	return managerconf.WriteFileAtomic(filepath.Join(dir, DeployedCommitsName), []byte(packagedDeployedCommits), 0o600)
}
