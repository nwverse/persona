package updateprogram

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/update"
)

var deployedCommitsDownloadTimeout = 10 * time.Second

// PublishConfirmedNodes publishes the confirmed build's packages where Redeploy and standalone Managers can find
// them. The builds of version from that carry no version file go aside first, whether node updates are on or off:
// only the release's own builds may pass for the hub's version (#1825; a platform the release does not carry, #12958).
func PublishConfirmedNodes(p update.Pending, dir, version string, build update.Build, enabled func() bool, logf func(string, ...any)) error {
	staged, from := p.Nodes, p.FromVersion
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logf("update: inspect node binary directory: %v", err)
		return err
	}
	// A release publisher owns this pointer and both immutable release trees.
	// Only it may activate packages after the hub is confirmed healthy.
	managed := info != nil && info.Mode()&os.ModeSymlink != 0
	dev := p.Development != nil
	if dev && managed {
		return errors.New("development package directory changed to a managed pointer")
	}
	if !enabled() && !dev {
		if !managed && from != "" && from != version {
			if moved, _ := SetAsideOldNodes(dir); len(moved) > 0 {
				logf("update: node builds of %s set aside (node updates are off, Redeploy fetches %s): %s",
					from, version, strings.Join(moved, ", "))
			}
		}
		return nil
	}
	if dev && from != "" && from != version && p.Development.BackupID != "" {
		// A saved version may cover fewer platforms. Keep other usable
		// packages, explicitly labelled with their pre-rollback version.
		if err := LabelUnstagedNodes(dir, staged, from); err != nil {
			return err
		}
	}
	setAside := !managed && from != "" && from != version && (!dev || p.Development.BackupID == "")
	if setAside {
		// Before the package index names the new version: it tells the builds published here from the owner's.
		if err := unlabelPublishedNodes(dir, version); err != nil {
			return err
		}
	}
	if staged != "" && !managed {
		build.Version = version
		if err := update.PublishPackages(staged, dir, build, p.HubPreflight); err != nil {
			return err
		}
	}
	if setAside {
		// Canonical replacements are already labelled. Set aside unlabelled
		// packages for platforms this build did not supply.
		if _, err := SetAsideOldNodes(dir); err != nil {
			return err
		}
	}
	return nil
}

// InstallConfirmedDeployedCommits atomically installs the staged deployed-commits manifest for the confirmed build
// into the hub's runtime data directory when it matches both expectedSHA256 and the running commit. Failures are
// logged and never block update confirmation.
func InstallConfirmedDeployedCommits(staged, expectedSHA256, configDir, updateDir, version, commit string, logf func(string, ...any)) {
	if staged == "" {
		return
	}
	head := update.DeployedHead(version, commit)
	if head == "" {
		return
	}
	dir := configDir
	if dir == "" {
		dir = filepath.Dir(updateDir)
	}
	dest := filepath.Join(dir, update.DeployedCommitsName)
	if err := update.InstallDeployedCommits(staged, dest, head, expectedSHA256); err != nil {
		logf("update: install %s: %v", update.DeployedCommitsName, err)
	}
}

// BackfillConfirmedDeployedCommits fetches and verifies deployed-commits.txt for a confirmed release upgrade prepared
// by an older Hub whose pending.json had no deployed_commits field. It runs with a short independent timeout, skips
// non-release builds or installations that already have matching history, and fails open without blocking confirmation.
func BackfillConfirmedDeployedCommits(ctx context.Context, client *http.Client, resolveSource func(*update.Manifest) (Source, error), configDir, updateDir, version string, build update.Build, logf func(string, ...any)) {
	ver := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if client == nil || resolveSource == nil || build.Channel != update.Release || ver == "" {
		return
	}
	commit := strings.TrimSpace(build.Commit)
	if !update.IsFullCommitSHA(commit) {
		return
	}
	dir := configDir
	if dir == "" {
		dir = filepath.Dir(updateDir)
	}
	var existing update.DeploymentFiles
	if existing.For(commit, update.DeployedCommitPaths(dir)) != nil {
		return
	}
	m := &update.Manifest{
		Version: ver,
		Build:   build.Number,
		Commit:  commit,
		Channel: update.ChannelForVersion(ver),
		Edition: build.Edition.Marker(),
	}
	src, err := resolveSource(m)
	if err != nil || strings.TrimSpace(src.URL) == "" {
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, deployedCommitsDownloadTimeout)
	defer cancel()
	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		logf("update: backfill %s staging dir: %v", update.DeployedCommitsName, err)
		return
	}
	tmpDir, err := os.MkdirTemp(updateDir, ".deployed-commits-*")
	if err != nil {
		logf("update: backfill %s temp dir: %v", update.DeployedCommitsName, err)
		return
	}
	defer os.RemoveAll(tmpDir)
	staged, digest, err := update.DownloadDeployedCommits(fetchCtx, client, src.URL, m, tmpDir)
	if err != nil {
		if !update.IsNotFound(err) {
			logf("update: backfill %s (continuing without release history): %v", update.DeployedCommitsName, err)
		}
		return
	}
	dest := filepath.Join(dir, update.DeployedCommitsName)
	if err := update.InstallDeployedCommits(staged, dest, commit, digest); err != nil {
		logf("update: install backfilled %s: %v", update.DeployedCommitsName, err)
	}
}

// PruneDeployedCommits removes deployment commit manifests left by builds this installation has replaced. configDir
// is the runtime directory; when empty the update directory's parent is used as before.
func PruneDeployedCommits(configDir, updateDir, version, commit, target string, logf func(string, ...any)) {
	head := update.DeployedHead(version, commit)
	if head == "" {
		return
	}
	dir := configDir
	if dir == "" {
		dir = filepath.Dir(updateDir)
	}
	paths := update.DeployedCommitPaths(dir)
	if target != "" {
		targetManifest := filepath.Join(filepath.Dir(target), update.DeployedCommitsName)
		if !contains(paths, targetManifest) {
			paths = append(paths, targetManifest)
		}
	}
	removed, err := update.PruneStaleDeployedCommits(paths, head)
	short := head
	if len(short) > 12 {
		short = short[:12]
	}
	for _, path := range removed {
		logf("update: removed stale %s (running %s)", path, short)
	}
	if err != nil {
		logf("update: prune stale %s: %v", update.DeployedCommitsName, err)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// DevelopmentPackageStore is where the packages of confirmed development builds are kept.
func DevelopmentPackageStore(dir string) string { return filepath.Join(dir, "development-packages") }

// PublishDevelopmentPackages keeps the packages of the confirmed development build p, and those of the build before it,
// where managers download them.
func PublishDevelopmentPackages(dir string, p update.Pending) error {
	t := devicewire.DevelopmentBuild(p.Development.Commit, p.ToVersion, p.ToBuild)
	if !t.Valid() {
		return nil
	}
	src := filepath.Join(StagedDir(dir, p.ToBuild), "packages")
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		// A transaction prepared by an older Hub had no hosted packages. The
		// confirmed identity still permits an exact source build on a manager.
		return nil
	}
	root := DevelopmentPackageStore(dir)
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dest := filepath.Join(root, t.Version)
	if _, err := os.Stat(dest); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(src, dest); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if d.IsDir() && d.Name() != t.Version && d.Name() != p.FromVersion && strings.HasPrefix(d.Name(), "web-dev-") {
			if err := os.RemoveAll(filepath.Join(root, d.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
