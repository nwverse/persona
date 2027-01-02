package ccplugin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Every test here works in a temporary directory; none reads or writes the real home or claude config.

const testGlobalCmd = "/opt/persona/personad hook --persona-global"

// A settings.json shaped like one with other tools' hooks in it: a synchronous PermissionRequest hook, async reporters,
// an env block, tabs for indent, keys in an order a map would not keep.
const otherToolsSettings = `{
	"theme": "dark",
	"env": {
		"CLAUDE_CODE_PLUGIN_DIRS": "/tmp/other-tool-plugin",
		"HTTPS_PROXY": "http://127.0.0.1:1"
	},
	"hooks": {
		"Stop": [
			{"hooks": [{"type": "command", "command": "other-tool report", "async": true}]}
		],
		"PermissionRequest": [
			{"matcher": "*", "hooks": [{"type": "command", "command": "other-tool approve && echo <ok>", "timeout": 10}]}
		]
	},
	"permissions": {"allow": ["Bash(ls:*)"]},
	"model": "opus"
}
`

func seedSettings(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
		// WriteFile applies the umask; the mode an install must keep is 0640 under any umask.
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func parseSettings(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return m
}

func settingsBackups(t *testing.T, path string) []string {
	t.Helper()
	m, _ := filepath.Glob(path + ".persona-bak-*")
	return m
}

func TestInstallKeepsEverythingElseAndNeverBlocks(t *testing.T) {
	path := seedSettings(t, otherToolsSettings)
	changed, err := installGlobalHooks(path, testGlobalCmd)
	if err != nil || !changed {
		t.Fatalf("install = %v, %v", changed, err)
	}
	got, _ := os.ReadFile(path)
	s := parseSettings(t, got)
	hooks := s["hooks"].(map[string]any)

	// Everything that was there is still there, unchanged.
	orig := parseSettings(t, []byte(otherToolsSettings))
	for _, k := range []string{"theme", "env", "permissions", "model"} {
		if a, b := jsonString(t, orig[k]), jsonString(t, s[k]); a != b {
			t.Errorf("%s changed: %s -> %s", k, a, b)
		}
	}
	perm := hooks["PermissionRequest"].([]any)
	if len(perm) != 1 || perm[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["command"] != "other-tool approve && echo <ok>" {
		t.Errorf("another tool's PermissionRequest hook was touched: %v", perm)
	}
	if stop := hooks["Stop"].([]any); len(stop) != 2 || !strings.Contains(jsonString(t, stop[0]), "other-tool report") {
		t.Errorf("Stop = %v: the other tool's group first, ours after it", stop)
	}

	// Ours: report only. Every one is async with a short timeout, and no event that could hold an approval is added.
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "PreToolUse", "PostToolUse"} {
		for _, g := range hooks[ev].([]any) {
			for _, h := range g.(map[string]any)["hooks"].([]any) {
				e := h.(map[string]any)
				if e["command"] != testGlobalCmd {
					continue
				}
				if e["async"] != true || e["timeout"].(float64) > 10 {
					t.Errorf("%s: %v is not async with a short timeout", ev, e)
				}
			}
		}
	}
	if len(perm) != 1 || hooks["Elicitation"] != nil {
		t.Errorf("a blocking event was added: PermissionRequest %v, Elicitation %v", perm, hooks["Elicitation"])
	}
	for _, ev := range []string{"PreToolUse", "PostToolUse"} {
		var matchers []string
		for _, g := range hooks[ev].([]any) {
			matchers = append(matchers, g.(map[string]any)["matcher"].(string))
		}
		if strings.Join(matchers, ",") != "AskUserQuestion,ExitPlanMode" {
			t.Errorf("%s matchers = %v", ev, matchers)
		}
	}

	// Layout: the tab indent, the key order, the trailing newline and the mode are the file's own; & and < are not escaped.
	text := string(got)
	if !strings.Contains(text, "\n\t\"theme\": \"dark\",\n\t\"env\"") || !strings.HasSuffix(text, "}\n") {
		t.Errorf("layout not kept:\n%s", text)
	}
	if !strings.Contains(text, "other-tool approve && echo <ok>") || strings.Contains(text, "\\u0026") {
		t.Errorf("html escaped:\n%s", text)
	}
	if strings.Index(text, `"theme"`) > strings.Index(text, `"env"`) || strings.Index(text, `"hooks"`) > strings.Index(text, `"permissions"`) ||
		strings.Index(text, `"permissions"`) > strings.Index(text, `"model"`) {
		t.Errorf("top-level order changed:\n%s", text)
	}
	if st, _ := os.Stat(path); osproc.PosixFileMode && st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}

	// The old file was copied first.
	bk := settingsBackups(t, path)
	if len(bk) != 1 {
		t.Fatalf("backups = %v", bk)
	}
	if b, _ := os.ReadFile(bk[0]); string(b) != otherToolsSettings {
		t.Errorf("backup is not the original")
	}
}

func TestInstallTwiceChangesNothing(t *testing.T) {
	path := seedSettings(t, otherToolsSettings)
	if _, err := installGlobalHooks(path, testGlobalCmd); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	changed, err := installGlobalHooks(path, testGlobalCmd)
	if err != nil || changed {
		t.Fatalf("second install = %v, %v", changed, err)
	}
	if second, _ := os.ReadFile(path); !bytes.Equal(first, second) {
		t.Error("the file changed on a second install")
	}
	if n := len(settingsBackups(t, path)); n != 1 {
		t.Errorf("%d backups after two installs, want 1", n)
	}
	// Counted: one group of ours per event/matcher, not two.
	if c := strings.Count(string(readBack(t, path)), testGlobalCmd); c != len(globalHookEvents) {
		t.Errorf("%d entries, want %d", c, len(globalHookEvents))
	}
}

