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
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
)

func validateReleaseDeployedCommits(a *File, data []byte, head string) error {
	if a.Name != DeployedCommitsName || a.BinarySHA256 != a.SHA256 ||
		int64(len(data)) != a.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != a.SHA256 {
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

// StageReleaseHistory downloads the optional history before the Hub replaces its binary.
// A historical release or a development build has no history to stage.
func StageReleaseHistory(ctx context.Context, client *http.Client, release *Published, dir string, timeout time.Duration, source func() (string, error)) (*File, error) {
	m := release.Manifest
	if release.Development != nil || m.DeployedCommits == nil {
		return nil, nil
	}
	base := release.Source
	if base == "" {
		var err error
		base, err = source()
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := stageReleaseDeployedCommits(ctx, client, base, m, dir); err != nil {
		return nil, err
	}
	return m.DeployedCommits, nil
}

func stageReleaseDeployedCommits(ctx context.Context, client *http.Client, base string, m *Manifest, dir string) error {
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
	if err := validateReleaseDeployedCommits(a, data, m.Commit); err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(filepath.Join(dir, DeployedCommitsName), data, 0o600)
}

// InstallReleaseHistory publishes the staged history after confirmation, or installs the packaged fallback.
func InstallReleaseHistory(dir, staged, commit string, asset *File, logf func(string, ...any)) {
	if asset != nil {
		err := installReleaseDeployedCommits(dir, staged, commit, asset)
		if err == nil {
			return
		}
		logf("update: install %s: %v", DeployedCommitsName, err)
	}
	if err := InstallPackagedDeployedCommits(dir, commit); err != nil {
		logf("update: install packaged %s: %v", DeployedCommitsName, err)
	}
}

func installReleaseDeployedCommits(dir, staged, head string, a *File) error {
	data, err := readReleaseDeployedCommits(staged)
	if err != nil {
		return err
	}
	if err := validateReleaseDeployedCommits(a, data, head); err != nil {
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
