package nodebrowser

// Windows ego lite backend discovery, lifecycle jobs and desktop refusal. The seams are package variables so
// deterministic cross-OS tests can exercise the Windows paths on macOS and Linux CI without touching the host.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	windowsEgoWingetPackage = "CitroLabs.EgoLite"
	windowsEgoBinaryName    = "ego lite.exe"
	windowsEgoCLIName       = "ego-browser.exe"

	windowsMissingMessage          = "ego lite is not installed on this Windows computer"
	windowsAlreadyInstalledMessage = "ego lite is already installed"
	windowsDesktopLockedMessage    = "This Windows desktop is locked, so ego lite cannot run. Unlock the desktop on that computer, then try again"
	windowsDesktopAwayMessage      = "No one is logged in to this Windows desktop, so ego lite cannot run. Sign in to the desktop on that computer, then try again"
	windowsInstallStepMessage      = "Installing ego lite with winget"
	windowsWingetMissingMessage    = "winget is not available on this Windows computer. Install ego lite manually from https://lite.ego.app/ and finish its first-time setup, then check again"
	windowsInstallManualMessage    = "Could not install ego lite on Windows: %s. Install ego lite manually from https://lite.ego.app/ and finish its first-time setup, then check again"
	windowsOpenStepMessage         = "Opening ego lite on that Windows computer"
	windowsEgoBrowserMissingMsg    = "ego-browser is not installed on this Windows computer: install ego lite and finish its first-time setup first"
	windowsCookiesUnreadableMsg    = "Could not read ego sign-in data on this Windows computer. Try again; if it keeps failing, reopen ego lite on that computer"
	windowsSecretFillMessage       = "browser.call: op:// secret fill is not supported on Windows yet"
)

// Windows discovery and command seams. Tests replace them to run deterministic Windows cases on any host OS.
var (
	windowsGetenv       = os.Getenv
	windowsLookPath     = exec.LookPath
	windowsLstat        = os.Lstat
	windowsStat         = os.Stat
	windowsEvalSymlinks = filepath.EvalSymlinks
	windowsEgoVersion   = func() string { return "" }
	windowsDesktop      = platformWindowsDesktop
	windowsRunCommand   = defaultWindowsRunCommand
	windowsStartCommand = defaultWindowsStartCommand
)

func defaultWindowsRunCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

func defaultWindowsStartCommand(ctx context.Context, name string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// windowsEnvDir returns dir when the environment names an absolute directory; relative values fail closed.
func windowsEnvDir(name string) string {
	dir := strings.TrimSpace(windowsGetenv(name))
	if dir == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return ""
	}
	return filepath.Clean(dir)
}

func windowsProgramFilesDirs() []string {
	var out []string
	for _, name := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		if dir := windowsEnvDir(name); dir != "" && !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// windowsIsExecutableFileInfo mirrors doctor.IsExecutableFileInfo on Windows: a regular file is executable, with no
// POSIX execute-bit requirement on .exe files. Modules cannot import internal/node/machineops/doctor, so the
// predicate is kept here with the same Windows semantics.
func windowsIsExecutableFileInfo(st fs.FileInfo) bool {
	return st != nil && st.Mode().IsRegular()
}

func windowsExecutablePath(path string) bool {
	if path == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return false
	}
	st, err := windowsLstat(path)
	if err != nil {
		return false
	}
	if st.Mode()&os.ModeSymlink != 0 {
		real, evalErr := windowsEvalSymlinks(path)
		if evalErr != nil || !windowsWithinTrustedRoots(real) {
			return false
		}
		st, err = windowsStat(real)
		if err != nil {
			return false
		}
	}
	return windowsIsExecutableFileInfo(st)
}

func windowsWithinTrustedRoots(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	for _, name := range []string{"LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)"} {
		root := windowsEnvDir(name)
		if root == "" {
			continue
		}
		if localpath.Within(path, root) {
			return true
		}
		if realRoot, err := windowsEvalSymlinks(root); err == nil && localpath.Within(path, realRoot) {
			return true
		}
	}
	return false
}

func dedupePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

