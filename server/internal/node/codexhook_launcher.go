package node

import (
	"bytes"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

const (
	codexHookLauncherBase = "persona-codex-hook"
	codexHookTargetName   = "persona-codex-hook-target"
)

var codexHookAccountHome = func() string {
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

// The launcher path is part of Codex's trusted handler identity. Keep it independent of the running build; only the
// target file changes when a deployment does. The target is read by the launcher instead of embedded in its contents,
// so updating a build never rewrites a command or a running Windows batch file.
func codexHookLauncherName() string {
	if runtime.GOOS == "windows" {
		return codexHookLauncherBase + ".cmd"
	}
	return codexHookLauncherBase
}

func programExeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func codexHookLauncherScript() []byte {
	if runtime.GOOS == "windows" {
		return []byte("@echo off\r\n" +
			"setlocal\r\n" +
			"set \"PERSONA_CODEX_HOOK_TARGET=%~dp0" + codexHookTargetName + "\"\r\n" +
			"set /p PERSONA_CODEX_HOOK_BIN=<\"%PERSONA_CODEX_HOOK_TARGET%\"\r\n" +
			"if not defined PERSONA_CODEX_HOOK_BIN exit /b 1\r\n" +
			"\"%PERSONA_CODEX_HOOK_BIN%\" %*\r\n" +
			"exit /b %errorlevel%\r\n")
	}
	return []byte("#!/bin/sh\n" +
		"set -eu\n" +
		"target_file=$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)/" + codexHookTargetName + "\n" +
		"IFS= read -r PERSONA_CODEX_HOOK_BIN < \"$target_file\" || exit 1\n" +
		"exec \"$PERSONA_CODEX_HOOK_BIN\" \"$@\"\n")
}

// codexHookCommandLine installs or refreshes the stable launcher and returns its command. home and dir may use
// different spellings of the same linked home; the command always uses the preferred visible spelling.
func codexHookCommandLine(home, dir, bin string) (string, error) {
	home = codexHookPreferredHome(home)
	dir = codexHookVisiblePath(dir, home)
	bin = codexHookVisiblePath(bin, home)
	if dir == "" || bin == "" {
		return "", nil
	}
	nodeBin := filepath.Join(dir, "bin", "persona-node"+programExeSuffix())
	if st, err := os.Stat(nodeBin); err == nil && st.Mode().IsRegular() {
		bin = nodeBin
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return "", err
	}
	launcher := filepath.Join(binDir, codexHookLauncherName())
	if err := writeCodexHookFileIfChanged(launcher, codexHookLauncherScript(), 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(binDir, codexHookTargetName)
	if err := writeCodexHookFileIfChanged(target, []byte(bin+"\n"), 0o600); err != nil {
		return "", err
	}
	quote := shellQuote
	prefix := "exec "
	if runtime.GOOS == "windows" {
		quote = func(arg string) string { return `"` + arg + `"` }
		prefix = ""
	}
	return prefix + quote(launcher) + " " + CodexHookCommand + " " + nodeclient.HomeFlag + " " + quote(dir), nil
}

// codexHookPreferredHome chooses the account's visible home spelling. On computers whose /home/u links to another
// filesystem, a launcher started with the resolved path would otherwise change every generated command. Existing
// link spellings win over the resolved path, independently of the HOME value inherited by a particular process.
func codexHookPreferredHome(home string) string {
	if home == "" || !filepath.IsAbs(home) {
		return home
	}
	home = filepath.Clean(home)
	realHome, err := localpath.EvalPathLinks(home)
	if err != nil {
		return home
	}
	candidates := []string{home}
	if envHome, err := os.UserHomeDir(); err == nil && envHome != "" {
		candidates = append(candidates, envHome)
	}
	if accountHome := codexHookAccountHome(); accountHome != "" {
		candidates = append(candidates, accountHome)
	}
	if runtime.GOOS != "windows" {
		// The account database itself can name the resolved path while /home/<user> remains the visible link.
		candidates = append(candidates, filepath.Join(string(filepath.Separator), "home", filepath.Base(realHome)))
	}
	for _, candidate := range candidates {
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		candidate = filepath.Clean(candidate)
		real, err := localpath.EvalPathLinks(candidate)
		if err == nil && real == realHome && candidate != real {
			return candidate
		}
	}
	return home
}

// codexHookVisiblePath rewrites either spelling of home to the preferred one. Paths outside home and relative paths
// are left alone; an already visible path must not disappear just because homeSpelling only maps the resolved form.
func codexHookVisiblePath(path, home string) string {
	if path == "" || home == "" || !filepath.IsAbs(path) || !filepath.IsAbs(home) {
		return path
	}
	path, home = filepath.Clean(path), filepath.Clean(home)
	if path == home || strings.HasPrefix(path, home+string(filepath.Separator)) {
		return path
	}
	if visible := homeSpelling(path, home); visible != "" {
		return visible
	}
	return path
}

func writeCodexHookFileIfChanged(path string, body []byte, mode os.FileMode) error {
	st, err := os.Stat(path)
	if err == nil {
		current, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Equal(current, body) {
			if runtime.GOOS != "windows" && st.Mode().Perm() != mode {
				return os.Chmod(path, mode)
			}
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := writeFileAtomic(path, body); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, mode)
	}
	return nil
}
