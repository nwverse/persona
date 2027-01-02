package devicecontrol

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRefuseAwayBrowser(t *testing.T) {
	t.Run("refuses away mac browser after live recheck", func(t *testing.T) {
		refreshed := 0
		b := &proto.Browser{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Studio Mac", b, nil,
			func(context.Context) *proto.Browser { refreshed++; return b }, nil)
		if refreshed != 1 {
			t.Fatalf("refreshBrowser calls = %d, want 1", refreshed)
		}
		if !strings.Contains(got, "Studio Mac") ||
			!strings.Contains(got, "no one is logged in to this Mac's desktop (login window)") ||
			!strings.Contains(got, "Screen Sharing") ||
			strings.Contains(strings.ToLower(got), "automatic login") {
			t.Fatalf("unexpected refusal: %q", got)
		}
	})

	t.Run("recovers when user signed in before retry", func(t *testing.T) {
		b := &proto.Browser{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Studio Mac", b, nil,
			func(context.Context) *proto.Browser { return &proto.Browser{Enabled: true, Desktop: "active"} }, nil)
		if got != "" {
			t.Fatalf("expected recovery after sign-in, got %q", got)
		}
	})

	t.Run("falls back to computer desktop on older node without Browser.Desktop", func(t *testing.T) {
		refreshedComputer := 0
		b := &proto.Browser{Enabled: true}
		c := &proto.Computer{Enabled: true, Desktop: "away"}
		got := RefuseAwayBrowser(context.Background(), "darwin", "Old Mac", b, c,
			func(context.Context) *proto.Browser {
				t.Fatal("should not refresh browser when Browser.Desktop is empty")
				return b
			},
			func(context.Context) *proto.Computer { refreshedComputer++; return c })
		if refreshedComputer != 1 || !strings.Contains(got, "no one is logged in to this Mac's desktop (login window)") {
			t.Fatalf("fallback refusal = (%d, %q)", refreshedComputer, got)
		}
	})

	t.Run("windows locked and away refuse without mac guidance", func(t *testing.T) {
		for _, state := range []string{"locked", "away"} {
			refreshed := 0
			b := &proto.Browser{Enabled: true, Desktop: state}
			got := RefuseAwayBrowser(context.Background(), "windows", "Studio PC", b, nil,
				func(context.Context) *proto.Browser { refreshed++; return b }, nil)
			if refreshed != 1 {
				t.Fatalf("%s refreshBrowser calls = %d, want 1", state, refreshed)
			}
			lower := strings.ToLower(got)
			wantState := "locked"
			if state == "away" {
				wantState = "no one is logged in"
			}
			if !strings.Contains(got, "Studio PC") || !strings.Contains(got, "Windows desktop") ||
				!strings.Contains(lower, wantState) || strings.Contains(got, "Mac") || strings.Contains(got, "Screen Sharing") ||
				strings.Contains(got, "VNC") || strings.Contains(lower, "automatic login") {
				t.Fatalf("%s refusal = %q", state, got)
			}
		}
	})

	t.Run("windows recovers when desktop becomes active", func(t *testing.T) {
		b := &proto.Browser{Enabled: true, Desktop: "locked"}
		got := RefuseAwayBrowser(context.Background(), "windows", "Studio PC", b, nil,
			func(context.Context) *proto.Browser { return &proto.Browser{Enabled: true, Desktop: "active"} }, nil)
		if got != "" {
			t.Fatalf("expected recovery after unlock, got %q", got)
		}
	})

	t.Run("windows falls back to computer desktop", func(t *testing.T) {
		refreshed := 0
		b := &proto.Browser{Enabled: true}
		c := &proto.Computer{Enabled: true, Desktop: "locked"}
		got := RefuseAwayBrowser(context.Background(), "windows", "Old PC", b, c,
			func(context.Context) *proto.Browser {
				t.Fatal("should not refresh browser when Browser.Desktop is empty")
				return b
			},
			func(context.Context) *proto.Computer { refreshed++; return c })
		if refreshed != 1 || !strings.Contains(got, "Old PC") || !strings.Contains(strings.ToLower(got), "locked") {
			t.Fatalf("fallback refusal = (%d, %q)", refreshed, got)
		}
	})

	t.Run("allows active, locked, empty, and linux cdp without refreshing", func(t *testing.T) {
		cases := []struct {
			name string
			goos string
			b    *proto.Browser
			c    *proto.Computer
		}{
			{"active mac", "darwin", &proto.Browser{Enabled: true, Desktop: "active"}, &proto.Computer{Desktop: "away"}},
			{"locked mac", "darwin", &proto.Browser{Enabled: true, Desktop: "locked"}, nil},
			{"old node unreported", "darwin", &proto.Browser{Enabled: true}, nil},
			{"linux cdp", "linux", &proto.Browser{Enabled: true, Backend: "cdp", Desktop: "away"}, &proto.Computer{Desktop: "away"}},
			{"active windows", "windows", &proto.Browser{Enabled: true, Desktop: "active"}, &proto.Computer{Desktop: "locked"}},
			{"unknown windows", "windows", &proto.Browser{Enabled: true}, nil},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := RefuseAwayBrowser(context.Background(), tc.goos, "Box", tc.b, tc.c,
					func(context.Context) *proto.Browser { t.Fatal("unexpected browser refresh"); return tc.b },
					func(context.Context) *proto.Computer { t.Fatal("unexpected computer refresh"); return tc.c })
				if got != "" {
					t.Fatalf("got refusal %q, want empty", got)
				}
			})
		}
	})
}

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
	for _, goos := range []string{"windows", "Windows", " WINDOWS ", "\tWiNdOwS\n"} {
		for _, b := range []*proto.Browser{nil, {}, {Backend: "ego"}} {
			if got := SecretFillRefusal(goos, b); got != windowsSecretFillRefusal {
				t.Fatalf("Windows refusal for goos %q browser %+v = %q", goos, b, got)
			}
		}
	}
	for _, goos := range []string{"darwin", " Darwin "} {
		for _, b := range []*proto.Browser{nil, {}, {Backend: "ego"}} {
			if got := SecretFillRefusal(goos, b); got != "" {
				t.Fatalf("macOS refusal for goos %q browser %+v = %q, want empty", goos, b, got)
			}
		}
	}
	for _, goos := range []string{"linux", "", " ", "freebsd"} {
		for _, b := range []*proto.Browser{nil, {}, {Backend: "ego"}} {
			if got := SecretFillRefusal(goos, b); got != linuxCDPSecretFillRefusal {
				t.Fatalf("other-platform refusal for goos %q browser %+v = %q", goos, b, got)
			}
		}
	}
	for _, goos := range []string{"windows", " Windows ", "darwin", "linux", ""} {
		if got := SecretFillRefusal(goos, &proto.Browser{Backend: "cdp"}); got != linuxCDPSecretFillRefusal {
			t.Fatalf("CDP precedence refusal for goos %q = %q", goos, got)
		}
	}
	for _, forbidden := range []string{"Mac", "Screen Sharing", "VNC"} {
		if strings.Contains(windowsSecretFillRefusal, forbidden) {
			t.Fatalf("Windows secret refusal carries other-platform guidance %q: %q", forbidden, windowsSecretFillRefusal)
		}
	}
}