func windowsEgoBinaryCandidates() []string {
	var out []string
	if base := windowsEnvDir("LOCALAPPDATA"); base != "" {
		for _, dir := range []string{
			filepath.Join(base, "Programs", "ego lite"),
			filepath.Join(base, "Programs", "ego-lite"),
			filepath.Join(base, "ego lite"),
			filepath.Join(base, "Citro Labs", "ego lite"),
			filepath.Join(base, "Microsoft", "WinGet", "Links"),
		} {
			for _, name := range []string{windowsEgoBinaryName, "ego-lite.exe"} {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	for _, base := range windowsProgramFilesDirs() {
		for _, dir := range []string{
			filepath.Join(base, "ego lite"),
			filepath.Join(base, "Citro Labs", "ego lite"),
		} {
			for _, name := range []string{windowsEgoBinaryName, "ego-lite.exe"} {
				out = append(out, filepath.Join(dir, name))
			}
		}
	}
	return dedupePaths(out)
}

func windowsEgoBinCandidates() []string {
	var out []string
	if base := windowsEnvDir("LOCALAPPDATA"); base != "" {
		for _, dir := range []string{
			filepath.Join(base, "Programs", "ego lite"),
			filepath.Join(base, "Programs", "ego lite", "bin"),
			filepath.Join(base, "Programs", "ego lite", "resources", "bin"),
			filepath.Join(base, "ego lite"),
			filepath.Join(base, "ego-browser"),
			filepath.Join(base, "Citro Labs", "ego lite"),
			filepath.Join(base, "Microsoft", "WinGet", "Links"),
		} {
			out = append(out, filepath.Join(dir, windowsEgoCLIName))
		}
	}
	for _, base := range windowsProgramFilesDirs() {
		for _, dir := range []string{
			filepath.Join(base, "ego lite"),
			filepath.Join(base, "ego lite", "bin"),
			filepath.Join(base, "Citro Labs", "ego lite"),
		} {
			out = append(out, filepath.Join(dir, windowsEgoCLIName))
		}
	}
	if p, err := windowsLookPath(windowsEgoCLIName); err == nil && p != "" && filepath.IsAbs(p) {
		out = append(out, p)
	}
	return dedupePaths(out)
}

func windowsFirstExecutable(candidates []string) string {
	for _, candidate := range candidates {
		if strings.HasSuffix(strings.ToLower(filepath.Base(candidate)), ".exe") && windowsExecutablePath(candidate) {
			return candidate
		}
	}
	return ""
}

func windowsEgoBinary() string {
	return windowsFirstExecutable(windowsEgoBinaryCandidates())
}

func windowsEgoBin() string {
	return windowsFirstExecutable(windowsEgoBinCandidates())
}

func windowsEgoDataDir() string {
	base := windowsEnvDir("LOCALAPPDATA")
	if base == "" {
		return ""
	}
	return filepath.Join(base, "Citro Labs", "ego lite")
}

func windowsBrowserDownloadsDir() string {
	base := windowsEnvDir("LOCALAPPDATA")
	if base == "" {
		return ""
	}
	return filepath.Join(base, "Persona", "browser-downloads")
}

func windowsReservedDeviceName(name string) bool {
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " .")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// windowsSafeDownloadFilename rejects Windows drive-relative paths, alternate data streams, reserved device names
// and names Windows would normalize onto another file.
func windowsSafeDownloadFilename(filename string) bool {
	if strings.ContainsAny(filename, ":\\/") {
		return false
	}
	if strings.HasSuffix(filename, ".") || strings.HasSuffix(filename, " ") {
		return false
	}
	return !windowsReservedDeviceName(filename)
}

func windowsBrowserNote(b proto.Browser, probe string) string {
	switch {
	case !b.Installed:
		return windowsMissingMessage
	case !b.SetUp:
		return "ego lite first-time setup is not complete"
	case b.Desktop == "locked":
		return windowsDesktopLockedMessage
	case b.Desktop == "away":
		return windowsDesktopAwayMessage
	case probe != "":
		return probe
	case !b.Ready:
		return "ego-browser availability is not known yet"
	}
	return ""
}

func windowsStatus(ctx context.Context) proto.Browser {
	b := proto.Browser{}
	if windowsEgoBinary() != "" {
		b.Installed = true
		b.Version = windowsEgoVersion()
	}
	b.SetUp, b.Imported, b.Analytics = egoSetUp()
	b.Desktop = windowsDesktop(ctx)
	if b.Installed && b.SetUp && egoBin() != "" && b.Desktop == "active" {
		b.Ready, b.Note = probeEgo(ctx)
	}
	b.Note = windowsBrowserNote(b, b.Note)
	b.Job = egoJob.Current()
	return b
}

func windowsDesktopCallRefusal(state string) error {
	switch state {
	case "locked":
		return errors.New("cannot run the browser on Windows: this Windows desktop is locked. Unlock the desktop on that computer, then try again")
	case "away":
		return errors.New("cannot run the browser on Windows: no one is logged in to this Windows desktop. Sign in to the desktop on that computer, then try again")
	default:
		return errors.New("cannot run the browser on Windows: the Windows desktop is not available. Sign in and unlock the desktop on that computer, then try again")
	}
}

// installEgoWindows installs CitroLabs.EgoLite with winget using argv only, with an actionable manual fallback when
// winget is missing or fails.
func installEgoWindows(ctx context.Context, step func(string)) error {
	if windowsEgoBinary() != "" {
		return errors.New(windowsAlreadyInstalledMessage)
	}
	winget, err := windowsLookPath("winget")
	if err != nil || strings.TrimSpace(winget) == "" {
		return errors.New(windowsWingetMissingMessage)
	}
	step(windowsInstallStepMessage)
	out, err := windowsRunCommand(ctx, winget, "install", "--id", windowsEgoWingetPackage, "--exact", "--source", "winget")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		detail := osproc.OutputLine(string(out), 2)
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf(windowsInstallManualMessage, detail)
	}
	return nil
}

// openEgoWindows opens the installed ego lite executable with no arguments, refusing a locked or away desktop.
func openEgoWindows(ctx context.Context, step func(string)) error {
	bin := windowsEgoBinary()
	if bin == "" {
		return errors.New(windowsMissingMessage)
	}
	switch state := windowsDesktop(ctx); state {
	case "active":
	case "locked":
		return errors.New(windowsDesktopLockedMessage)
	default:
		return errors.New(windowsDesktopAwayMessage)
	}
	step(windowsOpenStepMessage)
	if err := windowsStartCommand(ctx, bin); err != nil {
		return fmt.Errorf("Could not open ego lite: %s", err.Error())
	}
	return nil
}
