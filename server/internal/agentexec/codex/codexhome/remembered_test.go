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

func TestGone(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	write(t, filepath.Join(home, "config.toml"), "")
	if Gone(home) {
		t.Fatal("an existing home is not gone")
	}
	file := filepath.Join(root, "file")
	write(t, file, "")
	symlink(t, home, filepath.Join(root, "link"))
	symlink(t, filepath.Join(root, "missing"), filepath.Join(root, "dangling"))
	if Gone(filepath.Join(root, "link")) {
		t.Error("a symlink to a home is not gone")
	}
	for _, path := range []string{filepath.Join(root, "missing"), filepath.Join(root, "missing", ".codex"), file, filepath.Join(root, "dangling")} {
		if !Gone(path) {
			t.Errorf("%s should be gone", path)
		}
	}
}

func TestInstallOnChangeReachesAHomeCreatedLater(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".codex") // the default home before Codex first runs
	var calls [][]string
	install := func(homes []string) {
		calls = append(calls, homes)
		for _, h := range homes {
			if path, ok := HooksPath(h); ok {
				write(t, path, "{}")
			}
		}
	}
	installed := InstallOnChange(nil, []string{home}, Gone, install) // the node starts
	installed = InstallOnChange(installed, []string{home}, Gone, install)
	if err := os.Mkdir(home, 0o700); err != nil { // Codex runs for the first time
		t.Fatal(err)
	}
	installed = InstallOnChange(installed, []string{home}, Gone, install)
	InstallOnChange(installed, []string{home}, Gone, install)
	if _, err := os.Stat(filepath.Join(home, "hooks.json")); err != nil || len(calls) != 1 || len(calls[0]) != 1 {
		t.Fatalf("hooks.json: %v; install calls %q, want one with the new home", err, calls)
	}
}

func TestHooksPathNeverRecreatesARemovedHome(t *testing.T) {
	// The resolved form, as HooksPath returns it: on Windows t.TempDir() can be an 8.3 short path.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	write(t, filepath.Join(home, "config.toml"), "")
	if path, ok := HooksPath(home); !ok || path != filepath.Join(home, "hooks.json") {
		t.Fatalf("existing home: %q, %v", path, ok)
	}
	shared := filepath.Join(root, "shared", "hooks.json")
	write(t, shared, "{}")
	symlink(t, shared, filepath.Join(home, "hooks.json"))
	if path, ok := HooksPath(home); !ok || path != shared {
		t.Fatalf("a hooks.json symlink should resolve to %s, got %q, %v", shared, path, ok)
	}
	if err := os.Rename(home, filepath.Join(root, "archived")); err != nil {
		t.Fatal(err)
	}
	if path, ok := HooksPath(home); ok || path != "" {
		t.Fatalf("removed home: %q, %v", path, ok)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("the removed home came back: %v", err)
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
		{name: "auto", config: `cli_auth_credentials_store = "auto"`, want: true},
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
