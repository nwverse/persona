package linktray

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

func TestBrowserURLPrefersLiveWebURLAndKeepsProxyPath(t *testing.T) {
	s := running(link.Status{
		State: "connected", Mode: link.ModeActive, Address: "https://192.0.2.10:8443/other",
		Attention: &link.Attention{WebURL: "https://hub.example.com/persona/"},
	})
	s.Config.Endpoints = []link.Endpoint{{URL: "https://saved.example.com/wrong", Kind: "lan"}}
	if got, want := BrowserURL(s), "https://hub.example.com/persona/"; got != want {
		t.Fatalf("BrowserURL = %q, want %q", got, want)
	}
}

func TestBrowserURLUsesConnectedAddressWithoutCredentialsOrQuery(t *testing.T) {
	s := running(link.Status{
		State: "connected", Mode: link.ModeActive,
		Address: "https://user:secret@hub.example.com:8443/persona/?token=pair#credential",
	})
	if got, want := BrowserURL(s), "https://hub.example.com:8443/persona/"; got != want {
		t.Fatalf("BrowserURL = %q, want %q", got, want)
	}
}

func TestBrowserURLFallsBackToHighestRankedSavedEndpoint(t *testing.T) {
	s := Snapshot{Now: now, Config: paired()}
	s.Config.Endpoints = []link.Endpoint{
		{URL: "https://name.example.com/wrong", Kind: "name"},
		{URL: "https://user:secret@192.0.2.10:8443/persona/?token=pair#credential", Kind: "lan", Manual: true},
	}
	if got, want := BrowserURL(s), "https://192.0.2.10:8443/persona/"; got != want {
		t.Fatalf("BrowserURL = %q, want %q", got, want)
	}
}

func TestBrowserURLConnectedSSHUsesSavedWebURL(t *testing.T) {
	s := running(link.Status{State: "connected", Mode: link.ModeActive, Kind: "ssh", Address: "user@example.com"})
	s.Config.Endpoints = []link.Endpoint{{URL: "https://hub.example.com/persona/", Kind: "name"}}
	if got, want := BrowserURL(s), "https://hub.example.com/persona/"; got != want {
		t.Fatalf("BrowserURL = %q, want %q", got, want)
	}
}

func TestBrowserURLPassiveUsesOnlyTheCurrentServerURL(t *testing.T) {
	c := paired()
	c.Mode = link.ModePassive
	c.Passive = &link.Passive{TokenSHA256: "hash"}
	s := Snapshot{Now: now, Running: true, Config: c, Status: &link.SavedStatus{Status: link.Status{
		State: "listening", Mode: link.ModePassive,
		Attention: &link.Attention{WebURL: "https://hub.example.com/persona/"},
	}}}
	if got, want := BrowserURL(s), "https://hub.example.com/persona/"; got != want {
		t.Fatalf("BrowserURL = %q, want %q", got, want)
	}
	s.Status.Attention = nil
	if got := BrowserURL(s); got != "" {
		t.Fatalf("passive mode used the active pairing's saved endpoint: %q", got)
	}
}

func TestBrowserURLHidesWhenNoSafeURLIsKnown(t *testing.T) {
	saved := paired()
	cases := map[string]Snapshot{
		"unpaired":         {Now: now, Running: true, Status: &link.SavedStatus{Status: link.Status{State: "unpaired"}}, Config: saved},
		"never paired":     {Now: now, Config: &link.Config{Endpoints: []link.Endpoint{{URL: "https://hub.example.com", Kind: "name"}}}},
		"no endpoints":     {Now: now, Config: &link.Config{Token: "t", Machine: "desk", FP: "fp"}},
		"passive unpaired": {Now: now, Config: &link.Config{Mode: link.ModePassive, Endpoints: []link.Endpoint{{URL: "https://hub.example.com", Kind: "name"}}}},
	}
	for name, s := range cases {
		if got := BrowserURL(s); got != "" {
			t.Errorf("%s: BrowserURL = %q, want empty", name, got)
		}
	}
}

func TestSanitizedBrowserURLRejectsAmbiguousURLs(t *testing.T) {
	for _, raw := range []string{
		"",
		"https://hub.example.com/white space",
		"https://hub.example.com\\@other.example.com",
		"https://",
		"ftp://hub.example.com/persona/",
		"persona://link?token=secret",
		"wss://hub.example.com/persona/",
	} {
		if got := sanitizedBrowserURL(raw); got != "" {
			t.Errorf("sanitizedBrowserURL(%q) = %q, want empty", raw, got)
		}
	}
	if got, want := sanitizedBrowserURL("http://127.0.0.1:18660/persona/"), "http://127.0.0.1:18660/persona/"; got != want {
		t.Fatalf("sanitizedBrowserURL = %q, want %q", got, want)
	}
	if got, want := sanitizedBrowserURL("https://hub.example.com/%2Fproxy/"), "https://hub.example.com/%2Fproxy/"; got != want {
		t.Fatalf("sanitizedBrowserURL = %q, want %q", got, want)
	}
}

func TestBrowserActionMatchesMacAndIsLocalized(t *testing.T) {
	s := running(link.Status{
		State: "connected", Mode: link.ModeActive,
		Attention: &link.Attention{WebURL: "https://hub.example.com/persona/"},
	})
	s.Config.ShowBrowserInMenu = true
	want := map[i18n.Lang]string{
		i18n.En:     "Open Persona in Browser",
		i18n.ZhHans: "在浏览器中打开 Persona",
		i18n.Ja:     "ブラウザで Persona を開く",
	}
	for lang, label := range want {
		v := Build(lang, s)
		a := action(v, ActBrowser)
		if a.ID == "" || a.Label != label || a.Icon != "globe" {
			t.Errorf("%s browser action = %+v", lang, a)
		}
		if len(v.Actions) < 3 || v.Actions[0].ID != ActReconnect || v.Actions[1].ID != ActBrowser || v.Actions[2].ID != ActPair {
			t.Errorf("%s action order = %+v", lang, v.Actions)
		}
		if got := MenuLabels(lang)[ActBrowser]; got != label {
			t.Errorf("%s context-menu label = %q, want %q", lang, got, label)
		}
	}
	if action(Build(i18n.En, Snapshot{Now: now}), ActBrowser).ID != "" {
		t.Fatal("browser action shown without a URL")
	}
}

func TestBrowserActionRequiresExplicitEnablement(t *testing.T) {
	s := running(link.Status{State: "connected", Mode: link.ModeActive,
		Attention: &link.Attention{WebURL: "https://hub.example.com/persona/"}})
	if got := action(Build(i18n.En, s), ActBrowser); got.ID != "" {
		t.Fatalf("browser action shown before opt-in: %+v", got)
	}
	s.Config.ShowBrowserInMenu = true
	if got := action(Build(i18n.En, s), ActBrowser); got.ID != ActBrowser {
		t.Fatalf("browser action hidden after opt-in: %+v", got)
	}
	s.Config.Endpoints = nil
	s.Config.ShowBrowserInMenu = true
	s.Status = &link.SavedStatus{Status: link.Status{State: "unpaired", Mode: link.ModeActive}}
	if got := action(Build(i18n.En, s), ActBrowser); got.ID != "" {
		t.Fatalf("browser action shown while unpaired: %+v", got)
	}
}
