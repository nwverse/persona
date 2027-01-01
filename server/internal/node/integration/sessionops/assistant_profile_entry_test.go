package sessionops_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Set the service environment and the manager's saved rows before state.load.
// Some tests use a symlinked HOME while the manager keeps the original socket.
func profileCLI(t *testing.T, script string, prep func(home string, saved map[string]any)) *recoveryCLI {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(data string) {
		home := filepath.Dir(data)
		os.Unsetenv("CLAUDE_CONFIG_DIR")
		skillTestFile(t, filepath.Join(home, ".claude.json"), `{"hasCompletedOnboarding":true}`)
		prep(home, saved)
		t.Setenv("ZDOTDIR", os.Getenv("HOME"))
		installStartClaude(t, "#!/bin/sh\ncase \" $* \" in *\" --version \"*) echo '2.1.308 (Claude Code)'; exit 0 ;; esac\n"+fakeexe.ClaudeToolsReady(script))
		t.Setenv("PATH", filepath.Join(home, ".local", "bin")+":"+os.Getenv("PATH"))
	})
	configureIsolated(n)
	return &recoveryCLI{testNode: n, dir: dir}
}

func processProfile(p *nodeassistant.Process) string {
	return launched{Env: p.Command().Environ()}.env("CLAUDE_CONFIG_DIR")
}

func profileTranscript(t *testing.T, profile, cwd, id string) string {
	t.Helper()
	path := filepath.Join(profile, "projects", "-assistant", id+".jsonl")
	skillTestFile(t, path, claudeUserLine(cwd, "earlier")+"\n")
	return path
}

func transcriptLocation(t *testing.T, n *testNode, id string) string {
	t.Helper()
	f, err := n.node.Transcript(id)
	if err != nil {
		t.Fatal(err)
	}
	return f.Where()
}

