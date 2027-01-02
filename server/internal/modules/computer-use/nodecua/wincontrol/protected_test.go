package wincontrol

import (
	"context"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestProtectedWindowsAppAndWindowClassification(t *testing.T) {
	protected := []struct {
		name   string
		bundle string
	}{
		{"consent.exe", ""},
		{"credentialuibroker.exe", ""},
		{"logonui.exe", ""},
		{"lockapp.exe", ""},
		{"smartscreen.exe", ""},
		{"lsass.exe", ""},
		{"winlogon.exe", ""},
		{"SecurityHealthSystray.exe", ""},
		{"1Password", ""},
		{"KeePass", ""},
		{"Bitwarden", ""},
		{"Dashlane", ""},
		{"LastPass", ""},
		{"Enpass", ""},
		{"ProtonPass", ""},
		{"SystemSettings.exe", ""},
		{"System Settings", ""},
		{"", `C:\Windows\System32\consent.exe`},
		{"", `C:\Program Files\1Password\app.exe`},
		{"", `C:\Program Files\KeePass Password Safe 2\KeePass.exe`},
		{"", "C:/Windows/System32/LogonUI.exe"},
	}
	for _, tc := range protected {
		if !isProtectedWindowsApp(tc.name, tc.bundle) {
			t.Errorf("isProtectedWindowsApp(%q, %q) = false, want true", tc.name, tc.bundle)
		}
		if !targetProtected(target{App: tc.name}) && tc.name != "" {
			t.Errorf("targetProtected(%q) = false, want true", tc.name)
		}
	}

	benign := []struct {
		name   string
		bundle string
	}{
		{"notepad.exe", ""},
		{"notepad.exe", `C:\Windows\System32\notepad.exe`},
		{"firefox.exe", `C:\Program Files\Mozilla Firefox\firefox.exe`},
		{"TextEdit", "org.gnome.TextEditor"},
		{"Terminal", "org.gnome.Terminal"},
		{"", ""},
	}
	for _, tc := range benign {
		if isProtectedWindowsApp(tc.name, tc.bundle) {
			t.Errorf("isProtectedWindowsApp(%q, %q) = true, want false", tc.name, tc.bundle)
		}
	}

	titles := []string{
		"Windows Security",
		"Credential Manager",
		"User Account Control",
		"BitLocker Drive Encryption",
		"Windows Defender",
		"Windows Hello",
		"1Password",
		"KeePass",
		"Bitwarden",
		"System Settings",
	}
	for _, title := range titles {
		if !isProtectedWindowsWindow("SomeApp.exe", "", title, "") {
			t.Errorf("isProtectedWindowsWindow(%q) = false, want true", title)
		}
	}
	if !isProtectedWindowsWindow("SomeApp.exe", "", "Confirm", "Credential Dialog Xaml Host") {
		t.Error("credential dialog class was not flagged as protected")
	}
	if isProtectedWindowsWindow("notepad.exe", `C:\Windows\System32\notepad.exe`, "notes.txt", "Notepad") {
		t.Error("benign window flagged as protected")
	}
}

func TestScreenProtectedOnlyBlocksVisibleOrActiveSurfaces(t *testing.T) {
	hidden := screenSnapshot{
		Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: false}},
	}
	if protected, reason := screenProtected(hidden); protected {
		t.Fatalf("hidden protected window blocked: %s", reason)
	}
	visible := screenSnapshot{
		Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}},
	}
	if protected, reason := screenProtected(visible); !protected || !strings.Contains(reason, "consent.exe") {
		t.Fatalf("visible protected window not blocked: %v %q", protected, reason)
	}
	background := screenSnapshot{
		Apps: []proto.PersonaControlScreenApp{{Name: "keepass.exe", Bundle: "keepass.exe", Running: true}},
	}
	if protected, reason := screenProtected(background); protected {
		t.Fatalf("background password manager blocked: %s", reason)
	}
	active := screenSnapshot{
		Apps: []proto.PersonaControlScreenApp{{Name: "1Password.exe", Bundle: "1Password.exe", Running: true, Active: true}},
	}
	if protected, reason := screenProtected(active); !protected || !strings.Contains(reason, "1Password") {
		t.Fatalf("active protected app not blocked: %v %q", protected, reason)
	}
}

