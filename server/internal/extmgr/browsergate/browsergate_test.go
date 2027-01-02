package browsergate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupportsOSGatesWindowsOnCapability(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		called := false
		if !SupportsOS(goos, func(string) bool {
			called = true
			return false
		}) {
			t.Fatalf("SupportsOS(%q) = false, want true", goos)
		}
		if called {
			t.Fatalf("SupportsOS(%q) consulted the Windows capability", goos)
		}
		if !SupportsOS(goos, nil) {
			t.Fatalf("SupportsOS(%q, nil) = false, want true", goos)
		}
	}
	if SupportsOS("windows", nil) {
		t.Fatal("SupportsOS(windows, nil) = true, want false")
	}
	if SupportsOS("windows", func(capability string) bool { return false }) {
		t.Fatal("SupportsOS(windows) without capability = true, want false")
	}
	var asked string
	if !SupportsOS("windows", func(capability string) bool {
		asked = capability
		return capability == nodeproto.BrowserWindowsEgoV1
	}) {
		t.Fatal("SupportsOS(windows) with capability = false, want true")
	}
	if asked != nodeproto.BrowserWindowsEgoV1 {
		t.Fatalf("SupportsOS(windows) checked capability %q, want %q", asked, nodeproto.BrowserWindowsEgoV1)
	}
	for _, goos := range []string{"", "freebsd", "plan9"} {
		if SupportsOS(goos, func(string) bool { return true }) {
			t.Fatalf("SupportsOS(%q) = true, want false", goos)
		}
	}
}

func TestClampStatusWindowsClampsSpoofedFieldsAndNotes(t *testing.T) {
	for _, tc := range []struct {
		desktop string
		want    string
	}{
		{"active", "active"},
		{"locked", "locked"},
		{"away", "away"},
		{"spoofed", ""},
		{"", ""},
	} {
		got := ClampStatus("windows", proto.Browser{
			Backend: "cdp", ScreenPath: "/screen/evil", Desktop: tc.desktop,
			Installed: true, SetUp: true, Note: "safe Windows note",
		})
		if got.Backend != "" || got.ScreenPath != "" || got.Desktop != tc.want || got.Note != "safe Windows note" {
			t.Fatalf("ClampStatus(windows, desktop=%q) = %+v", tc.desktop, got)
		}
	}

	for _, tc := range []struct {
		name string
		in   proto.Browser
		key  string
	}{
		{
			name: "missing",
			in:   proto.Browser{Note: "ego lite is not installed on this Mac; Touch ID and /Applications/ego lite.app"},
			key:  "hub-browser.rpc_windows_missing",
		},
		{
			name: "setup",
			in:   proto.Browser{Installed: true, Note: "Finish ego lite setup on macOS"},
			key:  "hub-browser.rpc_setup",
		},
		{
			name: "locked",
			in:   proto.Browser{Installed: true, SetUp: true, Desktop: "locked", Note: "This macOS desktop is locked"},
			key:  "hub-browser.rpc_windows_desktop_locked",
		},
		{
			name: "away",
			in:   proto.Browser{Installed: true, SetUp: true, Desktop: "away", Note: "Screen Sharing to this Mac"},
			key:  "hub-browser.rpc_windows_desktop_away",
		},
		{
			name: "unknown",
			in:   proto.Browser{Installed: true, SetUp: true, Desktop: "active", Note: "Open Touch ID settings"},
			key:  "hub-browser.rpc_unknown",
		},
		{
			name: "translated marker",
			in:   proto.Browser{Installed: true, SetUp: true, Desktop: "active", Note: "\u89e6\u63a7 ID required"},
			key:  "hub-browser.rpc_unknown",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClampStatus("windows", tc.in)
			if wantDesktop := clampWindowsDesktop(tc.in.Desktop); got.Desktop != wantDesktop {
				t.Fatalf("desktop = %q, want %q", got.Desktop, wantDesktop)
			}
			want := i18n.T(i18n.En, tc.key)
			if got.Note != want {
				t.Fatalf("note = %q, want %q", got.Note, want)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"Mac", "Touch ID", "/Applications/ego lite.app", "Screen Sharing"} {
				if strings.Contains(string(raw), forbidden) {
					t.Fatalf("sanitized Windows browser JSON carries %q: %s", forbidden, raw)
				}
			}
		})
	}

	for _, note := range []string{
		"",
		"ego-browser did not run successfully: exit status 1",
		"machine mapping macro",
		"Macro step completed",
		"Windows desktop is locked",
	} {
		got := ClampStatus("windows", proto.Browser{Installed: true, SetUp: true, Note: note})
		if got.Note != note {
			t.Fatalf("safe note %q became %q", note, got.Note)
		}
	}
	if got := ClampStatus("windows", proto.Browser{Installed: true, SetUp: true, Note: "Run this on Mac"}); got.Note != i18n.T(i18n.En, "hub-browser.rpc_unknown") {
		t.Fatalf("standalone Mac note leaked: %q", got.Note)
	}
}

func TestClampStatusKeepsMacNoteAndClampsFields(t *testing.T) {
	in := proto.Browser{
		Backend: "cdp", ScreenPath: "/screen/evil", Desktop: "away", Installed: true, SetUp: true,
		Note: "Open Screen Sharing on this Mac",
	}
	got := ClampStatus("darwin", in)
	if got.Backend != "" || got.ScreenPath != "" {
		t.Fatalf("darwin spoofed fields not cleared: %+v", got)
	}
	if got.Desktop != "away" || got.Note != in.Note || !got.Installed || !got.SetUp {
		t.Fatalf("darwin status changed beyond field clamp: %+v", got)
	}
}

func TestSecretFillRefusal(t *testing.T) {
	if got := SecretFillRefusal(&proto.Browser{Backend: "cdp"}, false); got != linuxCDPSecretFillRefusal {
		t.Fatalf("Linux CDP refusal = %q", got)
	}
	if got := SecretFillRefusal(&proto.Browser{Backend: "cdp"}, true); got != linuxCDPSecretFillRefusal {
		t.Fatalf("CDP precedence refusal = %q", got)
	}
	for _, b := range []*proto.Browser{nil, {}, {Backend: "ego"}} {
		if got := SecretFillRefusal(b, true); got != windowsSecretFillRefusal {
			t.Fatalf("Windows refusal for %+v = %q", b, got)
		}
		if got := SecretFillRefusal(b, false); got != "" {
			t.Fatalf("non-Windows non-CDP refusal for %+v = %q, want empty", b, got)
		}
	}
	for _, forbidden := range []string{"Mac", "Screen Sharing", "VNC"} {
		if strings.Contains(windowsSecretFillRefusal, forbidden) {
			t.Fatalf("Windows secret refusal carries other-platform guidance %q: %q", forbidden, windowsSecretFillRefusal)
		}
	}
}
