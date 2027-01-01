package desktop

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func assertDesktopOfflineCaps(t *testing.T, label string, c *proto.SessionCapabilities, wantSend bool) {
	t.Helper()
	if c == nil {
		t.Fatalf("%s: Capabilities is nil (clients treat sourced sessions with nil capabilities as non-sendable)", label)
	}
	if !c.Read || c.Send != wantSend || c.Interrupt || c.Approve || c.Terminal || c.Attach {
		t.Fatalf("%s: Capabilities = %+v, want Read=true Send=%v Interrupt/Approve/Terminal/Attach=false", label, *c, wantSend)
	}
	if c.Modes == nil || *c.Modes {
		t.Fatalf("%s: Modes = %v, want explicit false", label, c.Modes)
	}
	if c.QueueEdit == nil || *c.QueueEdit || c.QueueSendNow == nil || *c.QueueSendNow {
		t.Fatalf("%s: QueueEdit=%v QueueSendNow=%v, want explicit false", label, c.QueueEdit, c.QueueSendNow)
	}
}

func decorateService(home string, scoped bool, launchers map[string]launcherResult) *Service {
	ports := &fakeDesktopPorts{blocked: map[string]bool{}, launchers: launchers}
	return newTestService(home, scoped, true, nil, ports)
}

func TestDecorateLiveDesktopCapabilitiesPreserved(t *testing.T) {
	home := physicalTempDir(t)
	cwd := filepath.Join(home, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	first, _ := useDesktopDirs(t)
	writeDesktopEntry(t, first, offlineDesktopLocal, testSID_A, false, nil, "")
	svc := decorateService(home, false, nil)
	liveCaps := &proto.SessionCapabilities{
		Read: true, Send: false, Interrupt: true, Modes: proto.CanModes(false),
	}
	s := proto.Session{
		SessionID: testSID_A, Agent: "claude", Cwd: cwd, Status: proto.StatusWorking,
		SourceKind: proto.SourceClaudeDesktop, Capabilities: liveCaps, ReadOnlyReason: proto.ReadOnlyClaudeNoInbox,
	}
	svc.DecorateSession(&s, readIndex(home), map[string]string{})
	if s.Capabilities != liveCaps || s.Capabilities.Send || !s.Capabilities.Interrupt || s.ReadOnlyReason != proto.ReadOnlyClaudeNoInbox {
		t.Fatalf("DecorateSession clobbered live capabilities: caps=%+v reason=%q", s.Capabilities, s.ReadOnlyReason)
	}
}

func TestDecorateUnindexedDesktopTranscriptIsReadOnly(t *testing.T) {
	home := physicalTempDir(t)
	cwd := filepath.Join(home, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	useDesktopDirs(t)
	svc := decorateService(home, false, nil)
	s := proto.Session{
		SessionID: testSID_A, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline,
		AgentSurface: transcript.SurfaceDesktop,
	}
	svc.DecorateSession(&s, readIndex(home), map[string]string{})
	if s.SourceKind != proto.SourceClaudeDesktop {
		t.Fatalf("source_kind = %q, want %q", s.SourceKind, proto.SourceClaudeDesktop)
	}
	assertDesktopOfflineCaps(t, "unindexed desktop transcript", s.Capabilities, false)
}

func TestDecoratePendingDesktopImportCaps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(t *testing.T, home, first string)
		wantKind string
		wantSend bool
	}{
		{
			name:     "active pending import",
			setup:    func(*testing.T, string, string) {},
			wantKind: proto.SourceClaudeDesktop,
			wantSend: true,
		},
		{
			name: "archived pending import",
			setup: func(t *testing.T, _, first string) {
				writeDesktopEntry(t, first, testSID_A, testSID_A, true, nil, "")
			},
			wantKind: "",
		},
		{
			name: "deleted pending import",
			setup: func(t *testing.T, home, first string) {
				entry := writeDesktopEntry(t, first, testSID_B, testSID_A, false, nil, "")
				readIndex(home)
				if err := os.Remove(entry); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(entry), "deleted_"+testSID_B), []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantKind: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := physicalTempDir(t)
			first, _ := useDesktopDirs(t)
			cwd := filepath.Join(home, "project")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			launchers := map[string]launcherResult{
				testSID_A: {launcher: claudeDesktopLauncher, ok: true},
			}
			svc := decorateService(home, false, launchers)
			tc.setup(t, home, first)
			s := proto.Session{SessionID: testSID_A, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline}
			svc.DecorateSession(&s, readIndex(home), map[string]string{})
			if s.SourceKind != tc.wantKind {
				t.Fatalf("source_kind = %q, want %q", s.SourceKind, tc.wantKind)
			}
			if tc.wantKind != "" {
				assertDesktopOfflineCaps(t, tc.name, s.Capabilities, tc.wantSend)
			} else if s.Capabilities != nil {
				t.Fatalf("unexpected capabilities on non-desktop row: %+v", s.Capabilities)
			}
		})
	}
}

func TestDecorateEarlierTranscriptFollowsUnarchivedSuccessor(t *testing.T) {
	for _, archived := range []bool{false, true} {
		name := "unarchived successor"
		if archived {
			name = "archived successor"
		}
		t.Run(name, func(t *testing.T) {
			home := physicalTempDir(t)
			first, _ := useDesktopDirs(t)
			cwd := filepath.Join(home, "project")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			writeDesktopEntry(t, first, testSID_B, testSID_B, archived, []string{testSID_A}, "")
			svc := decorateService(home, false, nil)
			s := proto.Session{
				SessionID: testSID_A, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline,
				AgentSurface: transcript.SurfaceDesktop,
			}
			svc.DecorateSession(&s, readIndex(home), map[string]string{})
			assertDesktopOfflineCaps(t, name, s.Capabilities, !archived)
		})
	}
}

func TestDecorateScopedNodeLeavesSessionUntouched(t *testing.T) {
	home := physicalTempDir(t)
	first, _ := useDesktopDirs(t)
	cwd := filepath.Join(home, "project")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDesktopEntry(t, first, offlineDesktopLocal, testSID_A, false, nil, "")
	svc := decorateService(home, true, nil)
	s := proto.Session{SessionID: testSID_A, Agent: "claude", Cwd: cwd, Status: proto.StatusOffline}
	svc.DecorateSession(&s, readIndex(home), map[string]string{})
	if s.SourceKind != "" || s.Capabilities != nil {
		t.Fatalf("scoped node decorated desktop session: %+v", s)
	}
}
