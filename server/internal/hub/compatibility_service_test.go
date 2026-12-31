package hub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestCompatibleHubBinaryPreservesOneInstallation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "legacy"}[legacy], func(t *testing.T) {
			e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, &fakeCommands{}, "systemctl")
			current := filepath.Join(e.root, "bin", "personad")
			old := filepath.Join(e.root, "bin", compat.DaemonBinary)
			want := current
			if legacy {
				if err := os.Rename(current, old); err != nil {
					t.Fatal(err)
				}
				want = old
			}
			want = realPath(t, want)
			got, err := e.hubBinary()
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("primary %q, want %q", got, want)
			}
			if !legacy {
				// personad's own units: no binary under the former name (#1445)
				if _, err := os.Lstat(old); !os.IsNotExist(err) {
					t.Fatal("the former binary name was made", err)
				}
				return
			}
			a, ae := os.Stat(current)
			b, be := os.Stat(old)
			if ae != nil || be != nil || !os.SameFile(a, b) {
				t.Fatal("executable names diverged")
			}
			if _, err = e.hubBinary(); err != nil {
				t.Fatal(err)
			}
			// Atomic replacement of the primary must leave its alias attached.
			incoming := filepath.Join(t.TempDir(), "replacement")
			os.WriteFile(incoming, []byte("replacement"), 0o755)
			if err := copyFile(incoming, got, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{current, old} {
				data, err := os.ReadFile(name)
				if err != nil || string(data) != "replacement" {
					t.Fatalf("alias lost after swap: %q %v", name, err)
				}
			}
		})
	}
}

// An installation whose units still run under the former names (their ExecStart names the former binary) keeps that
// binary name next to personad (#1445).
func TestCompatibleHubBinaryKeepsTheFormerNameForFormerUnits(t *testing.T) {
	e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, &fakeCommands{}, "systemctl")
	current := filepath.Join(e.root, "bin", "personad")
	old := filepath.Join(e.root, "bin", compat.DaemonBinary)
	if err := os.MkdirAll(e.unitDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{".service", ".socket"} {
		if err := os.WriteFile(filepath.Join(e.unitDir(), compat.HubService+kind), []byte("[Service]\nExecStart="+old+" hub\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.hubBinary(); err != nil {
		t.Fatal(err)
	}
	a, ae := os.Stat(current)
	b, be := os.Stat(old)
	if ae != nil || be != nil || !os.SameFile(a, b) {
		t.Fatal("the former units' binary name is missing", ae, be)
	}
}

func TestCompatibleHubBinaryRejectsIndependentFiles(t *testing.T) {
	e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, &fakeCommands{})
	old := filepath.Join(e.root, "bin", compat.DaemonBinary)
	os.WriteFile(old, []byte("independent"), 0o755)
	if _, err := e.hubBinary(); err == nil {
		t.Fatal("accepted independent installations")
	}
	if b, _ := os.ReadFile(old); string(b) != "independent" {
		t.Fatal("existing binary was overwritten")
	}
}

func TestCompatibleHubUnitsMigrateLegacyEnvironmentDropinsAndSocket(t *testing.T) {
	cmds := &fakeCommands{}
	e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, cmds, "systemctl")
	// Absence, rather than an explicit empty value, preserves socket mode.
	os.Unsetenv("PERSONA_HUB_SOCKET")
	_, oldSocketEnv := compat.EnvNames("PERSONA_HUB_SOCKET")
	t.Setenv(oldSocketEnv, "")
	os.Unsetenv(oldSocketEnv)
	os.MkdirAll(e.unitDir(), 0o755)
	service := "[Unit]\nAfter=" + compat.HubSocket + "\n[Service]\nExecStart=" + filepath.Join(e.root, "bin", compat.DaemonBinary) + " hub\nEnvironmentFile=%h/.config/private/hub.env\n"
	socket := "[Socket]\nListenStream=18662\nService=" + compat.HubService + ".service\n"
	svcPath := filepath.Join(e.unitDir(), compat.HubService+".service")
	sockPath := filepath.Join(e.unitDir(), compat.HubSocket)
	os.WriteFile(svcPath, []byte(service), 0o644)
	os.WriteFile(sockPath, []byte(socket), 0o644)
	dropinDir := svcPath + ".d"
	os.MkdirAll(dropinDir, 0o755)
	os.WriteFile(filepath.Join(dropinDir, "80-egress-proxy.conf"), []byte("[Unit]\nAfter="+compat.HubSocket+"\n[Service]\nEnvironment=HTTP_PROXY=http://127.0.0.1:8080\n"), 0o644)
	bin, err := e.hubBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.systemdService(context.Background(), &Config{Listen: ":18662"}, bin); err != nil {
		t.Fatal(err)
	}
	newSvcPath := filepath.Join(e.unitDir(), "personad.service")
	newSockPath := filepath.Join(e.unitDir(), "personad.socket")
	migratedSvc, err := os.ReadFile(newSvcPath)
	if err != nil {
		t.Fatalf("canonical service not created: %v", err)
	}
	if !strings.Contains(string(migratedSvc), "EnvironmentFile=%h/.config/private/hub.env") || !strings.Contains(string(migratedSvc), "After=personad.socket") {
		t.Fatalf("migrated service lost custom env or did not rewrite socket ref:\n%s", string(migratedSvc))
	}
	migratedDropin, err := os.ReadFile(filepath.Join(newSvcPath+".d", "80-egress-proxy.conf"))
	if err != nil || !strings.Contains(string(migratedDropin), "HTTP_PROXY=http://127.0.0.1:8080") || !strings.Contains(string(migratedDropin), "After=personad.socket") {
		t.Fatalf("custom drop-in not migrated cleanly: %v\n%s", err, string(migratedDropin))
	}
	compatDropinText, err := os.ReadFile(filepath.Join(newSvcPath+".d", compatDropin))
	if err != nil || !strings.Contains(string(compatDropinText), filepath.Join(e.root, "bin", "personad")) {
		t.Fatalf("compat drop-in not written with canonical binary: %v\n%s", err, string(compatDropinText))
	}
	migratedSock, err := os.ReadFile(newSockPath)
	if err != nil || !strings.Contains(string(migratedSock), "Service=personad.service") || !strings.Contains(string(migratedSock), "ListenStream=18662") {
		t.Fatalf("canonical socket unexpected: %v\n%s", err, string(migratedSock))
	}
	// Legacy paths become alias symlinks pointing to canonical units.
	for _, pair := range [][2]string{{svcPath, newSvcPath}, {sockPath, newSockPath}} {
		linfo, err := os.Lstat(pair[0])
		if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is not an alias symlink: %v", pair[0], err)
		}
		a, _ := os.Stat(pair[0])
		b, _ := os.Stat(pair[1])
		if !os.SameFile(a, b) {
			t.Fatalf("%s does not alias %s", pair[0], pair[1])
		}
	}
	calls := strings.Join(cmds.calls, "\n")
	if !strings.Contains(calls, "disable --now "+compat.HubSocket+" "+compat.HubService+".service") ||
		!strings.Contains(calls, "start personad.socket") || !strings.Contains(calls, "start personad.service") {
		t.Fatalf("unexpected migration calls:\n%s", calls)
	}
	// Alias symlinks are treated as one installation (idempotent), while an independent legacy file is rejected.
	if units, err := e.compatibleHubUnits(); err != nil || units.Legacy() {
		t.Fatalf("alias symlink rejected or still legacy: %+v %v", units, err)
	}
	os.Remove(svcPath)
	os.WriteFile(svcPath, []byte("independent"), 0o644)
	if _, err := e.compatibleHubUnits(); err == nil {
		t.Fatal("independent service families were accepted")
	}
}

