package sessionops_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/testhome"
)

// A set but empty directory must not work as the home profile. Refuse a
// resume unless the process can actually open the selected copy.
const resumeProfileCLI = `case " $* " in *" auth status "*) exit 1 ;; esac
if [ "${CLAUDE_CONFIG_DIR+set}" = set ]; then
  dir=$CLAUDE_CONFIG_DIR; printf 'set:%s\n' "$dir"
else
  dir=$HOME/.claude; printf 'unset\n'
fi > "$CLI_FAKE_DIR/cli-profile"
prev=
for a in "$@"; do
  if [ "$prev" = --resume ] && ! ls "$dir"/projects/*/"$a.jsonl" >/dev/null 2>&1; then
    echo "No conversation found with session ID: $a" >&2
    exit 1
  fi
  prev=$a
done
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*) echo '{"type":"result","subtype":"success"}' ;; esac
done
`

func resumeProfile(t *testing.T, recorded bool, setup func(real, private, cwd string)) *recoveryCLI {
	t.Helper()
	return profileCLI(t, resumeProfileCLI, func(real string, saved map[string]any) {
		link := filepath.Join(testhome.ShortTempDir(t), "home")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", link)
		cwd := startAssistantDir()
		private := filepath.Join(link, ".persona", "profiles", "cc-old")
		setup(real, private, cwd)
		if recorded {
			saved[resumeID] = recordtest.Row{Launcher: "cc-old", Cwd: cwd, ConfigDir: private}
		}
	})
}

func resumeParams(launcher string) map[string]any {
	return map[string]any{"launcher": launcher, "cwd": startAssistantDir(), "text": "hello", "session_id": resumeID, "origin_known": true, "model_fingerprint": "resume-test"}
}

func TestAssistantResumesHomeProfileConversationWithTheVariableUnset(t *testing.T) {
	f := resumeProfile(t, false, func(real, _, cwd string) {
		profileTranscript(t, filepath.Join(real, ".claude"), cwd, resumeID)
	})
	f.must("assistant.send", resumeParams("claude"))
	f.idle(resumeID)
	if got := f.file("cli-profile"); got != "unset\n" {
		t.Fatalf("child CLAUDE_CONFIG_DIR = %q, want unset", got)
	}
	if st, _ := savedRecord(f.testNode, resumeID); st.ConfigDir != "default" {
		t.Fatalf("recorded profile %q, want default", st.ConfigDir)
	}
}

func TestAssistantResumeFollowsTheTranscriptOverARecordedProfile(t *testing.T) {
	for _, scenario := range []string{
		"recorded-lacks-transcript", "recorded-lacks-home-transcript",
		"recorded-holds-older-copy-than-home", "recorded-holds-older-copy-than-other",
		"recorded-shares-projects", "recorded-holds-newest-copy",
	} {
		t.Run(scenario, func(t *testing.T) {
			other := t.TempDir()
			var want string
			f := resumeProfile(t, true, func(real, private, cwd string) {
				home := filepath.Join(real, ".claude")
				want = private
				switch scenario {
				case "recorded-lacks-transcript":
					want = other
					profileTranscript(t, other, cwd, resumeID)
				case "recorded-lacks-home-transcript":
					want = "default"
					profileTranscript(t, home, cwd, resumeID)
				case "recorded-holds-older-copy-than-home":
					want = "default"
					settleFileAt(t, profileTranscript(t, private, cwd, resumeID), time.Hour)
					profileTranscript(t, home, cwd, resumeID)
				case "recorded-holds-older-copy-than-other":
					want = other
					settleFileAt(t, profileTranscript(t, private, cwd, resumeID), time.Hour)
					profileTranscript(t, other, cwd, resumeID)
				case "recorded-holds-newest-copy":
					settleFileAt(t, profileTranscript(t, other, cwd, resumeID), time.Hour)
					profileTranscript(t, private, cwd, resumeID)
				case "recorded-shares-projects":
					if err := os.MkdirAll(private, 0700); err != nil {
						t.Fatal(err)
					}
					profileTranscript(t, home, cwd, resumeID)
					if err := os.Symlink(filepath.Join(home, "projects"), filepath.Join(private, "projects")); err != nil {
						t.Fatal(err)
					}
				}
			})
			f.must("node.configure", map[string]any{"claude_dirs": []string{other}})
			params := resumeParams("claude")
			f.must("assistant.send", params)
			f.idle(resumeID)
			p := f.proc(resumeID)
			got := processProfile(p)
			if want == "default" && got != unknownIn || want != "default" && !nodeassistant.SameScopePath(got, want) {
				t.Fatalf("process profile %q, want %q", got, want)
			}
			child := strings.TrimSuffix(f.file("cli-profile"), "\n")
			if want == "default" && child != "unset" || want != "default" && !nodeassistant.SameScopePath(strings.TrimPrefix(child, "set:"), want) {
				t.Fatalf("CLI child profile %q, want %q", child, want)
			}
			if st, _ := savedRecord(f.testNode, resumeID); !nodeassistant.SameAssistantProfile(st.ConfigDir, want) {
				t.Fatalf("recorded profile %q, want %q", st.ConfigDir, want)
			}
			p.Stop()
			p.WaitExitDone()
			params["config_dir"] = want
			f.must("assistant.send", params)
		})
	}
}

