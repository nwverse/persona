package node

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

func init() {
	codexdriver.RunDesktopSeedChild(codexdesktop.ClientName)
}

func TestWindowsDesktopSeedArguments(t *testing.T) {
	cli, seen := codexdriver.WindowsDesktopSeedCLI(t, "claude")
	dir := t.TempDir()
	t.Setenv("Claude_Config_Dir", `C:\other profile`)
	t.Setenv("ClaudeCode", "1")
	t.Setenv("Claude_Code_Entrypoint", "claude-desktop")
	t.Setenv("Persona_Session_Id", "a-parent-session")
	t.Setenv("KEEP_DESKTOP_TEST", "yes")
	title := `A "quoted" title & %PATH% 中文`
	if err := seedDesktopSession(context.Background(), cli, dir, codexdriver.DesktopSeedThread, title); err != nil {
		t.Fatal(err)
	}
	record := codexdriver.ReadWindowsDesktopSeed(t, seen)
	if !reflect.DeepEqual(record.Args, []string{"-p", "--session-id", codexdriver.DesktopSeedThread, "/rename " + title}) || !strings.EqualFold(record.Cwd, dir) {
		t.Fatalf("seed arguments or directory changed: %+v", record)
	}
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "PERSONA_SESSION_ID"} {
		if record.Env[key] != "" {
			t.Fatalf("inherited %s", key)
		}
	}
	if record.Env["KEEP_DESKTOP_TEST"] != "yes" {
		t.Fatal("unrelated environment was removed")
	}
}