// Both the process environment and the CLI child must agree after a restart,
// including for old conversations whose manager never recorded a profile.
func TestAssistantProfileCompatibility(t *testing.T) {
	for _, scenario := range []string{"new-default", "new-explicit", "new-legacy", "new-machine-default", "new-shell-default", "old-service", "old-home", "old-home-with-service", "old-machine", "old-shell-default", "old-discovered", "old-missing", "old-recorded"} {
		t.Run(scenario, func(t *testing.T) {
			service, other := t.TempDir(), t.TempDir()
			params := map[string]any{"launcher": "claude", "text": "hello", "model_fingerprint": "compat-test"}
			var want string
			f := profileCLI(t, recoveryReply, func(home string, saved map[string]any) {
				t.Setenv("CLAUDE_CONFIG_DIR", service)
				cwd := startAssistantDir()
				params["cwd"] = cwd
				want = filepath.Join(home, ".persona", "profiles", "claude")
				if strings.HasSuffix(scenario, "shell-default") {
					for _, rc := range []string{".bashrc", ".zshrc"} {
						path := filepath.Join(home, rc)
						skillTestFile(t, path, "export CLAUDE_CONFIG_DIR='"+other+"'\n")
						settleFileAt(t, path, time.Hour)
					}
				}
				switch scenario {
				case "new-explicit":
					want, params["config_dir"] = other, other
				case "new-legacy":
					want, params["config_dir"] = service, "legacy"
				case "old-service", "old-missing":
					want = service
				case "old-home":
					t.Setenv("CLAUDE_CONFIG_DIR", "")
					want = ""
				case "old-home-with-service":
					want = ""
				case "old-machine", "old-shell-default", "old-discovered", "old-recorded":
					want = other
				}
				if strings.HasPrefix(scenario, "old-") {
					params["session_id"] = resumeID
					params["origin_known"] = true
					row := recordtest.Row{Launcher: "claude", Cwd: cwd}
					if scenario == "old-recorded" {
						row.ConfigDir = other
					} else if scenario != "old-missing" {
						profile := want
						if profile == "" {
							profile = filepath.Join(home, ".claude")
						}
						profileTranscript(t, profile, cwd, resumeID)
					}
					saved[resumeID] = row
				}
			})
			if scenario == "old-machine" || scenario == "new-machine-default" {
				f.must("node.configure", map[string]any{"claude_start_dir": other})
			}
			if strings.HasPrefix(scenario, "old-") {
				f.must("node.configure", map[string]any{"claude_dirs": []string{other}})
			}
			id := startAssistantReplyOf(t, f.call("assistant.send", params)).SessionID
			check := func() {
				t.Helper()
				f.idle(id)
				got := processProfile(f.proc(id))
				if got != want && !(want == "" && got == unknownIn) {
					t.Fatalf("%s profile=%q, want %q", scenario, got, want)
				}
				if got := readFileString(t, filepath.Join(f.dir, "cli-profile")); got != want+"\n" {
					t.Fatalf("CLI child profile=%q, want %q", got, want)
				}
			}
			check()
			if st, ok := savedRecord(f.testNode, id); !ok || st.ConfigDir == "" {
				t.Fatalf("profile selection was not recorded: %+v", st)
			}
			first := f.proc(id)
			first.Stop()
			first.WaitExitDone()
			if err := os.Remove(filepath.Join(f.dir, "cli-profile")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			f.must("session.send", map[string]any{"session_id": id, "origin_known": true, "text": "again"})
			check()
			if f.proc(id) == first {
				t.Fatal("process was not restarted")
			}
		})
	}
}

func TestAssistantNewPrivateProfileMustBeSignedIn(t *testing.T) {
	for _, tc := range []struct {
		name               string
		loggedIn, explicit bool
	}{
		{name: "signed out"},
		{name: "signed in", loggedIn: true},
		{name: "explicit legacy is unchanged", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `case " $* " in
  *" auth status "*)
    printf '%s\n' "$CLAUDE_CONFIG_DIR" > "$CLI_FAKE_DIR/auth-profile"
    echo '{"loggedIn": ` + fmt.Sprintf("%t", tc.loggedIn) + `, "authMethod": "claude.ai"}'
    exit 1 ;;
esac
` + recoveryReply
			f := startRecoveryCLI(t, recordtest.Row{}, script)
			params := map[string]any{"launcher": "claude", "cwd": t.TempDir(), "text": "hello"}
			if tc.explicit {
				params["config_dir"] = "legacy"
			}
			_, err := nodeCall(t, f.testNode, "assistant.send", params)
			if !tc.loggedIn && !tc.explicit {
				var re *rpc.Error
				if !errors.As(err, &re) || re.Code != proto.TurnErrorNotLoggedIn || !strings.Contains(string(re.Data), `"delivered":"none"`) {
					t.Fatalf("signed-out start = %v", err)
				}
				if got := f.file("cli-argv") + f.file("start.json"); got != "" {
					t.Fatalf("a model process started before sign-in: %q", got)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			profile, readErr := os.ReadFile(filepath.Join(f.dir, "auth-profile"))
			if tc.explicit {
				if !os.IsNotExist(readErr) {
					t.Fatalf("an explicit legacy profile was preflighted: %q, %v", profile, readErr)
				}
			} else if got, want := strings.TrimSpace(string(profile)), filepath.Join(f.data(), "profiles", "claude"); got != want {
				t.Fatalf("auth checked profile %q, want %q (%v)", got, want, readErr)
			}
		})
	}
}

func TestAssistantNewProfileAuthFailsOpen(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, answer string
		checked                bool
	}{
		{"unreadable status", "claude", "not a status", true},
		{"managed provider", "gw", `{"loggedIn":false}`, false},
		{"launcher-owned profile", "work", `{"loggedIn":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := `case " $* " in *" auth status "*) touch "$CLI_FAKE_DIR/auth-ran"; echo '` + tc.answer + `'; exit 1 ;; esac
` + recoveryReply
			var managed []proto.ManagedLauncher
			if tc.launcher == "gw" {
				managed = []proto.ManagedLauncher{{Name: "gw", BaseURL: "https://gw.example.com", APIKey: "test-key"}}
			}
			f := startRecoveryCLI(t, recordtest.Row{}, script, managed...)
			if tc.launcher == "work" {
				writeProfileLauncherRC(t, os.Getenv("HOME"), t.TempDir())
			}
			f.send("", tc.launcher, "hello")
			_, err := os.Stat(filepath.Join(f.dir, "auth-ran"))
			if tc.checked && err != nil {
				t.Fatalf("auth status did not run: %v", err)
			}
			if !tc.checked && !os.IsNotExist(err) {
				t.Fatal("an unchanged profile was preflighted")
			}
		})
	}
}

func TestAssistantProfileSelectionBoundaries(t *testing.T) {
	t.Run("scope cannot escape", func(t *testing.T) {
		var cwd, scope string
		f := profileCLI(t, recoveryReply, func(home string, _ map[string]any) {
			root := filepath.Join(home, "work-node")
			cwd, scope = filepath.Join(root, "assistant-m-work"), filepath.Join(root, "claude")
			t.Setenv("PERSONA_HOME", root)
			t.Setenv("PERSONA_NODE_SESSION_DIR", cwd)
			t.Setenv("CLAUDE_CONFIG_DIR", scope)
			t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
		})
		send := func(asked string) reply {
			return f.call("assistant.send", map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "config_dir": asked})
		}
		if got := send(t.TempDir()); !strings.Contains(got.message, "config_dir must stay in the node's session scope") {
			t.Fatalf("external profile: %+v", got)
		}
		for _, asked := range []string{"", "legacy"} {
			id := startAssistantReplyOf(t, send(asked)).SessionID
			if got := processProfile(f.proc(id)); got != scope {
				t.Fatalf("scoped selection %q = %q, want %q", asked, got, scope)
			}
		}
	})
	t.Run("wrapper keeps its own directory", func(t *testing.T) {
		profile := t.TempDir()
		f := profileCLI(t, recoveryReply, func(home string, _ map[string]any) { writeProfileLauncherRC(t, home, profile) })
		id := f.send("", "work", "hello")
		if got := processProfile(f.proc(id)); got != profile {
			t.Fatalf("wrapper default=%q, want %q", got, profile)
		}
		if got := f.call("assistant.send", map[string]any{"launcher": "work", "cwd": startAssistantDir(), "text": "hello", "config_dir": t.TempDir()}); !strings.Contains(got.message, "conflicts with the launcher's own profile") {
			t.Fatalf("conflicting wrapper: %+v", got)
		}
	})
	t.Run("warm spare cannot select another profile", func(t *testing.T) {
		f := startRecoveryCLI(t, recordtest.Row{}, recoveryReply)
		cwd, first, second := t.TempDir(), t.TempDir(), t.TempDir()
		f.must("assistant.warm", map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": first})
		spare := f.node.Assistants().Spare()
		if spare == nil {
			t.Fatal("nothing warmed")
		}
		send := func(dir string) *nodeassistant.Process {
			id := startAssistantReplyOf(t, f.call("assistant.send", map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": dir, "permission_mode": "default", "text": "hello"})).SessionID
			return f.proc(id)
		}
		if send(second) == spare {
			t.Fatal("a new conversation adopted another profile's warm process")
		}
		if send(first) != spare {
			t.Fatal("a matching warm process was not reused")
		}
	})
}

func TestAssistantSpareIsAdoptedOnlyInTheStartsProfile(t *testing.T) {
	for _, tc := range []struct {
		name, warm, start string
		adopted           bool
	}{
		{"changed to Persona's own", "legacy", "", false},
		{"changed to this computer's", "", "legacy", false},
		{"Persona's own both times", "", "", true},
		{"this computer's both times", "legacy", "legacy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := t.TempDir()
			f := profileCLI(t, recoveryReply, func(_ string, _ map[string]any) { t.Setenv("CLAUDE_CONFIG_DIR", service) })
			profile := map[string]string{"": filepath.Join(f.data(), "profiles", "claude"), "legacy": service}
			params := func(dir string) map[string]any {
				p := map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "model_fingerprint": "spare-profile-test"}
				if dir != "" {
					p["config_dir"] = dir
				}
				return p
			}
			f.must("assistant.warm", params(tc.warm))
			spare := f.node.Assistants().Spare()
			if spare == nil {
				t.Fatal("nothing warmed")
			}
			if got := processProfile(spare); got != profile[tc.warm] {
				t.Fatalf("warmed in %q, want %q", got, profile[tc.warm])
			}
			send := params(tc.start)
			send["text"], send["permission_mode"] = "hello", "default"
			id := startAssistantReplyOf(t, f.call("assistant.send", send)).SessionID
			if adopted := id == spare.ID(); adopted != tc.adopted {
				t.Fatalf("adopted the spare: %v, want %v", adopted, tc.adopted)
			}
			if got := processProfile(f.proc(id)); got != profile[tc.start] {
				t.Fatalf("the conversation runs in %q, want %q", got, profile[tc.start])
			}
			f.idle(id)
			if st, _ := savedRecord(f.testNode, id); !nodeassistant.SameAssistantProfile(st.ConfigDir, profile[tc.start]) {
				t.Fatalf("recorded profile %q, want %q", st.ConfigDir, profile[tc.start])
			}
		})
	}
	t.Run("a start naming no profile adopts no Claude spare in one", func(t *testing.T) {
		f := startRecoveryCLI(t, recordtest.Row{}, recoveryReply)
		f.must("assistant.warm", map[string]any{"cwd": t.TempDir(), "launcher": "claude", "config_dir": t.TempDir()})
		p := f.node.Assistants().Spare()
		if p == nil {
			t.Fatal("nothing warmed")
		}
		s, _, _ := p.Stands()
		need := agentexec.SpareNeed{Launcher: s.Launcher, Cwd: s.Cwd, Fingerprint: s.Fingerprint, WritePolicy: s.WritePolicy, MCPRevision: s.MCPRevision, Categories: p.CurrentCategories(), SameProfile: true}
		if !p.Fits(need, nodeassistant.SpareMaxAge) {
			t.Fatal("matching start could not use the profiled spare")
		}
		need.SameProfile = nodeassistant.SameAssistantProfile(p.ConfigDir(), "")
		if p.Fits(need, nodeassistant.SpareMaxAge) {
			t.Fatal("a start with no resolved profile adopted a profiled spare")
		}
	})
}

func TestAssistantProfileCannotMoveExistingConversation(t *testing.T) {
	f := startRecoveryCLI(t, recordtest.Row{}, recoveryReply)
	first, second := t.TempDir(), t.TempDir()
	id := startAssistantReplyOf(t, f.call("assistant.send", map[string]any{"cwd": t.TempDir(), "text": "hello", "config_dir": first})).SessionID
	f.idle(id)
	p := f.proc(id)
	p.Stop()
	p.WaitExitDone()
	_, err := nodeCall(t, f.testNode, "assistant.send", map[string]any{"session_id": id, "origin_known": true, "text": "again", "config_dir": second})
	if err == nil || !strings.Contains(err.Error(), "config_dir") {
		t.Fatalf("moving a conversation was not refused: %v", err)
	}
}

func TestAssistantProfileRollbackKeepsTheOriginalTranscript(t *testing.T) {
	var profile string
	f := profileCLI(t, recoveryReply, func(home string, _ map[string]any) {
		profile = filepath.Join(home, ".persona", "profiles", "claude")
		t.Setenv("CLAUDE_CONFIG_DIR", profile)
	})
	path := filepath.Join(profile, "projects", "-assistant", resumeID+".jsonl")
	skillTestFile(t, path, `{"type":"user","message":{"role":"user","content":"keep this history"}}`+"\n")
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-lc", `cat "$CLAUDE_CONFIG_DIR/projects/-assistant/`+resumeID+`.jsonl"`)
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "keep this history") {
		t.Fatalf("old env-only lookup lost the transcript: %q, %v", out, err)
	}
	if got := transcriptLocation(t, f.testNode, resumeID); got != path {
		t.Fatalf("old directory discovery cannot open %q: %q", path, got)
	}
}
