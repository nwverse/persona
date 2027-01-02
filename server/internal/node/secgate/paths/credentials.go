package paths

import (
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

// Agent runtimes keep their credentials in their own config directories, which a launcher may move: Claude Code in
// $CLAUDE_CONFIG_DIR (else ~/.claude), Codex in $CODEX_HOME (else ~/.codex). A launcher's gateway token also sits in the
// `env` of Claude Code's settings. The file guard refuses these files in every such directory the node knows, not only
// the default ones (#1959); the rest of the directory (projects, transcripts, sessions) stays readable.

// claudeSecretNames are the files of a Claude Code config directory that hold credentials.
var claudeSecretNames = []string{".credentials.json", "settings.json", "settings.local.json"}

// codexSecretNames are the files of a Codex home that hold credentials.
var codexSecretNames = []string{"auth.json"}

// agyCredentialNames are the files of an Antigravity CLI data directory that hold credentials or settings.
var agyCredentialNames = []string{agy.LegacyTokenFile, agy.UnifiedTokenFile, agy.UnifiedSessionFile, "settings.json"}

// AgentSecret says whether path (absolute, clean) is a credential of an agent config directory the node knows. It
// reads only what is already known (no process scan) and compares by name as written and by the directories' real
// paths, so a link to such a directory is refused as the directory is.
func (n Guard) AgentSecret(path string) bool {
	dir, base := filepath.Dir(path), fold(filepath.Base(path))
	claude, codex, agyDirs := n.configs.AgentConfigDirs()
	return secretIn(dir, base, claude, claudeSecretNames) ||
		secretIn(dir, base, codex, codexSecretNames) ||
		secretIn(dir, base, agyDirs, agyCredentialNames) ||
		n.managedAgyProfileSecret(path)
}

// managedAgyProfileSecret refuses the whole managed Antigravity profiles folder (~/.persona/agy-profiles), not only
// the profiles the registry still lists: a disabled profile or one deregistered without a purge leaves its OAuth
// token files on disk, so the rule matches the fixed home-relative folder instead of reading the registry. A link
// into the folder is refused too, because RealPath checks every resolved component with OffLimits.
func (n Guard) managedAgyProfileSecret(path string) bool {
	rel, ok := homeRel(fold(path), n.home)
	if !ok {
		return false
	}
	return identity.AgyManagedProfilePath(rel)
}

func secretIn(dir, base string, dirs, names []string) bool {
	if !slices.Contains(names, base) {
		return false
	}
	d := fold(dir)
	for _, c := range dirs {
		if fold(c) == d {
			return true
		}
		if real := localpath.EvalExistingPrefix(c); real != "" && fold(real) == d {
			return true
		}
	}
	return false
}

// CredentialNames gives the inbox policy its own copy of the protected file names.
func CredentialNames() (claude, codex []string) {
	return slices.Clone(claudeSecretNames), slices.Clone(codexSecretNames)
}
