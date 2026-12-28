package codexhome

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

// resolvedTempDir is the form HooksPath returns: on Windows t.TempDir() can be an 8.3 short path.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGone(t *testing.T) {
	root := t.TempDir()
	home, file := filepath.Join(root, "home"), filepath.Join(root, "file")
	write(t, filepath.Join(home, "config.toml"), "")
	write(t, file, "")
	if Gone(home) {
		t.Error("an existing home is not gone")
	}
	for _, path := range []string{filepath.Join(root, "missing"), filepath.Join(root, "missing", ".codex"), file} {
		if !Gone(path) {
			t.Errorf("%s should be gone", path)
		}
	}
	symlink(t, home, filepath.Join(root, "link"))
	symlink(t, filepath.Join(root, "missing"), filepath.Join(root, "dangling"))
	if Gone(filepath.Join(root, "link")) || !Gone(filepath.Join(root, "dangling")) {
		t.Error("a symlink is gone exactly when its target is")
	}
}

func TestHooksPathNeverRecreatesARemovedHome(t *testing.T) {
	root := resolvedTempDir(t)
	home := filepath.Join(root, "home")
	write(t, filepath.Join(home, "config.toml"), "")
	if path, err := HooksPath(home, false); err != nil || path != filepath.Join(home, "hooks.json") {
		t.Fatalf("existing home: %q, %v", path, err)
	}
	if err := os.Rename(home, filepath.Join(root, "archived")); err != nil {
		t.Fatal(err)
	}
	if path, err := HooksPath(home, false); err != nil || path != "" {
		t.Fatalf("removed home: %q, %v", path, err)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("the removed home came back: %v", err)
	}
}

func TestHooksPathCreatesTheDefaultHome(t *testing.T) {
	root := resolvedTempDir(t)
	home := filepath.Join(root, ".codex")
	if path, err := HooksPath(home, true); err != nil || path != filepath.Join(home, "hooks.json") || Gone(home) {
		t.Fatalf("default home before Codex first runs: %q, %v", path, err)
	}
	blocked := filepath.Join(root, "file")
	write(t, blocked, "")
	if path, err := HooksPath(filepath.Join(blocked, ".codex"), true); err == nil || path != "" {
		t.Fatalf("a home that cannot be created: %q, %v", path, err)
	}
}

func TestHooksPathFollowsASymlinkedHooksFile(t *testing.T) {
	root := resolvedTempDir(t)
	home, shared := filepath.Join(root, "home"), filepath.Join(root, "shared", "hooks.json")
	write(t, filepath.Join(home, "config.toml"), "")
	write(t, shared, "{}")
	symlink(t, shared, filepath.Join(home, "hooks.json"))
	if path, err := HooksPath(home, false); err != nil || path != shared {
		t.Fatalf("want %s, got %q, %v", shared, path, err)
	}
}

func TestInstallOnChangeReachesAHomeCreatedLater(t *testing.T) {
	home := filepath.Join(t.TempDir(), "configured") // on the list before Codex first runs in it
	var calls [][]string
	install := func(homes []string) {
		calls = append(calls, homes)
		for _, h := range homes {
			if path, err := HooksPath(h, false); err == nil && path != "" {
				write(t, path, "{}")
			}
		}
	}
	installed := InstallOnChange(nil, []string{home}, Gone, install) // the node starts
	installed = InstallOnChange(installed, []string{home}, Gone, install)
	if err := os.Mkdir(home, 0o700); err != nil { // Codex runs there for the first time
		t.Fatal(err)
	}
	installed = InstallOnChange(installed, []string{home}, Gone, install)
	InstallOnChange(installed, []string{home}, Gone, install)
	if _, err := os.Stat(filepath.Join(home, "hooks.json")); err != nil || len(calls) != 1 || len(calls[0]) != 1 {
		t.Fatalf("hooks.json: %v; install calls %q, want one with the new home", err, calls)
	}
}

func TestSystemConfigIsCodexsOwn(t *testing.T) {
	// Codex reads %ProgramData%\OpenAI\Codex\config.toml on Windows, never the rooted Unix path.
	if want := map[bool]string{true: "", false: "/etc/codex/config.toml"}[runtime.GOOS == "windows"]; systemConfig != want {
		t.Fatalf("systemConfig = %q, want %q", systemConfig, want)
	}
}

func TestMayHoldLogin(t *testing.T) {
	previous := systemConfig
	t.Cleanup(func() { systemConfig = previous })
	for _, tc := range []struct {
		name, auth, config, system string
		authDir, authLink, want    bool
	}{
		{name: "auth.json", auth: "{}", want: true},
		{name: "auth.json symlink", authLink: true, want: true},
		{name: "auth.json is a directory", authDir: true},
		{name: "nothing"},
		{name: "keyring", config: `cli_auth_credentials_store = "keyring"`, want: true},
		{name: "auto", config: `cli_auth_credentials_store = 'auto'`, want: true},
		{name: "file", config: `cli_auth_credentials_store = "file"`},
		{name: "ephemeral", config: `cli_auth_credentials_store = "ephemeral"`},
		{name: "only in a profile", config: "[profiles.work]\ncli_auth_credentials_store = \"keyring\""},
		{name: "malformed config", config: `cli_auth_credentials_store = "keyring`},
		{name: "system keyring", system: `cli_auth_credentials_store = "keyring"`, want: true},
		{name: "home file over system keyring", config: `cli_auth_credentials_store = "file"`, system: `cli_auth_credentials_store = "keyring"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			switch {
			case tc.auth != "":
				write(t, filepath.Join(home, "auth.json"), tc.auth)
			case tc.authDir:
				if err := os.Mkdir(filepath.Join(home, "auth.json"), 0o700); err != nil {
					t.Fatal(err)
				}
			case tc.authLink:
				shared := filepath.Join(t.TempDir(), "auth.json")
				write(t, shared, "{}")
				symlink(t, shared, filepath.Join(home, "auth.json"))
			}
			if tc.config != "" {
				write(t, filepath.Join(home, "config.toml"), tc.config)
			}
			systemConfig = filepath.Join(t.TempDir(), "config.toml")
			if tc.system != "" {
				write(t, systemConfig, tc.system)
			}
			if got := MayHoldLogin(home); got != tc.want {
				t.Fatalf("MayHoldLogin = %v, want %v", got, tc.want)
			}
		})
	}
}
