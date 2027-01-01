package sessionops_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func wrapperProfile(t *testing.T, setup func(home, profile, cwd string) string) (*recoveryCLI, string) {
	t.Helper()
	var profile string
	f := profileCLI(t, recoveryReply, func(home string, saved map[string]any) {
		profile = filepath.Join(home, ".config", "claude-code", "profiles", "work")
		writeProfileLauncherRC(t, home, profile)
		cwd := startAssistantDir()
		recorded := setup(filepath.Join(home, ".claude"), profile, cwd)
		saved[resumeID] = recordtest.Row{Launcher: "work", Cwd: cwd, ConfigDir: recorded}
	})
	return f, profile
}

func checkWrapperResume(t *testing.T, f *recoveryCLI, profile string, refused bool) {
	t.Helper()
	_, err := nodeCall(t, f.testNode, "assistant.send", resumeParams("work"))
	if refused {
		if err == nil || !strings.Contains(err.Error(), "conflicts with the launcher's own profile") {
			t.Fatalf("a transcript outside the wrapper's profile was not refused: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("resume refused: %v", err)
	}
	f.idle(resumeID)
	if got := processProfile(f.proc(resumeID)); got != profile {
		t.Fatalf("process profile %q, want %q", got, profile)
	}
	if st, _ := savedRecord(f.testNode, resumeID); st.ConfigDir != profile {
		t.Fatalf("recorded profile %q, want %q", st.ConfigDir, profile)
	}
}

func TestAssistantResumeStaysInAWrapperProfileWithAnOlderCopy(t *testing.T) {
	f, profile := wrapperProfile(t, func(home, profile, cwd string) string {
		settleFileAt(t, profileTranscript(t, profile, cwd, resumeID), time.Hour)
		profileTranscript(t, home, cwd, resumeID)
		return profile
	})
	checkWrapperResume(t, f, profile, false)
}

func TestAssistantResumeWithoutARecordedCopyStaysInTheWrapperProfile(t *testing.T) {
	for _, scenario := range []string{"wrapper-holds-older-copy", "wrapper-holds-no-copy", "recorded-wrapper-holds-no-copy"} {
		t.Run(scenario, func(t *testing.T) {
			wrapperCopy := scenario == "wrapper-holds-older-copy"
			f, profile := wrapperProfile(t, func(home, profile, cwd string) string {
				if wrapperCopy {
					settleFileAt(t, profileTranscript(t, profile, cwd, resumeID), time.Hour)
				}
				profileTranscript(t, home, cwd, resumeID)
				if scenario == "recorded-wrapper-holds-no-copy" {
					return profile
				}
				return filepath.Join(os.Getenv("HOME"), ".persona", "profiles", "cc-old")
			})
			checkWrapperResume(t, f, profile, !wrapperCopy)
		})
	}
}

func TestAssistantProfileFollowsSymlinkedProjects(t *testing.T) {
	for _, scenario := range []string{"projects-linked", "home-linked", "separate-home", "linked-elsewhere"} {
		t.Run(scenario, func(t *testing.T) {
			refused := false
			f, profile := wrapperProfile(t, func(home, profile, cwd string) string {
				link := func(target, name string) {
					t.Helper()
					if err := os.MkdirAll(target, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, name); err != nil {
						t.Fatal(err)
					}
				}
				holder := profile
				switch scenario {
				case "projects-linked":
					link(filepath.Join(profile, "projects"), filepath.Join(home, "projects"))
				case "home-linked":
					link(profile, home)
				case "separate-home":
					holder, refused = home, true
					if err := os.MkdirAll(filepath.Join(profile, "projects"), 0700); err != nil {
						t.Fatal(err)
					}
				case "linked-elsewhere":
					holder, refused = t.TempDir(), true
					link(filepath.Join(holder, "projects"), filepath.Join(home, "projects"))
				}
				profileTranscript(t, holder, cwd, resumeID)
				return ""
			})
			home := filepath.Join(os.Getenv("HOME"), ".claude")
			if got := transcriptLocation(t, f.testNode, resumeID); !strings.HasPrefix(got, home+string(filepath.Separator)) && scenario != "separate-home" {
				t.Fatalf("transcript found at %q, want it under %s", got, home)
			}
			checkWrapperResume(t, f, profile, refused)
		})
	}
}
