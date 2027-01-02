package node

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/node/iphoneport"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}
func cookieTestNode(t *testing.T) *Node {
	n, _ := testNode(t)
	n.dir, n.logger = filepath.Join(n.home, ".persona"), log.New(os.Stderr, "", 0)
	return n
}
func TestBuiltinProgramsAnswerLikeTheirOldNames(t *testing.T) {
	n := cookieTestNode(t)
	for _, c := range []struct {
		old, id, method string
		params          any
	}{
		{"computer.status", "cua", "status", map[string]any{}},
		{"computer.call", "cua", "call", map[string]any{"session": "s", "tool": "not_a_tool", "args": map[string]any{}}},
		{"computer.call", "cua", "call", map[string]any{"session": "s", "tool": "click", "args": "not an object"}},
		{"computer.inspect", "cua", "inspect", map[string]any{"backend": "cua", "session": false}},
		{"computer.nolock", "cua", "nolock", map[string]any{"on": false}},
		{"browser.status", "ego", "status", map[string]any{}},
		{"browser.call", "ego", "call", map[string]any{}},
		{"connector.list", "imessage", "connector.list", map[string]any{}},
		{"connector.chats", "imessage", "connector.chats", map[string]any{"id": "imessage", "limit": 5}},
		{"connector.changes", "imessage", "connector.changes", map[string]any{"id": "imessage"}},
	} {
		oldOut, oldErr := pluginCall(t, n, c.old, c.params)
		raw, _ := json.Marshal(c.params)
		newOut, newErr := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: proto.PluginNodeExtensionID(c.id), Method: c.method, Params: proto.PluginNodeCallParams(raw)})
		if oldErr != nil || newErr != nil {
			check(t, oldErr != nil && newErr != nil && oldErr.Error() == newErr.Error(), "%s: errors %v / %v", c.old, oldErr, newErr)
			continue
		}
		a, _ := json.Marshal(oldOut)
		b, _ := json.Marshal(newOut)
		check(t, sameIgnoringChecked(t, a, b), "%s: %s\n  plugin.node.call: %s", c.old, a, b)
	}
	_, err := pluginCall(t, n, "computer.nope", map[string]any{})
	check(t, err != nil && err.Error() == "unknown method computer.nope", "computer.nope: %v", err)
	_, err = pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "cua", Method: "nope"})
	wantErr := "unavailable"
	if computerport.Cua(moduleswitch.Set{}) != nil {
		wantErr = "unknown method"
	}
	check(t, err != nil && strings.Contains(err.Error(), wantErr), "cua nope: %v", err)
}
func sameIgnoringChecked(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y map[string]any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	delete(x, "checked")
	delete(y, "checked")
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}
func TestEveryOldNameIsABuiltinMethod(t *testing.T) {
	src, err := os.ReadFile("builtin.go")
	check(t, err == nil, "read builtin.go: %v", err)
	for _, row := range []struct{ prefix, id, methods string }{
		{"computer.", "cua", "status call inspect install grant cancel clipboard cursor nolock lock"},
		{"browser.", "ego", "status install open cancel call download_info download_chunk cookies.list cookies.import cookies.clear cookies.export"},
		{"", "imessage", "connector.list connector.chats connector.older connector.changes connector.search"},
	} {
		for _, method := range strings.Fields(row.methods) {
			name := row.prefix + method
			id, short := legacyBuiltinMethod(name)
			check(t, id == row.id && short == method && strings.Contains(string(src), `"`+method+`"`), "%s mapped to %q %q", name, id, short)
		}
	}
	for _, name := range []string{"iphone.status", "connector.call", "computer.nope", "browser.cookies"} {
		id, _ := legacyBuiltinMethod(name)
		check(t, id == "", "unexpected direct method %s", name)
	}
}
func TestBuiltinProgramsInInfoAndNeverAPackage(t *testing.T) {
	n, _ := pluginTestNode(t)
	check(t, slices.Equal(program.IDs(), []string{"cua", "ego", "imessage", "iphone"}), "builtin_programs %v", program.IDs())
	var want []string
	for _, p := range []struct {
		id string
		on bool
	}{
		{"cua", computerport.Cua(moduleswitch.Set{}) != nil}, {"ego", computerport.Browser(moduleswitch.Set{}) != nil},
		{"imessage", imessageport.Serve(moduleswitch.Set{}) != nil}, {"iphone", iphoneport.Get(moduleswitch.Set{}) != nil},
	} {
		if p.on {
			want = append(want, p.id)
		}
	}
	check(t, slices.Equal(builtinProgramsInfo(), want), "node.info's builtin_programs %v, want %v", builtinProgramsInfo(), want)
	for _, id := range program.IDs() {
		s := proto.PluginNodeStart{ID: proto.PluginNodeExtensionID(id), Version: "1.0.0", Command: "x", RPC: true, Keep: extension.KeepLease}
		if program.CanHandoff(id) {
			res, err := pluginCall(t, n, "plugin.node.start", s)
			st, _ := res.(proto.PluginNodeState)
			check(t, err == nil && st.State == program.StateMissing, "handoff id %s start: %v %+v", id, err, res)
			continue
		}
		_, err := pluginCall(t, n, "plugin.node.start", s)
		check(t, err != nil && strings.Contains(err.Error(), "built into"), "start %s: %v", id, err)
	}
	_, err := pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: []string{"cua", "ego"}})
	check(t, err == nil, "plugin.node.sync: %v", err)
	for _, id := range program.IDs() {
		_, err := os.Stat(filepath.Join(n.dir, program.DirName, id))
		check(t, os.IsNotExist(err), "%s has a directory: %v", id, err)
	}
	_, err = os.Stat(filepath.Join(n.dir, "plugins"))
	check(t, os.IsNotExist(err), "the hub's plugins directory was made: %v", err)
}
func TestRemoteBrowserCookieProfileRoutesToRemoteAdapter(t *testing.T) {
	n := cookieTestNode(t)
	raw := json.RawMessage(`{"profile":"bogus"}`)
	_, err := pluginCall(t, n, "browser.cookies.list", raw)
	check(t, err != nil && strings.Contains(err.Error(), "unknown profile"), "browser.cookies.list remote profile: %v", err)
	_, err = pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "ego", Method: "cookies.list", Params: proto.PluginNodeCallParams(raw)})
	check(t, err != nil && strings.Contains(err.Error(), "unknown profile"), "plugin.node.call remote profile: %v", err)
}
func TestLegacyBrowserCookiesExportRoutesRemoteProfileWithoutEgo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake browser script uses sh")
	}
	n := cookieTestNode(t)
	script := `#!/usr/bin/env bash
while IFS= read -r -d '' req <&3; do id=$(printf '%s' "$req" | sed -n 's/.*"id":\([0-9]*\).*/\1/p'); method=$(printf '%s' "$req" | sed -n 's/.*"method":"\([^"]*\)".*/\1/p'); case "$method" in Browser.getVersion) res='{"product":"Chrome/131.0"}' ;; Storage.getCookies) res='{"cookies":[{"name":"sid","value":"fake-s3cr3t","domain":".example.com","path":"/","expires":0,"session":true,"secure":true,"httpOnly":false,"sameSite":""}]}' ;; Target.getTargets) res='{"targetInfos":[]}' ;; *) res='{}' ;; esac; printf '{"id":%s,"result":%s}\0' "$id" "$res" >&4; [ "$method" = "Browser.close" ] && exit 0; done`
	bin := fakeexe.WriteMode(t, filepath.Join(t.TempDir(), "fake-chrome"), script, 0o755)
	t.Setenv("PERSONA_CHROME", bin)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	withFakeBrowserBridge(t, nil)
	raw, _ := json.Marshal(map[string]any{"profile": "remote_strict", "sites": []string{"example.com"}})
	out, err := n.legacyBuiltinCall(context.Background(), "browser.cookies.export", raw)
	check(t, err == nil, "remote export without ego: %v", err)
	exp, ok := out.(*proto.BrowserCookieExport)
	check(t, ok && exp.Profile == proto.BrowserCookieProfileRemoteStrict && len(exp.Cookies) == 1 && exp.Cookies[0].Value == "fake-s3cr3t", "remote export without ego = %#v", out)
	raw, _ = json.Marshal(map[string]any{"sites": []string{"example.com"}})
	_, err = n.legacyBuiltinCall(context.Background(), "browser.cookies.export", raw)
	check(t, err != nil && strings.Contains(err.Error(), "unavailable"), "assistant export without ego = %v, want unavailable", err)
}