func TestCompatibleHubUnitsRollbackOnMigrationFailure(t *testing.T) {
	cmds := &fakeCommands{replies: map[string]fakeReply{
		"systemctl --user start personad.service": {out: "boom", err: true},
	}}
	e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, cmds, "systemctl")
	os.MkdirAll(e.unitDir(), 0o755)
	svcPath := filepath.Join(e.unitDir(), compat.HubService+".service")
	sockPath := filepath.Join(e.unitDir(), compat.HubSocket)
	original := "[Service]\nExecStart=" + filepath.Join(e.root, "bin", compat.DaemonBinary) + " hub\n"
	os.WriteFile(svcPath, []byte(original), 0o644)
	os.WriteFile(sockPath, []byte("[Socket]\nListenStream=18660\nService="+compat.HubService+".service\n"), 0o644)
	bin, err := e.hubBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.systemdService(context.Background(), &Config{Listen: ":18660"}, bin); err == nil {
		t.Fatal("expected migration failure")
	}
	if _, err := os.Stat(filepath.Join(e.unitDir(), "personad.service")); !os.IsNotExist(err) {
		t.Fatal("canonical service left behind after rollback")
	}
	if b, err := os.ReadFile(svcPath); err != nil || string(b) != original {
		t.Fatalf("legacy service damaged after rollback: %v %q", err, string(b))
	}
	calls := strings.Join(cmds.calls, "\n")
	if !strings.Contains(calls, "start "+compat.HubService+".service") {
		t.Fatalf("legacy service not restarted on rollback:\n%s", calls)
	}
}

func TestCompatibleMacHubMigratesLegacyLabel(t *testing.T) {
	cmds := &fakeCommands{}
	e, _ := testSetupEnv(t, setupTestHome(t), setupOptions{}, cmds, "launchctl")
	e.goos, e.uid = "darwin", 501
	bin, err := e.hubBinary()
	if err != nil {
		t.Fatal(err)
	}
	oldPlist := filepath.Join(e.home, "Library", "LaunchAgents", compat.HubLabel+".plist")
	os.MkdirAll(filepath.Dir(oldPlist), 0o755)
	_, legacyHome := compat.EnvNames("PERSONA_HOME")
	raw := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>Label</key><string>` + compat.HubLabel + `</string>
  <key>ProgramArguments</key><array><string>` + bin + `</string><string>hub</string></array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>` + legacyHome + `</key><string>` + e.root + `</string>
    <key>CUSTOM_ENV</key><string>keep</string>
  </dict>
</dict></plist>`
	os.WriteFile(oldPlist, []byte(raw), 0o644)
	if err := e.launchdService(context.Background(), &Config{Listen: ":18660"}, bin); err != nil {
		t.Fatal(err)
	}
	newPlist := e.plistPath()
	b, err := os.ReadFile(newPlist)
	if err != nil {
		t.Fatalf("canonical plist missing: %v", err)
	}
	if !strings.Contains(string(b), "<string>com.persona.hub</string>") ||
		!strings.Contains(string(b), "<key>PERSONA_HOME</key>") ||
		!strings.Contains(string(b), "<key>CUSTOM_ENV</key><string>keep</string>") ||
		!strings.Contains(string(b), "<string>"+bin+"</string>") {
		t.Fatalf("migrated plist unexpected:\n%s", string(b))
	}
	if _, err := os.Stat(oldPlist); !os.IsNotExist(err) {
		t.Fatal("legacy plist not removed after migration")
	}
	calls := strings.Join(cmds.calls, "\n")
	if !strings.Contains(calls, "launchctl bootout gui/501/"+compat.HubLabel) || !strings.Contains(calls, "launchctl bootstrap gui/501 "+newPlist) {
		t.Fatalf("unexpected launchctl calls:\n%s", calls)
	}
}
