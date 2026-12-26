package codexhome

// A home on the node's list can be one the user has since removed, and a home nobody signed in to has no account usage
// to read (#32066). These answers are what the node may do with a home it remembers.

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/pelletier/go-toml/v2"
)

// systemConfig is Codex's machine-wide config.toml, read when a home's own file leaves the credential store unset.
// Codex on Windows reads %ProgramData%\OpenAI\Codex\config.toml instead, so there is no fallback there: the rooted Unix
// path would resolve to C:\etc\codex\config.toml, which Codex never reads and any user may create.
var systemConfig = func() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	return "/etc/codex/config.toml"
}()

// Gone reports whether home no longer exists or is not a directory. A path that cannot be checked is not known to be
// gone.
func Gone(home string) bool {
	st, err := os.Stat(home)
	return os.IsNotExist(err) || err == nil && !st.IsDir()
}

// HooksPath is the file Persona's Codex hooks go to in home: hooks.json, or the file a hooks.json symlink points to.
// It is "" when home is gone, so installing hooks never brings back a home that was removed. With create a missing home
// is made first: the default home gets its hooks before Codex first runs.
func HooksPath(home string, create bool) (string, error) {
	if create {
		if err := os.MkdirAll(home, 0o700); err != nil {
			return "", err
		}
	} else if Gone(home) {
		return "", nil
	}
	path := filepath.Join(home, "hooks.json")
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return path, nil
}

// InstallOnChange calls install with the listed homes that are not gone when they differ from installed, and returns
// them for the next pass. Comparing the present homes, not the list, means a listed home that appears later is
// installed into on a later pass. gone answers for one home; callers on a loop pass a bounded check, so an offline
// mount cannot hold them up.
func InstallOnChange(installed, homes []string, gone func(string) bool, install func([]string)) []string {
	present := slices.DeleteFunc(slices.Clone(homes), gone)
	if !slices.Equal(installed, present) {
		install(present)
	}
	return present
}

// MayHoldLogin reports whether a Codex started in home can find a stored login, without reading it: auth.json is a
// regular file (a symlink to one counts), or Codex keeps the login in the system keyring, where no file shows it
// (cli_auth_credentials_store "keyring", or "auto", which uses the keyring when the system has one). Under "file",
// the default, and "ephemeral" a home without auth.json has no login.
func MayHoldLogin(home string) bool {
	if st, err := os.Stat(filepath.Join(home, "auth.json")); err == nil && st.Mode().IsRegular() {
		return true
	}
	store := credentialsStore(filepath.Join(home, "config.toml"))
	if store == "" && systemConfig != "" {
		store = credentialsStore(systemConfig)
	}
	return store == "keyring" || store == "auto"
}

// credentialsStore is the top-level cli_auth_credentials_store in the config.toml at path, or "" when the file, the
// key or a readable value is missing. Values pinned by requirements.toml or managed preferences are not read.
func credentialsStore(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var config struct {
		Store string `toml:"cli_auth_credentials_store"`
	}
	if toml.Unmarshal(data, &config) != nil {
		return ""
	}
	return config.Store
}
