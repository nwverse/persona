package updateprogram

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

// deployedHistoryTimeout bounds the download of the optional deployed-commits
// sidecar, matching the request limit the Hub uses for release fetches.
const deployedHistoryTimeout = 30 * time.Second

// deployedHistoryDir resolves the directory holding deployed-commits.txt: the
// Hub's configured state directory, or the parent of the update directory when
// no state directory is configured.
func deployedHistoryDir(configDir, updateDir string) string {
	if configDir != "" {
		return configDir
	}
	return filepath.Dir(updateDir)
}

// StageDeployedHistory downloads and verifies the optional release history into
// the staged directory. A missing, stale or invalid asset is logged and yields
// nil so the update still installs; the caller keeps the descriptor on the
// pending record for confirmation.
func StageDeployedHistory(ctx context.Context, client *http.Client, release *update.Published, staged string,
	source func() (string, error), logf func(string, ...any)) *update.File {
	history, err := update.StageReleaseHistory(ctx, client, release, staged, deployedHistoryTimeout, source)
	if err != nil {
		logf("update: %s: %v", update.DeployedCommitsName, err)
		return nil
	}
	return history
}

// StageHubDeployedHistory resolves the release base through the Hub's source
// selector and stages the history, so the hub root package only wires one call.
func StageHubDeployedHistory(ctx context.Context, client *http.Client, release *update.Published, staged string,
	resolveSource func(*update.Manifest) (Source, error), logf func(string, ...any)) *update.File {
	return StageDeployedHistory(ctx, client, release, staged, func() (string, error) {
		src, err := resolveSource(release.Manifest)
		return src.URL, err
	}, logf)
}

// InstallDeployedHistory publishes the confirmed release history next to the
// running Hub, falling back to the history embedded in this build when the
// pending record carries no verified asset.
func InstallDeployedHistory(configDir, updateDir, stagedDir, commit string, asset *update.File, logf func(string, ...any)) {
	update.InstallReleaseHistory(deployedHistoryDir(configDir, updateDir), stagedDir, commit, asset, logf)
}

// StartupHistoryAndPrune installs the embedded fallback history when no update is confirmed and prunes downloads
// other than the one still running (keep 0 at startup).
func StartupHistoryAndPrune(configDir, updateDir, commit string, keep int64, remove func(string), logf func(string, ...any)) {
	InstallDeployedHistory(configDir, updateDir, StagedDir(updateDir, 0), commit, nil, logf)
	PruneDownloads(updateDir, keep, remove, logf)
}
