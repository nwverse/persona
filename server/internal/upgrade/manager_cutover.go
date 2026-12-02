package upgrade

import (
	"encoding/hex"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/update"
)

type managerProgram struct {
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Commit      string `json:"commit"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
}

func (m managerProgram) valid() bool {
	digest, err := hex.DecodeString(m.SHA256)
	return filepath.IsAbs(m.Path) && err == nil && len(digest) == 32 && m.FromVersion != "" && m.ToVersion != "" && m.Commit != ""
}

// WithStandaloneManager binds the verified Manager executable and the versions needed by its backup manifest.
func (i SwitchIntent) WithStandaloneManager(fromVersion string, build update.Build, path, sha string) SwitchIntent {
	i.material.Manager = &managerProgram{path, sha, build.Commit, fromVersion, build.Version}
	return i
}

func (i SwitchIntent) ManagerProgramPath() string {
	if i.material.Manager == nil {
		return ""
	}
	return i.material.Manager.Path
}

func (i SwitchIntent) MatchesManagerProgram(build update.Build, path, sha string) bool {
	m := i.material.Manager
	return m != nil && m.Path == path && m.Commit == build.Commit && m.ToVersion == build.Version &&
		i.IsCutoverBuild(build.Number) && m.SHA256 == sha
}

func (i SwitchIntent) ManagerVersions() (from, to string) {
	return i.material.Manager.FromVersion, i.material.Manager.ToVersion
}