func TestWindowsDesktopSeedRejectsUnknownBatchFiles(t *testing.T) {
	batch := filepath.Join(t.TempDir(), "untrusted.cmd")
	if err := os.WriteFile(batch, []byte("exit 0\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedDesktopSession(context.Background(), batch, t.TempDir(), codexdriver.DesktopSeedThread, `a & echo no`); err == nil {
		t.Fatal("Claude seed accepted an unknown shell wrapper")
	}
	if err := codexdesktop.WithServer(context.Background(), batch, t.TempDir(), t.TempDir(), func(codexdesktop.AppCall) error { return nil }); err == nil {
		t.Fatal("Codex metadata client accepted an unknown shell wrapper")
	}
}

// A desktop model query follows an npm shim's JavaScript entry with structured arguments; cmd.exe never runs.
func TestWindowsClaudeDesktopModelsUseTheSafeNpmEntry(t *testing.T) {
	shim, entry, seen := codexdriver.ClaudeSeedCLI(t)
	oldCLI := desktopClaudeCLI
	desktopClaudeCLI = func() (string, error) { return shim, nil }
	t.Cleanup(func() { desktopClaudeCLI = oldCLI })
	n, _ := testNode(t)
	models, err := n.listDesktopCLIModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 || models[0].ID != "default" || models[0].Resolved != "claude-opus-5-5[1m]" {
		t.Fatalf("models = %+v", models)
	}
	record := codexdriver.ReadWindowsDesktopSeed(t, seen)
	if len(record.Args) != 9 || record.Args[0] != entry || !reflect.DeepEqual(record.Args[1:8], []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--settings"}) {
		t.Fatalf("model command arguments = %v", record.Args)
	}
	if len(record.Calls) != 1 || record.Calls[0]["type"] != "control_request" {
		t.Fatalf("initialize calls = %+v", record.Calls)
	}
}

func TestWindowsSeedRetryWithoutFollower(t *testing.T) {
	for _, failure := range []string{"name", "update", "readback"} {
		t.Run(failure, func(t *testing.T) {
			noFakeCodexBus(t)
			cli, _ := codexdriver.WindowsDesktopSeedCLI(t, "codex-models")
			count := codexdriver.TraceSeedCalls(t)
			n, _ := testNode(t)
			n.home, n.dir = t.TempDir(), t.TempDir()
			t.Setenv("USERPROFILE", n.home)
			t.Setenv("CODEX_HOME", filepath.Join(n.home, ".codex"))
			resetCodexPool(n)
			home, dir := n.codexHome(), t.TempDir()
			n.codexPool.Configure(proto.CodexConfig{LegacyHome: home})
			useCodexQueueCLI(t, func(h string) string {
				if h != home {
					return ""
				}
				return cli
			})
			codexdesktop.OpenCodexThread = func(thread string) error {
				if thread != codexdriver.DesktopSeedThread {
					t.Fatalf("opened %q", thread)
				}
				return nil
			}
			writeCodexApp(t, home, dir, codexAppSchema+codexAppRow(codexdriver.DesktopSeedThread, "", dir, "test", time.Now(), 0, codexdesktop.ClientName)+
				"ALTER TABLE threads ADD COLUMN model TEXT; ALTER TABLE threads ADD COLUMN reasoning_effort TEXT;")
			if failure == "update" {
				t.Setenv("PERSONA_TEST_FAIL_UPDATE", "1")
			} else if failure == "name" {
				t.Setenv("PERSONA_TEST_FAIL_NAME", "1")
			}
			s, err := n.newCodexAppChat(t.Context(), runtimeStartParams{
				Launcher: codexdesktop.Launcher, Cwd: dir, Prompt: "hello", Model: "gpt-x", Effort: "low",
			}, "")
			if s == nil || err == nil {
				t.Fatalf("expected a recoverable creation error: %v, %v", s, err)
			}
			checkDesktopCreationError(t, err, s.SessionID)
			count("thread/queue/add", 0)
			restart := func() {
				t.Helper()
				saved, _ := recordtest.Get(n.state, s.SessionID)
				n.state = newRecords()
				n.codexPool.Connect(n.peer, n.state, n.execution())
				recordtest.Put(n.state, s.SessionID, saved)
			}
			restart()
			retry := func() error { return n.sender().Send(t.Context(), s.SessionID, "hello", nil, inputwire.SendOptions{}) }
			if failure == "update" {
				t.Setenv("PERSONA_TEST_FAIL_UPDATE", "")
				t.Setenv("PERSONA_TEST_HAS_TURN", "1")
				if err := retry(); err == nil {
					t.Fatal("modified an existing chat")
				}
				count("thread/resume", 0)
				t.Setenv("PERSONA_TEST_HAS_TURN", "")
			} else if failure == "name" {
				count("thread/read", 1)
				t.Setenv("PERSONA_TEST_FAIL_NAME", "")
				t.Setenv("PERSONA_TEST_HAS_QUEUE", "1")
				if err := retry(); err == nil {
					t.Fatal("modified a queued chat")
				}
				count("thread/resume", 0)
				t.Setenv("PERSONA_TEST_HAS_QUEUE", "")
			}
			if err := retry(); err == nil {
				t.Fatal("sent before the database confirmed settings")
			}
			// The recovery write succeeded but SQLite is still behind. A second
			// restart must not turn this into another settings write.
			restart()
			if err := retry(); err == nil {
				t.Fatal("sent with unconfirmed settings after restart")
			}
			if got, _ := recordtest.Get(n.state, s.SessionID); got.DesktopSeedRetry == nil || *got.DesktopSeedRetry {
				t.Fatal("acknowledged write lost its verification-only state")
			}
			count("thread/queue/add", 0)
			if failure == "update" {
				count("thread/resume", 1)
				count("thread/settings/update", 2)
			} else if failure == "name" {
				count("thread/resume", 1)
				count("thread/settings/update", 1)
			} else {
				count("thread/resume", 0)
				count("thread/settings/update", 1)
			}
			sqliteWrite(t, codexAppDBPath(home), "UPDATE threads SET model='gpt-x', reasoning_effort='low';")
			if err := retry(); err != nil {
				t.Fatal(err)
			}
			count("thread/start", 1)
			count("thread/queue/add", 1)
			if got, _ := recordtest.Get(n.state, s.SessionID); got.DesktopSeedRetry != nil || got.DesktopPendingModel != "" || got.DesktopPendingEffort != "" {
				t.Fatal("verified settings still pending")
			}
		})
	}
}