func mixedBrowserOSCase(s string) string {
	b := []byte(s)
	for i := range b {
		if i%2 == 0 {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

func drawBrowserOS(rt *rapid.T, label string) string {
	base := rapid.SampledFrom([]string{"darwin", "linux", "windows", "freebsd", ""}).Draw(rt, label+"Base")
	if base == "" {
		return rapid.SampledFrom([]string{"", " ", "\t\n", " \n\t "}).Draw(rt, label+"Blank")
	}
	if rapid.Bool().Draw(rt, label+"Random") {
		raw := rapid.StringMatching(`[A-Za-z0-9_ -]{0,16}`).Draw(rt, label+"Raw")
		return rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, label+"Prefix") +
			raw + rapid.SampledFrom([]string{"", " ", "\n"}).Draw(rt, label+"Suffix")
	}
	variant := rapid.SampledFrom([]string{base, strings.ToUpper(base), mixedBrowserOSCase(base)}).Draw(rt, label+"Case")
	return rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, label+"Prefix") +
		variant + rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(rt, label+"Suffix")
}

func drawBrowserForRapid(rt *rapid.T, label string) proto.Browser {
	note := rapid.SampledFrom([]string{
		"",
		"ego-browser did not run successfully: exit status 1",
		"machine mapping macro",
		"Macro step completed",
		"ego lite is not installed on this Mac; Touch ID and /Applications/ego lite.app",
		"Open Screen Sharing on this Mac",
		"Finish ego lite setup on macOS",
		"\u89e6\u63a7 ID required",
		"\u5c4f\u5e55\u5171\u4eab to this Mac",
		"\u8fd9\u53f0 Mac needs setup",
		"biometrickitd failed",
		"deprecated ego lite.app bundle",
		"check /Applications/ego lite.app",
	}).Draw(rt, label+"Note")
	return proto.Browser{
		Backend:    rapid.SampledFrom([]string{"", "cdp", "ego", "windows"}).Draw(rt, label+"Backend"),
		ScreenPath: rapid.SampledFrom([]string{"", "/screen/evil", "/screen/mid"}).Draw(rt, label+"ScreenPath"),
		Desktop:    rapid.SampledFrom([]string{"", "active", "locked", "away", "spoofed"}).Draw(rt, label+"Desktop"),
		Installed:  rapid.Bool().Draw(rt, label+"Installed"),
		SetUp:      rapid.Bool().Draw(rt, label+"SetUp"),
		Ready:      rapid.Bool().Draw(rt, label+"Ready"),
		Note:       note,
	}
}

func TestRapidBrowserPlatformGates(t *testing.T) {
	capPool := append([]string{"other"}, nodeproto.Announced...)
	rapid.Check(t, func(rt *rapid.T) {
		goos := drawBrowserOS(rt, "goos")
		norm := normalizeBrowserOS(goos)
		caps := rapid.SliceOf(rapid.SampledFrom(capPool)).Draw(rt, "caps")
		hasCap := func(c string) bool { return slices.Contains(caps, c) }

		wantSupports := norm == "darwin" || norm == "linux" ||
			(norm == "windows" && slices.Contains(caps, nodeproto.BrowserWindowsEgoV1))
		if got := SupportsOS(goos, hasCap); got != wantSupports {
			rt.Fatalf("SupportsOS(%q, caps=%v) = %v, want %v", goos, caps, got, wantSupports)
		}
		if got := SupportsOS(goos, nil); got != (norm == "darwin" || norm == "linux") {
			rt.Fatalf("SupportsOS(%q, nil) = %v", goos, got)
		}

		wantProject := norm == "darwin" || norm == "linux"
		if got := ProjectBrowserInMachineExtras(goos); got != wantProject {
			rt.Fatalf("ProjectBrowserInMachineExtras(%q) = %v, want %v", goos, got, wantProject)
		}

		b := drawBrowserForRapid(rt, "b")
		clamped := ClampStatus(goos, b)
		if clamped.Backend != "" || clamped.ScreenPath != "" {
			rt.Fatalf("ClampStatus(%q) left Backend/ScreenPath: %+v", goos, clamped)
		}
		if norm != "windows" {
			if clamped.Desktop != b.Desktop || clamped.Note != b.Note ||
				clamped.Installed != b.Installed || clamped.SetUp != b.SetUp || clamped.Ready != b.Ready {
				rt.Fatalf("ClampStatus(%q) changed non-Windows status: in=%+v out=%+v", goos, b, clamped)
			}
		} else {
			wantDesktop := b.Desktop
			if wantDesktop != "active" && wantDesktop != "locked" && wantDesktop != "away" {
				wantDesktop = ""
			}
			if clamped.Desktop != wantDesktop {
				rt.Fatalf("ClampStatus(windows) desktop = %q, want %q", clamped.Desktop, wantDesktop)
			}
			if hasMacOnlyBrowserCopy(clamped.Note) {
				rt.Fatalf("ClampStatus(windows) leaked macOS note markers: %q", clamped.Note)
			}
			if hasMacOnlyBrowserCopy(b.Note) && clamped.Note == b.Note {
				rt.Fatalf("ClampStatus(windows) did not replace macOS note: %q", b.Note)
			}
			for _, marker := range []string{
				"macOS", "Touch ID", "biometrickitd", "ego lite.app", "/Applications", "Screen Sharing",
				"\u89e6\u63a7 ID", "\u5c4f\u5e55\u5171\u4eab", "\u8fd9\u53f0 Mac",
			} {
				if strings.Contains(clamped.Note, marker) {
					rt.Fatalf("ClampStatus(windows) note contains %q: %q", marker, clamped.Note)
				}
			}
		}

		expectedSecret := func(cdp bool) string {
			switch {
			case cdp:
				return linuxCDPSecretFillRefusal
			case norm == "darwin":
				return ""
			case norm == "windows":
				return windowsSecretFillRefusal
			default:
				return linuxCDPSecretFillRefusal
			}
		}
		if got := SecretFillRefusal(goos, &b); got != expectedSecret(b.Backend == "cdp") {
			rt.Fatalf("SecretFillRefusal(%q, %+v) = %q, want %q", goos, b, got, expectedSecret(b.Backend == "cdp"))
		}
		if got := SecretFillRefusal(goos, nil); got != expectedSecret(false) {
			rt.Fatalf("SecretFillRefusal(%q, nil) = %q, want %q", goos, got, expectedSecret(false))
		}
		for _, forbidden := range []string{"Mac", "Screen Sharing", "VNC"} {
			if strings.Contains(windowsSecretFillRefusal, forbidden) {
				rt.Fatalf("Windows secret refusal carries %q: %q", forbidden, windowsSecretFillRefusal)
			}
		}
	})
}

func expectedBrowserDesktopBlock(goos string, b *proto.Browser, c *proto.Computer) string {
	switch normalizeBrowserOS(goos) {
	case "darwin":
		if b == nil || b.Backend == "cdp" {
			return ""
		}
		state := b.Desktop
		if state == "" && c != nil {
			state = c.Desktop
		}
		if state == "away" {
			return "away"
		}
	case "windows":
		if b == nil || b.Backend == "cdp" {
			return ""
		}
		state := b.Desktop
		if state == "" && c != nil {
			state = c.Desktop
		}
		if state == "locked" || state == "away" {
			return state
		}
	}
	return ""
}

func TestRapidRefuseAwayBrowserInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		goos := drawBrowserOS(rt, "goos")
		norm := normalizeBrowserOS(goos)
		var b *proto.Browser
		if rapid.Bool().Draw(rt, "hasBrowser") {
			bb := drawBrowserForRapid(rt, "b")
			b = &bb
		}
		var c *proto.Computer
		if rapid.Bool().Draw(rt, "hasComputer") {
			c = &proto.Computer{
				Enabled: rapid.Bool().Draw(rt, "cEnabled"),
				Desktop: rapid.SampledFrom([]string{"", "active", "locked", "away", "spoofed"}).Draw(rt, "cDesktop"),
			}
		}
		machine := rapid.SampledFrom([]string{"Studio PC", "Box", "Mac 1"}).Draw(rt, "machine")
		block := expectedBrowserDesktopBlock(goos, b, c)
		got := RefuseAwayBrowser(context.Background(), goos, machine, b, c, nil, nil)
		if block == "" {
			if got != "" {
				rt.Fatalf("RefuseAwayBrowser(%q, %+v, %+v) = %q, want empty", goos, b, c, got)
			}
		} else {
			if got == "" {
				rt.Fatalf("RefuseAwayBrowser(%q, %+v, %+v) returned empty refusal", goos, b, c)
			}
			if !strings.Contains(got, machine) {
				rt.Fatalf("refusal %q does not name machine %q", got, machine)
			}
			if norm == "windows" {
				if !strings.Contains(got, "Windows desktop") || strings.Contains(got, "Mac") ||
					strings.Contains(got, "Screen Sharing") || strings.Contains(got, "VNC") {
					rt.Fatalf("Windows refusal for %q/%+v = %q", goos, c, got)
				}
			} else if !strings.Contains(got, "no one is logged in to this Mac's desktop (login window)") ||
				!strings.Contains(got, "Screen Sharing") {
				rt.Fatalf("macOS refusal for %q/%+v = %q", goos, c, got)
			}
		}

		recover := rapid.Bool().Draw(rt, "recover")
		browserRefreshes, computerRefreshes := 0, 0
		gotRefresh := RefuseAwayBrowser(context.Background(), goos, machine, b, c,
			func(context.Context) *proto.Browser {
				browserRefreshes++
				if recover {
					return &proto.Browser{Desktop: "active"}
				}
				if b != nil {
					clone := *b
					return &clone
				}
				return &proto.Browser{Desktop: "locked"}
			},
			func(context.Context) *proto.Computer {
				computerRefreshes++
				if recover {
					return &proto.Computer{Desktop: "active"}
				}
				if c != nil {
					clone := *c
					return &clone
				}
				return &proto.Computer{Desktop: "locked"}
			})
		refreshes := browserRefreshes + computerRefreshes
		if block == "" {
			if gotRefresh != "" || refreshes != 0 {
				rt.Fatalf("unblocked RefuseAwayBrowser(%q, %+v, %+v) = %q with %d refreshes", goos, b, c, gotRefresh, refreshes)
			}
		} else if refreshes != 1 {
			rt.Fatalf("blocked RefuseAwayBrowser(%q, %+v, %+v) used %d refreshes, want 1", goos, b, c, refreshes)
		} else if recover && gotRefresh != "" {
			rt.Fatalf("recovered RefuseAwayBrowser(%q, %+v, %+v) = %q, want empty", goos, b, c, gotRefresh)
		} else if !recover && gotRefresh == "" {
			rt.Fatalf("unrecovered RefuseAwayBrowser(%q, %+v, %+v) returned empty", goos, b, c)
		}
	})
}