func readBack(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInstallReplacesEntriesWhenTheBinaryMoves(t *testing.T) {
	path := seedSettings(t, otherToolsSettings)
	if _, err := installGlobalHooks(path, "/old/personad hook "+nodeclient.GlobalHookFlag); err != nil {
		t.Fatal(err)
	}
	if changed, err := installGlobalHooks(path, testGlobalCmd); err != nil || !changed {
		t.Fatalf("install = %v, %v", changed, err)
	}
	text := string(readBack(t, path))
	if strings.Contains(text, "/old/personad") || strings.Count(text, testGlobalCmd) != len(globalHookEvents) {
		t.Errorf("old entries left or doubled:\n%s", text)
	}
}

func TestUninstallRemovesOnlyOurs(t *testing.T) {
	path := seedSettings(t, otherToolsSettings)
	if _, err := installGlobalHooks(path, testGlobalCmd); err != nil {
		t.Fatal(err)
	}
	changed, err := uninstallGlobalHooks(path)
	if err != nil || !changed {
		t.Fatalf("uninstall = %v, %v", changed, err)
	}
	after := parseSettings(t, readBack(t, path))
	if a, b := jsonString(t, parseSettings(t, []byte(otherToolsSettings))), jsonString(t, after); a != b {
		t.Errorf("not back to what it was:\n%s\n%s", a, b)
	}
	if strings.Contains(string(readBack(t, path)), nodeclient.GlobalHookFlag) {
		t.Error("an entry of ours is left")
	}
	// Nothing left to remove: no write, no backup.
	before := readBack(t, path)
	nb := len(settingsBackups(t, path))
	if changed, err := uninstallGlobalHooks(path); err != nil || changed {
		t.Fatalf("second uninstall = %v, %v", changed, err)
	}
	if !bytes.Equal(before, readBack(t, path)) || len(settingsBackups(t, path)) != nb {
		t.Error("an uninstall with nothing to remove wrote something")
	}
}

func TestUninstallWithoutOurEntriesLeavesTheFileAlone(t *testing.T) {
	odd := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]},   "a":1}`
	path := seedSettings(t, odd)
	if changed, err := uninstallGlobalHooks(path); err != nil || changed {
		t.Fatalf("uninstall = %v, %v", changed, err)
	}
	if string(readBack(t, path)) != odd || len(settingsBackups(t, path)) != 0 {
		t.Error("the file was rewritten though it had nothing of ours")
	}
}

func TestInstallIntoNewFileAndUninstallLeavesAnEmptyObject(t *testing.T) {
	path := seedSettings(t, "")
	if changed, err := installGlobalHooks(path, testGlobalCmd); err != nil || !changed {
		t.Fatalf("install = %v, %v", changed, err)
	}
	if len(settingsBackups(t, path)) != 0 {
		t.Error("a backup of a file that was not there")
	}
	if st, _ := os.Stat(path); osproc.PosixFileMode && st.Mode().Perm() != 0o600 {
		t.Errorf("new file mode = %v", st.Mode().Perm())
	}
	if _, err := uninstallGlobalHooks(path); err != nil {
		t.Fatal(err)
	}
	if got := parseSettings(t, readBack(t, path)); len(got) != 0 {
		t.Errorf("settings = %v, want {}", got)
	}
}

func TestMissingFileIsNotCreatedByUninstall(t *testing.T) {
	path := seedSettings(t, "")
	if changed, err := uninstallGlobalHooks(path); err != nil || changed {
		t.Fatalf("uninstall = %v, %v", changed, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("uninstall created the file")
	}
}

func TestBrokenSettingsAreLeftAlone(t *testing.T) {
	for name, content := range map[string]string{
		"not json":         `{"hooks": `,
		"not an object":    `["x"]`,
		"hooks not object": `{"hooks": ["x"]}`,
		"event not a list": `{"hooks": {"Stop": {"a": 1}}}`,
	} {
		path := seedSettings(t, content)
		if _, err := installGlobalHooks(path, testGlobalCmd); err == nil {
			t.Errorf("%s: install did not fail", name)
		}
		if string(readBack(t, path)) != content || len(settingsBackups(t, path)) != 0 {
			t.Errorf("%s: the file was touched", name)
		}
	}
}

func TestAHookOfTheUsersBesideOursStays(t *testing.T) {
	mixed := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"mine"},{"type":"command","command":"/p/personad hook --persona-global","async":true}]}]}}`
	path := seedSettings(t, mixed)
	if changed, err := uninstallGlobalHooks(path); err != nil || !changed {
		t.Fatalf("uninstall = %v, %v", changed, err)
	}
	text := string(readBack(t, path))
	if !strings.Contains(text, `"mine"`) || strings.Contains(text, nodeclient.GlobalHookFlag) {
		t.Errorf("settings = %s", text)
	}
}

func TestASymlinkedSettingsFileStaysASymlink(t *testing.T) {
	real := seedSettings(t, otherToolsSettings)
	dir := t.TempDir()
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here")
	}
	if _, err := installGlobalHooks(claude.ResolveSettingsFile(dir), testGlobalCmd); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced by a file")
	}
	if !strings.Contains(string(readBack(t, real)), nodeclient.GlobalHookFlag) {
		t.Error("the real file was not written")
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
