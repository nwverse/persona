// Package browserhost holds the reusable browser-process helpers shared by the node's headless preview browser
// (server/internal/node/preview/local) and the Linux loopback Chromium CDP browser
// (server/internal/modules/computer-use/nodebrowser): headless Chromium discovery, private per-policy browser
// profiles checked with os.Lstat, and the authenticated loopback policy proxy that enforces the SSRF, metadata and
// private-network rules on every browser connection.
//
//persona:layer application
package browserhost

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// BrowserEnv names a browser to use instead of looking for one.
const BrowserEnv = "PERSONA_CHROME"

// ErrNoBrowser reports that this computer has no browser to run.
var ErrNoBrowser = errors.New("no Chrome, Chromium, Edge or Brave on this computer")

// BrowserBin is a browser program found on this computer.
type BrowserBin struct {
	name string // as people know it: "Google Chrome", "Chromium"...
	path string
}

// NewBrowserBin builds a BrowserBin from a display name and executable path.
func NewBrowserBin(name, path string) BrowserBin { return BrowserBin{name: name, path: path} }

// Name is the browser's name as people know it.
func (b BrowserBin) Name() string { return b.name }

// Path is the executable path.
func (b BrowserBin) Path() string { return b.path }

// BrowserCandidates lists the places a browser is looked for, in order of preference.
func BrowserCandidates() []BrowserBin {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		var out []BrowserBin
		for _, dir := range []string{"/Applications", filepath.Join(home, "Applications")} {
			for _, b := range []BrowserBin{
				{"Google Chrome", "Google Chrome.app/Contents/MacOS/Google Chrome"},
				{"Chromium", "Chromium.app/Contents/MacOS/Chromium"},
				{"Microsoft Edge", "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"},
				{"Brave", "Brave Browser.app/Contents/MacOS/Brave Browser"},
				{"Chrome for Testing", "Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"},
				{"Google Chrome Canary", "Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary"},
			} {
				out = append(out, BrowserBin{b.Name(), filepath.Join(dir, b.path)})
			}
		}
		return append(out, PlaywrightBrowsers(filepath.Join(home, "Library", "Caches", "ms-playwright"))...)
	case "linux":
		var out []BrowserBin
		for _, b := range []BrowserBin{
			{"Google Chrome", "google-chrome-stable"}, {"Google Chrome", "google-chrome"}, {"Chromium", "chromium"},
			{"Chromium", "chromium-browser"}, {"Microsoft Edge", "microsoft-edge"}, {"Brave", "brave-browser"},
		} {
			if p, err := exec.LookPath(b.path); err == nil {
				out = append(out, BrowserBin{b.Name(), p})
			}
		}
		return append(out, PlaywrightBrowsers(filepath.Join(home, ".cache", "ms-playwright"))...)
	}
	return nil
}

// PlaywrightBrowsers are the Chromium builds Playwright downloaded under cache (a developer's computer often has
// one), newest first.
func PlaywrightBrowsers(cache string) []BrowserBin {
	dirs, _ := filepath.Glob(filepath.Join(cache, "chromium-*"))
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	var out []BrowserBin
	for _, d := range dirs {
		for _, rel := range []string{
			"chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
			"chrome-mac/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing",
			"chrome-mac/Chromium.app/Contents/MacOS/Chromium",
			"chrome-linux64/chrome", "chrome-linux/chrome",
		} {
			out = append(out, BrowserBin{"Chromium", filepath.Join(d, rel)})
		}
	}
	return out
}

// FindBrowser is the browser the node runs: PERSONA_CHROME when set, else the first candidate that is there.
func FindBrowser() (BrowserBin, error) {
	if p := strings.TrimSpace(os.Getenv(BrowserEnv)); p != "" {
		if Executable(p) {
			return BrowserBin{strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)), p}, nil
		}
		return BrowserBin{}, fmt.Errorf("%s=%s is not a program", BrowserEnv, p)
	}
	for _, b := range BrowserCandidates() {
		if Executable(b.path) {
			return b, nil
		}
	}
	return BrowserBin{}, ErrNoBrowser
}

// Executable reports whether p is a regular file this user may execute.
func Executable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}
