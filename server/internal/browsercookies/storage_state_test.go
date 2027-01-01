package browsercookies

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidateStorageStateOrigin(t *testing.T) {
	for _, tc := range []struct {
		raw, wantOrigin, wantSite string
	}{
		{"https://example.com", "https://example.com", "example.com"},
		{"https://www.example.com", "https://www.example.com", "example.com"},
		{"https://Example.COM:8443/", "https://example.com:8443", "example.com"},
		{"https://shop.demo.co.uk", "https://shop.demo.co.uk", "demo.co.uk"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080", "127.0.0.1"},
		{"http://localhost", "http://localhost", "localhost"},
		{"http://[::1]:3000/", "http://[::1]:3000", "::1"},
		{"https://localhost", "https://localhost", "localhost"},
	} {
		origin, site, err := ValidateStorageStateOrigin(tc.raw)
		if err != nil || origin != tc.wantOrigin || site != tc.wantSite {
			t.Errorf("ValidateStorageStateOrigin(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.raw, origin, site, err, tc.wantOrigin, tc.wantSite)
		}
	}
	for _, bad := range []string{
		"", " https://example.com", "https://example.com ", "http://example.com", "ftp://example.com",
		"https://user@example.com", "https://user:pass@example.com", "https://example.com/path",
		"https://example.com//", "https://example.com?x=1", "https://example.com#frag", "https://example.com?",
		"https://example.com#", "https://example.com\\path", "https://example.com:0", "https://example.com:70000",
		"https://example.com:abc", "https://example.com.", "https://-bad.example.com", "https://exa\x01mple.com",
		"https://example.com%2f.evil.com", "https://[::1", "https://[example.com]", "https://com",
		"https://1.2.3.4",
	} {
		if origin, site, err := ValidateStorageStateOrigin(bad); err == nil {
			t.Errorf("ValidateStorageStateOrigin(%q) = (%q, %q, nil), want error", bad, origin, site)
		}
	}
}

func TestValidateStorageStateSites(t *testing.T) {
	got, err := ValidateStorageStateSites([]string{"Example.COM", ".www.example.com", "localhost", "[::1]", "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com", "localhost", "::1", "127.0.0.1"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidateStorageStateSites = %q, want %q", got, want)
	}
	for _, bad := range [][]string{nil, {""}, {" example.com"}, {"exa\x01mple.com"}, {"co.uk"}, {"*.example.com"}, {"example.com."}} {
		if _, err := ValidateStorageStateSites(bad); err == nil {
			t.Errorf("ValidateStorageStateSites(%q) accepted", bad)
		}
	}
}

func storageOrigin(out string, items int) browsercookieswire.StorageStateOrigin {
	ls := make([]browsercookieswire.StorageStateItem, items)
	for i := range ls {
		ls[i] = browsercookieswire.StorageStateItem{Name: "k", Value: "v"}
	}
	return browsercookieswire.StorageStateOrigin{Origin: out, LocalStorage: ls}
}

func TestValidateStorageStateQuotasAndMembership(t *testing.T) {
	base := proto.BrowserStorageState{
		Sites:   []string{"example.com"},
		Cookies: []proto.BrowserCookie{{Name: "sid", Value: "v", Domain: ".example.com"}},
		Origins: []browsercookieswire.StorageStateOrigin{storageOrigin("https://www.example.com", 2)},
	}
	got, err := ValidateStorageState(base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Origins[0].Origin != "https://www.example.com" || len(got.Origins[0].LocalStorage) != 2 {
		t.Fatalf("validated = %+v", got)
	}

	origins20 := make([]browsercookieswire.StorageStateOrigin, MaxStorageStateOrigins)
	for i := range origins20 {
		origins20[i] = storageOrigin("https://o"+string(rune('a'+i))+".example.com", 1)
	}
	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: origins20}); err != nil {
		t.Fatalf("%d origins rejected: %v", MaxStorageStateOrigins, err)
	}
	origins21 := append(slices.Clone(origins20), storageOrigin("https://overflow.example.com", 1))
	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: origins21}); err == nil {
		t.Fatalf("%d origins accepted", MaxStorageStateOrigins+1)
	}

	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{storageOrigin("https://example.com", MaxLocalStorageKeys)}}); err != nil {
		t.Fatalf("%d keys rejected: %v", MaxLocalStorageKeys, err)
	}
	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{storageOrigin("https://example.com", MaxLocalStorageKeys+1)}}); err == nil {
		t.Fatalf("%d keys accepted", MaxLocalStorageKeys+1)
	}
	maxItem := browsercookieswire.StorageStateItem{Name: "k", Value: strings.Repeat("x", MaxLocalStorageOriginBytes-1)}
	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{{Origin: "https://example.com", LocalStorage: []browsercookieswire.StorageStateItem{maxItem}}}}); err != nil {
		t.Fatalf("exact byte limit rejected: %v", err)
	}
	maxItem.Value += "x"
	if _, err := ValidateStorageState(proto.BrowserStorageState{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{{Origin: "https://example.com", LocalStorage: []browsercookieswire.StorageStateItem{maxItem}}}}); err == nil {
		t.Fatal("oversized localStorage accepted")
	}

	for _, bad := range []proto.BrowserStorageState{
		{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{storageOrigin("https://app.example.org", 1)}},
		{Sites: []string{"example.com"}, Cookies: []proto.BrowserCookie{{Name: "sid", Value: "v", Domain: ".example.org"}}},
		{Sites: []string{"example.com"}, Origins: []browsercookieswire.StorageStateOrigin{storageOrigin("https://a.example.com", 1), storageOrigin("https://A.EXAMPLE.COM/", 1)}},
		{Sites: []string{"example.com"}},
		{Sites: []string{"example.com"}, Cookies: []proto.BrowserCookie{{Name: "", Value: "v", Domain: "example.com"}}},
		{Sites: []string{"example.com"}, Cookies: []proto.BrowserCookie{{Name: "sid", Value: strings.Repeat("v", MaxCookieValueBytes+1), Domain: "example.com"}}},
	} {
		if _, err := ValidateStorageState(bad); err == nil {
			t.Fatalf("invalid payload accepted: %+v", bad)
		}
	}
}

func TestStorageStateOriginProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.StringMatching(`[a-z][a-z0-9-]{0,6}[a-z0-9]`).Draw(rt, "sub")
		base := rapid.SampledFrom([]string{"example.com", "example.org", "demo.co.uk"}).Draw(rt, "base")
		host := sub + "." + base
		mutated := rapid.SampledFrom([]string{"valid", "http", "path", "query", "fragment", "userinfo", "scheme"}).Draw(rt, "mutation")
		raw := "https://" + host
		switch mutated {
		case "http":
			raw = "http://" + host
		case "path":
			raw += "/x"
		case "query":
			raw += "?a=1"
		case "fragment":
			raw += "#f"
		case "userinfo":
			raw = "https://u@" + host
		case "scheme":
			raw = "ftp://" + host
		}
		origin, site, err := ValidateStorageStateOrigin(raw)
		if mutated != "valid" {
			if err == nil {
				rt.Fatalf("%s accepted as %q %q", raw, origin, site)
			}
			return
		}
		if origin != "https://"+host || site != base {
			rt.Fatalf("valid %q = (%q, %q), want (%q, %q)", raw, origin, site, "https://"+host, base)
		}
	})
}

func TestStorageStateByteQuotaProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nameLen := rapid.IntRange(0, 64).Draw(rt, "nameLen")
		valueLen := MaxLocalStorageOriginBytes - nameLen + rapid.IntRange(-2, 2).Draw(rt, "delta")
		if valueLen < 0 {
			valueLen = 0
		}
		total := nameLen + valueLen
		items := []browsercookieswire.StorageStateItem{{Name: strings.Repeat("n", nameLen), Value: strings.Repeat("v", valueLen)}}
		_, err := ValidateStorageState(proto.BrowserStorageState{
			Sites:   []string{"example.com"},
			Origins: []browsercookieswire.StorageStateOrigin{{Origin: "https://example.com", LocalStorage: items}},
		})
		if total > MaxLocalStorageOriginBytes && err == nil {
			rt.Fatalf("%d bytes accepted", total)
		}
		if total <= MaxLocalStorageOriginBytes && err != nil {
			rt.Fatalf("%d bytes rejected: %v", total, err)
		}
	})
}

func TestValidateStorageStateLoopbackCookie(t *testing.T) {
	for _, tc := range []struct{ site, domain string }{
		{"localhost", "localhost"},
		{"localhost", ".localhost"},
		{"127.0.0.1", "127.0.0.1"},
		{"::1", "[::1]"},
	} {
		got, err := ValidateStorageState(proto.BrowserStorageState{
			Sites:   []string{tc.site},
			Cookies: []proto.BrowserCookie{{Name: "sid", Value: "local-secret-value", Domain: tc.domain}},
		})
		if err != nil || len(got.Cookies) != 1 {
			t.Fatalf("loopback cookie site=%q domain=%q: got %+v err=%v", tc.site, tc.domain, got, err)
		}
	}
	_, err := ValidateStorageState(proto.BrowserStorageState{
		Sites:   []string{"example.com"},
		Cookies: []proto.BrowserCookie{{Name: "sid", Value: "local-secret-value", Domain: "localhost"}},
	})
	if err == nil {
		t.Fatal("localhost cookie accepted for example.com sites")
	}
	if strings.Contains(err.Error(), "local-secret-value") {
		t.Fatalf("loopback cookie error leaked value: %v", err)
	}
}

func TestStorageStateClearOrigins(t *testing.T) {
	cookies := []browsercookieswire.CDPFullCookie{
		{Name: "a", Domain: ".www.example.com"},
		{Name: "b", Domain: "shop.example.org"},
		{Name: "c", Domain: "other.test"},
	}
	got := StorageStateClearOrigins(cookies, []string{"example.com"}, false)
	want := []string{"http://example.com", "http://www.example.com", "https://example.com", "https://www.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("site clear origins = %q, want %q", got, want)
	}
	all := StorageStateClearOrigins(cookies, nil, true)
	if !slices.Contains(all, "https://shop.example.org") || !slices.Contains(all, "http://example.org") || !slices.Contains(all, "https://other.test") {
		t.Fatalf("all clear origins missing domains: %q", all)
	}
}
