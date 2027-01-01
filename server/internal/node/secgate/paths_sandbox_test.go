package secgate_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	pathgate "github.com/nwverse/persona/server/internal/node/secgate/paths"
)

func realOf(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Everything the path guard calls a secret of the data directory, the sandbox closes too: they share the list
// (identity/secrets.go). The sandbox closes a few more things the path guard leaves (docs/server/agent-sandbox.md "Which
// files"), and neither touches a project's files below the data directory.
func TestAgentSandboxCoversPathGuard(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	profile, err := sandbox.DarwinAgent(sandbox.AgentPlan{DataDirs: []string{dir}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	real := realOf(t, dir)
	var res []*regexp.Regexp
	var subs []string
	block, _, _ := strings.Cut(profile, "(deny network-outbound")
	_, block, _ = strings.Cut(block, "(deny file-read* file-write*")
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimRight(strings.TrimSpace(line), ")")
		if r, ok := strings.CutPrefix(line, `(regex #"`); ok {
			res = append(res, regexp.MustCompile(strings.TrimSuffix(r, `"`)))
		} else if s, ok := strings.CutPrefix(line, "(subpath "); ok {
			p, err := strconv.Unquote(s)
			if err != nil {
				t.Fatal(line)
			}
			subs = append(subs, p)
		}
	}
	if len(res) == 0 || len(subs) == 0 {
		t.Fatalf("no rules in\n%s", profile)
	}
	closed := func(rel string) bool {
		p := real + "/" + rel
		for _, re := range res {
			if re.MatchString(p) {
				return true
			}
		}
		for _, s := range subs {
			if p == s || strings.HasPrefix(p, s+"/") {
				return true
			}
		}
		return false
	}
	both := []string{"secret.key", "secret.key.bak", "handles.key~", "launch.key", "hub.key-old", "hub.json", "hub.json.bak", "link.json",
		"tailcat.json", "tailcat-hub.json", "daemons.json", "manager.json", "apns.json", "apns.p8", "relay.json", "relay.secret",
		"relay-tunnel.token", "edge.token", "edge.secret", "edge.password", "edge.token.bak",
		"devices.json", "mail_accounts.json.1", "tls/hub.key", "tls/hub.crt", "tls/.tls-1", "link-tls/id.key",
		"docker/db-password",
		"launcher-settings/claude-x.json", "managers/m1/manager.json", "managers/m1/secret.key", "managers/m1/tls/hub.key",
		"extensions/data/notes/token", "extensions/data/notes/sub/session.json", "extensions/staging/uninstall-x-1/0/token",
		"plugins/notes/manifest.json", "plugins/data/notes/token", "node-plugins/notes/data/session.json"}
	neither := []string{"mcp.json", "claude-settings.json", "assistant/notes.md", "data/proj/link.json", "data/certs/dev.pem",
		"extensions/notes/manifest.json", "data/extensions/data/x",
		"data/talk.key", "bin/personad", "uploads/a.png", "runtime-packages/x/node_modules/y/index.js", "node.sock",
		"data/proj/edge.token"}
	sandboxOnly := []string{".hub.json.12345", "managers/m1/manager.log", "extensions/run/notes/proxy.sock", "run/hub-edge.sock"}
	for _, rel := range both {
		if !pathgate.DataSecret(rel) || !closed(rel) {
			t.Errorf("%s: path guard %v, sandbox %v; want both", rel, pathgate.DataSecret(rel), closed(rel))
		}
	}
	for _, rel := range neither {
		if pathgate.DataSecret(rel) || closed(rel) {
			t.Errorf("%s: path guard %v, sandbox %v; want neither", rel, pathgate.DataSecret(rel), closed(rel))
		}
	}
	for _, rel := range sandboxOnly {
		if pathgate.DataSecret(rel) || !closed(rel) {
			t.Errorf("%s: path guard %v, sandbox %v; want the sandbox only", rel, pathgate.DataSecret(rel), closed(rel))
		}
	}
}