func TestAssistantResumeKeepsARunningProcessProfile(t *testing.T) {
	var old, profile, home string
	f := resumeProfile(t, true, func(real, private, cwd string) {
		profile, home = private, filepath.Join(real, ".claude")
		old = profileTranscript(t, private, cwd, resumeID)
	})
	params := resumeParams("claude")
	f.must("assistant.send", params)
	f.idle(resumeID)
	first := f.proc(resumeID)
	settleFileAt(t, old, time.Hour)
	newest := profileTranscript(t, home, startAssistantDir(), resumeID)
	// Give discovery a cache miss, then put the older file back before
	// sending. Both copies exist and the live one is no longer the newest.
	if err := os.Rename(old, old+".aside"); err != nil {
		t.Fatal(err)
	}
	got := transcriptLocation(t, f.testNode, resumeID)
	if err := os.Rename(old+".aside", old); err != nil {
		t.Fatal(err)
	}
	if !nodeassistant.SameScopePath(got, newest) {
		t.Fatalf("newest copy found at %q, want %q", got, newest)
	}
	f.must("assistant.send", params)
	f.idle(resumeID)
	p := f.proc(resumeID)
	if p != first {
		t.Fatal("the second message started another process")
	}
	if got := processProfile(p); !nodeassistant.SameScopePath(got, profile) {
		t.Fatalf("process profile %q, want %q", got, profile)
	}
	if st, _ := savedRecord(f.testNode, resumeID); !nodeassistant.SameScopePath(st.ConfigDir, profile) {
		t.Fatalf("recorded profile %q while the process runs in %q", st.ConfigDir, profile)
	}
}

func TestAssistantResumeIntoTheDefaultProfileReadsItsModelSetting(t *testing.T) {
	for _, k := range nodeassistant.ClaudeModelVars() {
		t.Setenv(k, "")
	}
	f := resumeProfile(t, true, func(real, private, cwd string) {
		settleFileAt(t, profileTranscript(t, private, cwd, resumeID), time.Hour)
		skillTestFile(t, filepath.Join(private, "settings.json"), `{"model":"opus"}`)
		home := filepath.Join(real, ".claude")
		profileTranscript(t, home, cwd, resumeID)
		skillTestFile(t, filepath.Join(home, "settings.json"), `{"model":"sonnet"}`)
	})
	f.must("assistant.send", resumeParams("claude"))
	f.idle(resumeID)
	p := f.proc(resumeID)
	if got := processProfile(p); got != unknownIn {
		t.Fatalf("process CLAUDE_CONFIG_DIR = %q, want unset", got)
	}
	if got := f.file("cli-profile"); got != "unset\n" {
		t.Fatalf("CLI child CLAUDE_CONFIG_DIR = %q, want unset", got)
	}
	if model := argAfter(p.Command().Args, "--model"); model != "sonnet" {
		t.Fatalf("resumed on --model %q, want ~/.claude/settings.json's sonnet", model)
	}
	if st, _ := savedRecord(f.testNode, resumeID); st.ConfigDir != "default" {
		t.Fatalf("recorded profile %q, want default", st.ConfigDir)
	}
}
