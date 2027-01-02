package approval

import (
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type localSessions struct{}

func (localSessions) RemoteSession(string) bool { return false }
func (localSessions) TaintConfirms(string) bool { return false }
func (localSessions) ApproveLarkCLI(http.ResponseWriter, *http.Request, string, bool, bool) {
	panic("unexpected CLI approval")
}
func (localSessions) Peer() *rpc.Peer { return nil }
func (localSessions) PublishCommandPolicy(execpolicy.Snapshot, bool) {
	panic("unexpected policy refresh")
}

func exampleGate() proto.CommandGate {
	return proto.CommandGate{Command: "ex", Script: "example/scripts/ex.sh", BaseEnv: "EXAMPLE_BASE", Env: map[string]string{"EXAMPLE_BASE": "http://127.0.0.1:18000", "EXAMPLE_TOKEN": "test-token"}, AllowedEnv: []string{"EXAMPLE_ACCOUNT", "EX_TIMEOUT"}}
}

func testLaunch(t *testing.T, cfg proto.AssistantLark) Launch {
	t.Helper()
	var g larkgate.Connection
	g.Policy().Publish(g.Policy().Snapshot(), cfg, time.Now())
	logger := log.New(io.Discard, "", 0)
	link := g.Bind(localSessions{}, localSessions{}, nil, true, logger)
	t.Cleanup(link.Proxy().Close)
	return NewLaunch(link, g.Lookup(nil), "", t.TempDir()).WithSkills(&tools.Preparations{}, logger, func(string, string) (string, bool) { return "", false })
}

func TestAssistantLarkAccountEnvironment(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	launch := testLaunch(t, proto.AssistantLark{
		CLI: &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "lark-cli"), Profile: "work"},
		Gates: []proto.CommandGate{func() proto.CommandGate {
			g := exampleGate()
			g.Env["EXAMPLE_ACCOUNT"] = "2"
			return g
		}()},
	})
	cwd := t.TempDir()
	skill := filepath.Join(cwd, ".claude", "skills", "example", "scripts")
	_ = os.MkdirAll(skill, 0o755)
	_ = os.WriteFile(filepath.Join(skill, "ex.sh"), []byte("#!/bin/bash\n"), 0o755)
	env, release := launch.Process(cwd, "")
	defer release()
	if !slices.Contains(env, "EXAMPLE_ACCOUNT=2") || !slices.Contains(env, larkgate.LarkProfileEnvName+"=work") {
		t.Fatal("assistant did not inherit both the gated account and the default CLI profile")
	}
}

// Every assistant process learns its conversation's space from its trusted directory, so a command meant for the
// health space alone need not trust its working directory, which a `cd` changes (#6003).
func TestAssistantProcessKnowsItsSpace(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	launch := testLaunch(t, proto.AssistantLark{Gates: []proto.CommandGate{exampleGate()}})
	state := filepath.Join(t.TempDir(), ".persona")
	for dir, want := range map[string]string{
		filepath.Join(state, identity.SpaceHealth):                "health",
		filepath.Join(state, identity.HealthDirName("m-1a2b")):    "health", // another manager's health space
		filepath.Join(state, identity.AssistantDirName("")):       "main",
		filepath.Join(state, identity.AssistantDirName("m-1a2b")): "main",
		filepath.Join(t.TempDir(), identity.SpaceHealth):          "main", // named health, not in the state directory
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		env, release := launch.Process(dir, "")
		release()
		if !slices.Contains(env, "PERSONA_SPACE="+want) {
			t.Fatalf("%s: want PERSONA_SPACE=%s in %v", dir, want, env)
		}
	}
}

// Assistant launches must inherit the live process PATH (including directories added after node.New or
// without an initialized workspace.NodePath) behind the generated gate wrapper bin directory.
func TestAssistantLaunchInheritsLivePath(t *testing.T) {
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	prev := workspace.NodePath
	workspace.NodePath = &workspace.ToolPath{}
	t.Cleanup(func() { workspace.NodePath = prev })

	staleDir := t.TempDir()
	liveDir := t.TempDir()
	workspace.NodePath.Reset(staleDir)
	t.Setenv("PATH", staleDir+string(os.PathListSeparator)+liveDir)

	launch := testLaunch(t, proto.AssistantLark{})
	cwd := t.TempDir()
	env, release := launch.Process(cwd, "")
	defer release()

	var gotPath string
	for _, kv := range env {
		if len(kv) > 5 && kv[:5] == "PATH=" {
			gotPath = kv[5:]
			break
		}
	}
	entries := filepath.SplitList(gotPath)
	if !slices.Contains(entries, liveDir) {
		t.Fatalf("assistant PATH %q dropped live PATH directory %q", gotPath, liveDir)
	}
	if len(entries) == 0 || entries[0] != tools.AssistantBin(launch.dir, launch.home, cwd) {
		t.Fatalf("assistant PATH %q did not prepend assistant bin %q", gotPath, tools.AssistantBin(launch.dir, launch.home, cwd))
	}
}
