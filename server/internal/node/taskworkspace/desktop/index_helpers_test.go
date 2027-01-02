package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
)

var testUUIDCounter atomic.Uint64

func newUUIDForTest(t *testing.T) string {
	t.Helper()
	n := testUUIDCounter.Add(1)
	return fmt.Sprintf("0d000000-0000-4000-8000-%012x", n)
}

func realPathOf(p string) string {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return real
}

func desktopEnvironmentID(profile, account, id string) string {
	return claudedesktop.EnvironmentID(profile, account, id)
}

func claudeDesktopIndexEmpty() claudedesktop.ClaudeDesktopIndex {
	return claudedesktop.ClaudeDesktopIndex{About: map[string]claudedesktop.ClaudeDesktopAbout{}}
}

func claudeDesktopIndexWithAbout(id, cwd string) claudedesktop.ClaudeDesktopIndex {
	return claudedesktop.ClaudeDesktopIndex{
		About: map[string]claudedesktop.ClaudeDesktopAbout{id: {Cwd: cwd}},
	}
}

func claudeDesktopIndexWithEnvironment(id, home, environment string) claudedesktop.ClaudeDesktopIndex {
	return claudedesktop.ClaudeDesktopIndex{
		About: map[string]claudedesktop.ClaudeDesktopAbout{
			id: {Cwd: home, Environment: environment},
		},
		Environments: map[string]claudedesktop.ClaudeDesktopEnvironment{
			environment: {Name: "Saved environment", Cwd: home},
		},
	}
}

func aboutWithCwd(cwd string) claudedesktop.ClaudeDesktopAbout {
	return claudedesktop.ClaudeDesktopAbout{Cwd: cwd}
}

func readIndex(home string) claudedesktop.ClaudeDesktopIndex {
	return claudedesktop.ReadIndex(home)
}

func writeDesktopEntry(t *testing.T, appDir, name, transcript string, archived bool, prior []string, extra string) string {
	t.Helper()
	dir := filepath.Join(appDir, "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	priorJSON, _ := json.Marshal(prior)
	body := `{"sessionId":"local_` + name + `","cliSessionId":"` + transcript +
		`","isArchived":` + strconvFormatBool(archived) + `,"priorCliSessionIds":` + string(priorJSON) +
		`,"title":"t","cwd":"/src/app"` + extra + `}`
	p := filepath.Join(dir, "local_"+name+".json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func strconvFormatBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}