func TestRapidProtectedWindowFailClosed(t *testing.T) {
	sensitiveApps := []string{"consent.exe", "credentialuibroker.exe", "logonui.exe", "lockapp.exe", "smartscreen.exe", "lsass.exe", "1Password.exe", "KeePass.exe", "Bitwarden.exe", "SystemSettings.exe"}
	benignApps := []string{"notepad.exe", "firefox.exe", "explorer.exe", "calculator.exe"}
	sensitiveTitles := []string{"Windows Security", "Credential Manager", "User Account Control", "1Password"}
	rapid.Check(t, func(rt *rapid.T) {
		platform := newFakePlatform()
		screen := screenSnapshot{}
		protected := false
		if rapid.Bool().Draw(rt, "hasWindow") {
			app := rapid.SampledFrom(benignApps).Draw(rt, "windowapp")
			title := "notes"
			onScreen := rapid.Bool().Draw(rt, "onscreen")
			if rapid.Bool().Draw(rt, "sensitivewindow") {
				app = rapid.SampledFrom(sensitiveApps).Draw(rt, "sensapp")
				title = rapid.SampledFrom(sensitiveTitles).Draw(rt, "senstitle")
			}
			screen.Windows = append(screen.Windows, proto.PersonaControlScreenWindow{AppName: app, Title: title, OnScreen: onScreen})
			if onScreen && isProtectedWindowsWindow(app, "", title, "") {
				protected = true
			}
		}
		if rapid.Bool().Draw(rt, "hasApp") {
			name := rapid.SampledFrom(benignApps).Draw(rt, "appname")
			active := rapid.Bool().Draw(rt, "active")
			if rapid.Bool().Draw(rt, "sensitiveapp") {
				name = rapid.SampledFrom(sensitiveApps).Draw(rt, "sensappname")
			}
			screen.Apps = append(screen.Apps, proto.PersonaControlScreenApp{Name: name, Bundle: name, Running: true, Active: active})
			if active && isProtectedWindowsApp(name, "") {
				protected = true
			}
		}
		locked := rapid.Bool().Draw(rt, "locked")
		known := rapid.Bool().Draw(rt, "known")
		platform.setScreen(screen, nil)
		platform.setLock(lockState{Locked: locked, Known: known}, nil)
		srv := newServer(platform)
		ctx := context.Background()

		res := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "notepad.exe", ApprovalRevision: 1})
		expectBlocked := protected || locked || !known
		if expectBlocked {
			if res.OK || res.Code != codeProtected {
				rt.Fatalf("expected protected refusal, got %+v (protected=%v locked=%v known=%v screen=%+v)", res, protected, locked, known, screen)
			}
			if _, _, _, _, input := platform.counts(); input != 0 {
				rt.Fatalf("blocked open_lease acquired input %d times", input)
			}
			if len(platform.inputEvents()) != 0 {
				rt.Fatalf("blocked open_lease emitted input events: %v", platform.inputEvents())
			}
			return
		}
		if !res.OK {
			rt.Fatalf("benign open_lease refused: %+v screen=%+v", res, screen)
		}
		before := len(platform.inputEvents())
		// The screen turning protected mid-lease must block the write fail-closed before any input.
		platform.setScreen(screenSnapshot{Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}}}, nil)
		act := srv.handle(ctx, proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "notepad.exe", LeaseEpoch: res.LeaseEpoch, ApprovalRevision: 1,
			Action: &proto.PersonaControlAction{Op: "click", X: 5, Y: 5},
		})
		if act.OK || act.Code != codeProtected {
			rt.Fatalf("mid-lease protected act allowed: %+v", act)
		}
		if len(platform.inputEvents()) != before {
			rt.Fatalf("protected act emitted input: before=%d after=%d", before, len(platform.inputEvents()))
		}
	})
}
