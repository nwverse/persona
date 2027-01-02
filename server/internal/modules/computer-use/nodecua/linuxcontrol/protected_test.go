package linuxcontrol

import (
	"context"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestProtectedLinuxAppAndWindowClassification(t *testing.T) {
	protected := []struct {
		name   string
		bundle string
	}{
		{"polkit-gnome-authentication-agent-1", ""},
		{"polkit-kde-authentication-agent-1", ""},
		{"lxpolkit", ""},
		{"pinentry-gtk-2", ""},
		{"pinentry-qt", ""},
		{"gnome-keyring", "gnome-keyring"},
		{"seahorse", "org.gnome.seahorse.Application"},
		{"kwalletmanager5", "org.kde.kwalletmanager5"},
		{"ssh-askpass", ""},
		{"ksshaskpass", ""},
		{"1Password", "com.1password.1password"},
		{"Bitwarden", "com.bitwarden.desktop"},
		{"KeePassXC", "org.keepassxc.KeePassXC"},
		{"System Settings", ""},
		{"gnome-control-center", ""},
		{"org.gnome.Settings", ""},
		{"", "polkit-gnome-authentication-agent-1"},
	}
	for _, tc := range protected {
		if !isProtectedLinuxApp(tc.name, tc.bundle) {
			t.Errorf("isProtectedLinuxApp(%q, %q) = false, want true", tc.name, tc.bundle)
		}
		if !targetProtected(target{App: tc.name}) && tc.name != "" {
			t.Errorf("targetProtected(%q) = false, want true", tc.name)
		}
	}

	benign := []struct {
		name   string
		bundle string
	}{
		{"TextEdit", "org.gnome.TextEditor"},
		{"Firefox", "firefox"},
		{"Terminal", "org.gnome.Terminal"},
		{"", ""},
	}
	for _, tc := range benign {
		if isProtectedLinuxApp(tc.name, tc.bundle) {
			t.Errorf("isProtectedLinuxApp(%q, %q) = true, want false", tc.name, tc.bundle)
		}
	}

	titles := []string{"Authentication Required", "Unlock Keyring", "KWallet", "polkit", "System Settings", "1Password"}
	for _, title := range titles {
		if !isProtectedLinuxWindow("SomeApp", title) {
			t.Errorf("isProtectedLinuxWindow(%q) = false, want true", title)
		}
	}
	if isProtectedLinuxWindow("TextEdit", "notes.txt") {
		t.Error("benign window flagged as protected")
	}
}

func TestScreenProtectedOnlyBlocksVisibleOrActiveSurfaces(t *testing.T) {
	hidden := screenSnapshot{
		Windows: []proto.PersonaControlScreenWindow{{AppName: "pinentry-gtk-2", Title: "pinentry", OnScreen: false}},
	}
	if protected, reason := screenProtected(hidden); protected {
		t.Fatalf("hidden protected window blocked: %s", reason)
	}
	visible := screenSnapshot{
		Windows: []proto.PersonaControlScreenWindow{{AppName: "pinentry-gtk-2", Title: "pinentry", OnScreen: true}},
	}
	if protected, reason := screenProtected(visible); !protected || !strings.Contains(reason, "pinentry") {
		t.Fatalf("visible protected window not blocked: %v %q", protected, reason)
	}
	background := screenSnapshot{
		Apps: []proto.PersonaControlScreenApp{{Name: "gnome-keyring-daemon", Bundle: "gnome-keyring", Running: true}},
	}
	if protected, reason := screenProtected(background); protected {
		t.Fatalf("background keyring daemon blocked: %s", reason)
	}
	active := screenSnapshot{
		Apps: []proto.PersonaControlScreenApp{{Name: "1Password", Bundle: "com.1password.1password", Running: true, Active: true}},
	}
	if protected, reason := screenProtected(active); !protected || !strings.Contains(reason, "1Password") {
		t.Fatalf("active protected app not blocked: %v %q", protected, reason)
	}
}

func TestRapidProtectedWindowFailClosed(t *testing.T) {
	sensitiveApps := []string{"polkit-gnome-authentication-agent-1", "pinentry-gtk-2", "gnome-keyring", "kwalletmanager5", "ssh-askpass", "1Password", "Bitwarden", "KeePassXC", "System Settings", "gnome-control-center"}
	benignApps := []string{"TextEdit", "Firefox", "Terminal", "Calculator"}
	sensitiveTitles := []string{"Authentication Required", "Unlock Keyring", "pinentry", "System Settings"}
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
			if onScreen && isProtectedLinuxWindow(app, title) {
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
			if active && isProtectedLinuxApp(name, "") {
				protected = true
			}
		}
		locked := rapid.Bool().Draw(rt, "locked")
		known := rapid.Bool().Draw(rt, "known")
		platform.setScreen(screen, nil)
		platform.setLock(lockState{Locked: locked, Known: known}, nil)
		srv := newServer(platform)
		ctx := context.Background()

		res := srv.handle(ctx, proto.PersonaControlRequest{Op: "open_lease", Session: "s1", App: "TextEdit", ApprovalRevision: 1})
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
		platform.setScreen(screenSnapshot{Windows: []proto.PersonaControlScreenWindow{{AppName: "pinentry-gtk-2", Title: "pinentry", OnScreen: true}}}, nil)
		act := srv.handle(ctx, proto.PersonaControlRequest{
			Op: "act", Session: "s1", App: "TextEdit", LeaseEpoch: res.LeaseEpoch, ApprovalRevision: 1,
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
