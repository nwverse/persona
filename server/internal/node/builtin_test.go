package node

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/imessageport"
	"github.com/nwverse/persona/server/internal/node/iphoneport"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBuiltinProgramsAnswerLikeTheirOldNames(t *testing.T) {
	n, _ := testNode(t) // the old names go through handle's prelude: a node with its state
	n.dir, n.logger = filepath.Join(n.home, ".persona"), log.New(os.Stderr, "", 0)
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
		if (oldErr == nil) != (newErr == nil) || (oldErr != nil && oldErr.Error() != newErr.Error()) {
			t.Errorf("%s: errors %v / %v", c.old, oldErr, newErr)
			continue
		}
		if oldErr != nil {
			continue
		}
		a, _ := json.Marshal(oldOut)
		b, _ := json.Marshal(newOut)
		if !sameIgnoringChecked(t, a, b) {
			t.Errorf("%s: %s\n  plugin.node.call: %s", c.old, a, b)
		}
	}
	if _, err := pluginCall(t, n, "computer.nope", map[string]any{}); err == nil || err.Error() != "unknown method computer.nope" {
		t.Errorf("computer.nope: %v", err)
	}
	_, err := pluginCall(t, n, "plugin.node.call", proto.PluginNodeCall{ID: "cua", Method: "nope"})
	if computerport.Cua(moduleswitch.Set{}) != nil {
		if err == nil || !strings.Contains(err.Error(), "unknown method") {
			t.Errorf("cua nope: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("cua nope in a trimmed build: %v", err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ prefix, id, methods string }{
		{"computer.", "cua", "status call inspect install grant cancel clipboard cursor nolock lock"},
		{"browser.", "ego", "status install open cancel call download_info download_chunk cookies.list cookies.import cookies.clear"},
		{"", "imessage", "connector.list connector.chats connector.older connector.changes connector.search"},
	} {
		for _, method := range strings.Fields(row.methods) {
			name := row.prefix + method
			id, short := legacyBuiltinMethod(name)
			if id != row.id || short != method || !strings.Contains(string(src), `"`+method+`"`) {
				t.Errorf("%s mapped to %q %q", name, id, short)
			}
		}
	}
	for _, name := range []string{"iphone.status", "connector.call", "computer.nope", "browser.cookies"} {
		if id, _ := legacyBuiltinMethod(name); id != "" {
			t.Errorf("unexpected direct method %s", name)
		}
	}
}
func TestBuiltinProgramsInInfoAndNeverAPackage(t *testing.T) {
	n, _ := pluginTestNode(t)
	if !slices.Equal(program.IDs(), []string{"cua", "ego", "imessage", "iphone"}) {
		t.Fatalf("builtin_programs %v", program.IDs())
	}
	var want []string
	if computerport.Cua(moduleswitch.Set{}) != nil {
		want = append(want, "cua")
	}
	if computerport.Browser(moduleswitch.Set{}) != nil {
		want = append(want, "ego")
	}
	if imessageport.Serve(moduleswitch.Set{}) != nil {
		want = append(want, "imessage")
	}
	if iphoneport.Get(moduleswitch.Set{}) != nil {
		want = append(want, "iphone")
	}
	if got := builtinProgramsInfo(); !slices.Equal(got, want) {
		t.Fatalf("node.info's builtin_programs %v, want %v", got, want)
	}
	for _, id := range program.IDs() {
		s := proto.PluginNodeStart{ID: proto.PluginNodeExtensionID(id), Version: "1.0.0", Command: "x", RPC: true, Keep: extension.KeepLease}
		if program.CanHandoff(id) {
			res, err := pluginCall(t, n, "plugin.node.start", s)
			st, _ := res.(proto.PluginNodeState)
			if err != nil || st.State != program.StateMissing {
				t.Errorf("handoff id %s start: %v %+v", id, err, res)
			}
			continue
		}
		if _, err := pluginCall(t, n, "plugin.node.start", s); err == nil || !strings.Contains(err.Error(), "built into") {
			t.Errorf("start %s: %v", id, err)
		}
	}
	if _, err := pluginCall(t, n, "plugin.node.sync", proto.PluginNodeSync{Programs: []proto.PluginNodeProgram{}, Installed: []string{"cua", "ego"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range program.IDs() {
		if _, err := os.Stat(filepath.Join(n.dir, program.DirName, id)); !os.IsNotExist(err) {
			t.Errorf("%s has a directory: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(n.dir, "plugins")); !os.IsNotExist(err) {
		t.Errorf("the hub's plugins directory was made: %v", err)
	}
}
func TestRemoteBrowserCookieProfileRoutesToRemoteAdapter(t *testing.T) {
	n, _ := testNode(t)
	n.dir, n.logger = filepath.Join(n.home, ".persona"), log.New(os.Stderr, "", 0)
	raw := json.RawMessage(`{"profile":"bogus"}`)
	calls := []struct {
		method string
		params any
	}{
		{"browser.cookies.list", raw},
		{"plugin.node.call", proto.PluginNodeCall{ID: "ego", Method: "cookies.list", Params: proto.PluginNodeCallParams(raw)}},
	}
	for _, c := range calls {
		if _, err := pluginCall(t, n, c.method, c.params); err == nil || !strings.Contains(err.Error(), "unknown profile") {
			t.Fatalf("%s remote profile: %v", c.method, err)
		}
	}
}
