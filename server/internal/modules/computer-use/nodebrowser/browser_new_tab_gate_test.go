package nodebrowser

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/browsersite"
)

// newTabStart is how a task space's first tab is found: its address and what the browser says of its history.
type newTabStart struct {
	URL     string `json:"url"`
	History any    `json:"history"`
	Throws  bool   `json:"throws,omitempty"`
}

// newTabGate runs the wrapped script for one start after another in one Node process.
type newTabGate func(t *rapid.T, start newTabStart) (result map[string]any, touched bool)

func startNewTabGate(t *testing.T, script string) newTabGate {
	t.Helper()
	node, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is needed for the browser site guard harness")
	}
	path := filepath.Join(t.TempDir(), "wrapped.js")
	wrapped := browserScript("guard-test", script, false, false, false, "", "", "allowlist", []string{"https://allowed.example"})
	if err := os.WriteFile(path, []byte(wrapped), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(node, filepath.Join("testdata", "browser_new_tab_gate.mjs"), path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	lines := bufio.NewScanner(out)
	return func(t *rapid.T, start newTabStart) (map[string]any, bool) {
		if err := json.NewEncoder(in).Encode(start); err != nil {
			t.Fatal(err)
		}
		if !lines.Scan() {
			t.Fatalf("the harness stopped: %v", lines.Err())
		}
		var got struct {
			Result  map[string]any `json:"result"`
			Touched bool           `json:"touched"`
		}
		if err := json.Unmarshal(lines.Bytes(), &got); err != nil || got.Result == nil {
			t.Fatalf("no result: %v in %s", err, lines.Bytes())
		}
		return got.Result, got.Touched
	}
}

// drawNewTabURL draws the new tab page's addresses and what only looks like them: an edit away, longer, in another
// scheme or host, or another internal page. isNewTab is known from how it was drawn, except that an edit may undo
// itself.
func drawNewTabURL(t *rapid.T) (url string, isNewTab bool) {
	exact := []string{"chrome://newtab/", "chrome://new-tab-page/"}
	base := rapid.SampledFrom(exact).Draw(t, "base")
	switch rapid.SampledFrom([]string{"exact", "edit", "suffix", "scheme", "host", "other"}).Draw(t, "url kind") {
	case "exact":
		return base, true
	case "edit":
		at := rapid.IntRange(0, len(base)-1).Draw(t, "at")
		with := rapid.StringMatching(`[a-zA-Z0-9:/.?#@-]{0,2}`).Draw(t, "with")
		url = base[:at] + with + base[at+1:]
	case "suffix":
		url = base + rapid.StringMatching(`[a-z0-9/?#.=-]{1,8}`).Draw(t, "suffix")
	case "scheme":
		url = rapid.SampledFrom([]string{"https", "http", "file", "chrome-extension", "chrome-untrusted", "devtools", "data", "CHROME"}).Draw(t, "scheme") + base[len("chrome"):]
	case "host":
		url = "chrome://" + rapid.SampledFrom([]string{"new-tab-page.evil.example", "newtab.evil.example", "evil.example", "new-tab-page-third-party", "new-tab"}).Draw(t, "host") + "/"
	case "other":
		url = rapid.SampledFrom([]string{"chrome://settings/", "chrome://history/", "chrome://version/", "https://evil.example/", "about:srcdoc", "data:text/html,chrome://newtab/"}).Draw(t, "other")
	}
	return url, url == exact[0] || url == exact[1]
}

// drawHistory draws the browser's answer about the tab's history. oneEntry says it is a readable list of exactly one.
func drawHistory(t *rapid.T, url string) (start newTabStart, oneEntry bool) {
	start.URL = url
	if rapid.Bool().Draw(t, "readable") {
		n := rapid.OneOf(rapid.Just(1), rapid.IntRange(0, 6)).Draw(t, "entries")
		entries := make([]map[string]any, n)
		for i := range entries {
			entries[i] = map[string]any{"id": i, "url": rapid.SampledFrom([]string{url, "https://evil.example/", "about:blank"}).Draw(t, fmt.Sprint("entry ", i))}
		}
		start.History = map[string]any{"currentIndex": rapid.IntRange(-1, 7).Draw(t, "current"), "entries": entries}
		return start, n == 1
	}
	if start.Throws = rapid.Bool().Draw(t, "throws"); !start.Throws {
		start.History = rapid.SampledFrom([]any{nil, map[string]any{}, map[string]any{"entries": nil}, map[string]any{"entries": "x"},
			map[string]any{"entries": map[string]any{"length": 1}}, map[string]any{"entries": 1}, []any{1}, "x"}).Draw(t, "unreadable")
	}
	return start, false
}

// TestBrowserNewTabGateProperty holds the gate to one rule for any start: the script runs, from about:blank, if and only
// if the tab is on the new tab page and a readable history has exactly that one entry. Anything else is refused before
// the script runs, and no start lets a script touch the internal page or reach an undeclared site. The fixed cases are
// in TestBrowserScriptStartsFromAnUnusedNewTabPage; a failing example found here belongs there.
func TestBrowserNewTabGateProperty(t *testing.T) {
	run := startNewTabGate(t, `await page.evaluate(() => 1); return await page.url();`)
	leave := startNewTabGate(t, `await page.evaluate(() => 1); await page.goto("https://evil.example/"); return "left";`)
	rapid.Check(t, func(t *rapid.T) {
		url, isNewTab := drawNewTabURL(t)
		start, oneEntry := drawHistory(t, url)
		result, touched := run(t, start)
		if touched {
			t.Fatalf("%+v: a script ran on the internal page", start)
		}
		if isNewTab && oneEntry {
			if result["value"] != "about:blank" || result["code"] != nil {
				t.Fatalf("%+v: %v, want the script run from about:blank", start, result)
			}
		} else if result["code"] != browsersite.CodeDenied || result["value"] != nil {
			t.Fatalf("%+v: %v, want it refused before the script runs", start, result)
		}
		if result, touched = leave(t, start); touched || result["code"] != browsersite.CodeDenied || result["value"] != nil {
			t.Fatalf("%+v, then an undeclared site: %v, want it refused", start, result)
		}
	})
}
