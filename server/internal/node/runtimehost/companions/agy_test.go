package companions

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agytest"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProxySignature(t *testing.T) {
	env := []string{"no_proxy=" + netproxy.LoopbackNoProxy, "all_proxy=socks5h://127.0.0.1:1080", "NO_PROXY=" + netproxy.LoopbackNoProxy, "ALL_PROXY=socks5h://127.0.0.1:1080"}
	want := strings.Join([]string{
		"ALL_PROXY=socks5h://127.0.0.1:1080",
		"NO_PROXY=" + netproxy.LoopbackNoProxy,
		"all_proxy=socks5h://127.0.0.1:1080",
		"no_proxy=" + netproxy.LoopbackNoProxy,
	}, "\n")
	if got := signature(env); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
	env = nil
	if got := signature(env); got != "" {
		t.Fatalf("no proxy signature = %q", got)
	}
}

func TestAgyProxyChangeDebounce(t *testing.T) {
	for _, initial := range []string{"", "proxy-a"} {
		var change agy.ProxyChange
		other := "proxy-b"
		if initial != "" {
			other = "" // Removing the proxy must also debounce.
		}
		for _, probe := range []struct {
			sig  string
			want bool
		}{
			{initial, false}, {other, false}, {initial, false},
			{other, false}, {"proxy-c", false}, {other, false},
			{other, true}, {other, true}, {initial, false}, {other, false}, {other, true},
		} {
			if got := change.See(initial, probe.sig); got != probe.want {
				t.Fatalf("initial %q, probe %q: confirmed = %v, want %v", initial, probe.sig, got, probe.want)
			}
		}
	}
}

func TestAgyBridgeJSRuntimeRequiresSQLite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	writeFakeNode := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	noSQLite := writeFakeNode("node-20", "exit 1")
	t.Setenv("PERSONA_NODEJS", noSQLite)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	if js, err := (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context()); err == nil && js.Path() == noSQLite {
		t.Fatalf("accepted Node without node:sqlite: %+v", js)
	}

	withSQLite := writeFakeNode("node-22", "printf 22.14.0")
	t.Setenv("PERSONA_NODEJS", withSQLite)
	js, err := (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context())
	if err != nil || js.Path() != withSQLite {
		t.Fatalf("findAgyJSRuntime = %+v, %v; want %s", js, err, withSQLite)
	}
}

func TestAgyBridgeJSRuntimeDiscoversFnm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}

	home := t.TempDir()
	t.Setenv("PERSONA_NODEJS", "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)

	writeFnmNode := func(root, version, body string) string {
		p := filepath.Join(root, "node-versions", version, "installation", "bin", "node")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	defaultRoot := filepath.Join(home, ".local", "share", "fnm")
	_ = writeFnmNode(defaultRoot, "v18.20.8", "exit 1")
	v22 := writeFnmNode(defaultRoot, "v22.22.0", "printf 22.22.0")
	v24 := writeFnmNode(defaultRoot, "v24.13.0", "printf 24.13.0")

	js, err := (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context())
	if err != nil || js.Path() != v24 || versionOf(t, js) != "24.13.0" {
		t.Fatalf("findAgyJSRuntime default fnm = %+v, %v; want %s (24.13.0)", js, err, v24)
	}

	// Removing the newest version falls back to the older SQLite-capable version and skips v18.
	if err := os.Remove(v24); err != nil {
		t.Fatal(err)
	}
	js, err = (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context())
	if err != nil || js.Path() != v22 || versionOf(t, js) != "22.22.0" {
		t.Fatalf("findAgyJSRuntime fallback fnm = %+v, %v; want %s (22.22.0)", js, err, v22)
	}

	// Custom FNM_DIR takes precedence over default directories.
	customRoot := filepath.Join(t.TempDir(), "custom-fnm")
	t.Setenv("FNM_DIR", customRoot)
	customV24 := writeFnmNode(customRoot, "v24.2.0", "printf 24.2.0")
	js, err = (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context())
	if err != nil || js.Path() != customV24 || versionOf(t, js) != "24.2.0" {
		t.Fatalf("findAgyJSRuntime custom FNM_DIR = %+v, %v; want %s (24.2.0)", js, err, customV24)
	}

	// If no fnm version supports node:sqlite, findAgyJSRuntime reports the probe failure.
	t.Setenv("FNM_DIR", "")
	if err := os.Remove(v22); err != nil {
		t.Fatal(err)
	}
	if js, err := (&resources{Config: Config{distro: t.TempDir()}}).findJS(t.Context()); err == nil || !strings.Contains(err.Error(), "Node.js 22.5+") {
		t.Fatalf("findAgyJSRuntime without SQLite = %+v, %v; want Node.js 22.5+ error", js, err)
	}
}

func versionOf(t *testing.T, js light.JSRuntime) string {
	v, err := agyJSVersion(t.Context(), js)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAgyBridgeCommandPassesTheNodeProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	agytest.WriteCommandFixture(t, dir, agyPackage, map[string]string{
		"antigravity/package.json":  `{"type":"module"}`,
		"antigravity/companion.mjs": "console.log('ok')\n",
		"runtime-sdk/package.json":  `{"type":"module"}`,
		"runtime-sdk/index.js":      "export {}\n",
	})
	program := filepath.Join(dir, "home", ".persona", "bin", "persona-node")
	f := newFixture(t, filepath.Join(dir, "state", "runtime.sock"))
	p := NewAgyProgram(NewConfig(filepath.Join(dir, "state"), program, dir, "", nil, f.logger), f)
	cmd, err := p.Command(t.Context(), f.run, "/usr/local/bin/agy", "builtin-agy-1-1")
	if err != nil {
		t.Fatalf("agyBridgeCommand: %v", err)
	}
	i := slices.Index(cmd.Args, "--personad-bin")
	if i < 0 || i+1 >= len(cmd.Args) || cmd.Args[i+1] != program {
		t.Fatalf("cmd.Args %q: want --personad-bin %s", cmd.Args, program)
	}
}

func TestPackageDrainWakesOnlyForIdleBuiltin(t *testing.T) {
	f := newFixture(t, "runtime.sock")
	f.run.runners = pendingGeneration(t, 0)
	f.agy.enable(true)
	defer f.agy.enable(false)
	h := registerPeer(t, f.reg, nil, runtimewire.Hello{Runtime: agyRuntimeID, Instance: "inherited"})
	other := registerPeer(t, f.reg, nil, runtimewire.Hello{Runtime: "other", Instance: "inherited"})
	ext := registerPeer(t, f.reg, nil, runtimewire.Hello{Runtime: "agy-external", Instance: "other"})
	if f.agy.wakesDrain(h, false) || f.agy.wakesDrain(other, true) || f.agy.wakesDrain(ext, true) {
		t.Fatal("unrelated update woke a drain")
	}
	f.reg.SetSessions(h, []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}})
	if f.agy.wakesDrain(h, true) {
		t.Fatal("busy connection woke a drain")
	}
	f.reg.SetSessions(h, []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}})
	if !f.agy.wakesDrain(h, true) {
		t.Fatal("idle connection missed its wake")
	}
}
