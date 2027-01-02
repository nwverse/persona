package browsercookies

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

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
		{"https://app.example.com:443/", "https://app.example.com", "example.com"},
		{"http://localhost:80", "http://localhost", "localhost"},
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

func TestValidateStorageStateDefaultPortOriginsCollide(t *testing.T) {
	item := func(name string) browsercookieswire.StorageStateOrigin {
		return browsercookieswire.StorageStateOrigin{Origin: name, LocalStorage: []browsercookieswire.StorageStateItem{{Name: "k", Value: "v"}}}
	}
	// Bare and explicit default-port forms are the same origin and must be caught by the duplicate check.
	for _, origins := range [][]browsercookieswire.StorageStateOrigin{
		{item("https://app.example.com"), item("https://app.example.com:443")},
		{item("http://localhost"), item("http://localhost:80")},
	} {
		_, err := ValidateStorageState(proto.BrowserStorageState{
			Sites:   []string{"example.com", "localhost"},
			Origins: origins,
		})
		if err == nil || !strings.Contains(err.Error(), "duplicate origin") {
			t.Fatalf("default-port equivalents accepted as distinct origins: err=%v", err)
		}
	}
	// Non-default ports remain distinct origins and are preserved.
	got, err := ValidateStorageState(proto.BrowserStorageState{
		Sites: []string{"localhost"},
		Origins: []browsercookieswire.StorageStateOrigin{
			item("http://localhost:3000"),
			item("http://localhost:5173"),
		},
	})
	if err != nil {
		t.Fatalf("distinct loopback ports rejected: %v", err)
	}
	if len(got.Origins) != 2 || got.Origins[0].Origin != "http://localhost:3000" || got.Origins[1].Origin != "http://localhost:5173" {
		t.Fatalf("canonical origins = %+v", got.Origins)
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
	} {
		got, err := ValidateStorageState(proto.BrowserStorageState{
			Sites:   []string{tc.site},
			Cookies: []proto.BrowserCookie{{Name: "sid", Value: "local-secret-value", Domain: tc.domain}},
		})
		if err != nil || len(got.Cookies) != 1 {
			t.Fatalf("loopback cookie site=%q domain=%q: got %+v err=%v", tc.site, tc.domain, got, err)
		}
	}
	// IPv6 loopback cookies cannot be converted to CDP; validation fails closed instead of silently dropping them.
	for _, domain := range []string{"::1", "[::1]"} {
		_, err := ValidateStorageState(proto.BrowserStorageState{
			Sites:   []string{"::1"},
			Cookies: []proto.BrowserCookie{{Name: "sid", Value: "local-secret-value", Domain: domain}},
		})
		if err == nil || !strings.Contains(err.Error(), "IPv6 loopback cookies are not supported") {
			t.Fatalf("IPv6 loopback cookie domain=%q: err=%v", domain, err)
		}
	}
	// IPv6 loopback localStorage origins remain supported without cookies.
	if _, err := ValidateStorageState(proto.BrowserStorageState{
		Sites:   []string{"::1"},
		Origins: []browsercookieswire.StorageStateOrigin{{Origin: "http://[::1]:3000", LocalStorage: []browsercookieswire.StorageStateItem{{Name: "k", Value: "v"}}}},
	}); err != nil {
		t.Fatalf("IPv6 loopback localStorage origin rejected: %v", err)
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
	got := StorageStateClearOrigins(cookies, []string{"example.com"}, false, nil)
	want := []string{"http://example.com", "http://www.example.com", "https://example.com", "https://www.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("site clear origins = %q, want %q", got, want)
	}
	all := StorageStateClearOrigins(cookies, nil, true, nil)
	if !slices.Contains(all, "https://shop.example.org") || !slices.Contains(all, "http://example.org") || !slices.Contains(all, "https://other.test") {
		t.Fatalf("all clear origins missing domains: %q", all)
	}
}

// TestStorageStateClearOriginsScopeAndImported covers the subdomain/apex scope rule and exact imported origins:
// cookie-less subdomains and non-default loopback ports are discovered, while a subdomain request never adds apex.
func TestStorageStateClearOriginsScopeAndImported(t *testing.T) {
	// Apex request example.com discovers a cookie-less subdomain localStorage origin recorded at import time.
	got := StorageStateClearOrigins(
		nil,
		[]string{"example.com"},
		false,
		[]string{"https://app.example.com", "https://app.example.com:443"},
	)
	want := []string{
		"http://example.com",
		"https://app.example.com",
		"https://example.com",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("apex clear with imported subdomain = %q, want %q", got, want)
	}

	// Subdomain request app.example.com must not add apex storage, even for an apex cookie or imported apex origin.
	cookies := []browsercookieswire.CDPFullCookie{{Name: "apex", Domain: "example.com"}}
	got = StorageStateClearOrigins(cookies, []string{"app.example.com"}, false, []string{
		"https://example.com",
		"https://app.example.com",
	})
	want = []string{"http://app.example.com", "https://app.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("subdomain clear leaked apex origins: %q, want %q", got, want)
	}

	// Loopback site clears every exact imported port origin while keeping the default-port synthesized origins.
	got = StorageStateClearOrigins(nil, []string{"localhost"}, false, []string{
		"http://localhost:3000",
		"http://localhost:5173",
	})
	if !slices.Contains(got, "http://localhost:3000") || !slices.Contains(got, "http://localhost:5173") {
		t.Fatalf("loopback clear missing imported port origins: %q", got)
	}
	if slices.Contains(got, "https://localhost:3000") {
		t.Fatalf("imported http origin was widened to https: %q", got)
	}

	// clearAll includes every imported origin regardless of sites.
	all := StorageStateClearOrigins(nil, nil, true, []string{"http://localhost:3000", "https://shop.example.org"})
	if !slices.Contains(all, "http://localhost:3000") || !slices.Contains(all, "https://shop.example.org") {
		t.Fatalf("clearAll missing imported origins: %q", all)
	}
}

// TestStorageStateCookieDualJSONNames verifies Playwright camelCase attributes decode and host-only scope is
// inferred from a dotless domain, while the Persona snake_case keys keep working and explicit values win.
func TestStorageStateCookieDualJSONNames(t *testing.T) {
	raw := `{
		"sites": ["example.com"],
		"cookies": [
			{"name":"host","value":"v1","domain":"app.example.com","httpOnly":true,"sameSite":"Lax","expires":-1},
			{"name":"domain","value":"v2","domain":".example.com","http_only":false,"same_site":"Strict","host_only":false},
			{"name":"explicit","value":"v3","domain":"example.com","hostOnly":false}
		]
	}`
	var in proto.BrowserStorageState
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Cookies) != 3 {
		t.Fatalf("cookies = %d", len(in.Cookies))
	}
	host := in.Cookies[0]
	if !host.HTTPOnly || host.SameSite != "Lax" || !host.HostOnly {
		t.Fatalf("camelCase cookie attributes/hostOnly = %+v", host)
	}
	domain := in.Cookies[1]
	if domain.HTTPOnly || domain.SameSite != "Strict" || domain.HostOnly {
		t.Fatalf("snake_case cookie attributes = %+v", domain)
	}
	explicit := in.Cookies[2]
	if explicit.HostOnly {
		t.Fatalf("explicit hostOnly=false must be respected: %+v", explicit)
	}
	// ToCDP must keep the inferred host-only cookie on its bare host (no leading dot).
	cdp, skipped := ToCDP(in.Cookies, time.Now())
	if skipped != 0 || len(cdp) != 3 {
		t.Fatalf("ToCDP len=%d skipped=%d", len(cdp), skipped)
	}
	if cdp[0].Domain != "app.example.com" {
		t.Fatalf("host-only domain widened to %q", cdp[0].Domain)
	}
	if cdp[1].Domain != ".example.com" {
		t.Fatalf("domain cookie = %q", cdp[1].Domain)
	}
}

// TestNormalizeClearSitesIPv6Loopback accepts only the closed IPv6 loopback forms and canonicalizes them to "::1",
// while rejecting host:port and non-loopback IPv6 literals.
func TestNormalizeClearSitesIPv6Loopback(t *testing.T) {
	got := NormalizeClearSites([]string{
		"::1", "[::1]", "::1",
		"example.com:8080", "localhost:3000",
		"2001:db8::1", "[fe80::1]", "[::1]:3000",
	})
	want := []string{"::1"}
	if !slices.Equal(got, want) {
		t.Fatalf("NormalizeClearSites IPv6 = %q, want %q", got, want)
	}
	// The normalized site matches the bare loopback host used in origin/cookie domains.
	if !DomainMatchesClearSite("::1", got) {
		t.Fatalf("DomainMatchesClearSite did not match ::1: %v", got)
	}
}

// TestBrowserCookieHostOnlyLegacyAndForwarding verifies legacy snake_case absent host_only keeps the domain-cookie
// default, Playwright omitted hostOnly infers from a dotless domain, and an explicit false survives the hub->node
// marshal/unmarshal hop instead of being re-inferred as host-only.
func TestBrowserCookieHostOnlyLegacyAndForwarding(t *testing.T) {
	decode := func(raw string) proto.BrowserCookie {
		t.Helper()
		var c proto.BrowserCookie
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		return c
	}
	// Legacy snake_case input without host_only keeps the historical false/domain-cookie meaning.
	legacy := decode(`{"name":"a","domain":"app.example.com"}`)
	if legacy.HostOnly {
		t.Fatalf("legacy absent host_only must default to false, got %+v", legacy)
	}
	if cdp, skipped := ToCDP([]proto.BrowserCookie{legacy}, time.Now()); skipped != 0 || cdp[0].Domain != ".app.example.com" {
		t.Fatalf("legacy domain cookie scope = %q skipped=%d", cdp[0].Domain, skipped)
	}

	// Explicit false on a dotless domain must survive a re-marshal (omitempty drops false) and second decode.
	explicitFalse := decode(`{"name":"b","domain":"app.example.com","host_only":false}`)
	wire, err := json.Marshal(explicitFalse)
	if err != nil {
		t.Fatal(err)
	}
	forwarded := decode(string(wire))
	if forwarded.HostOnly {
		t.Fatalf("explicit host_only:false was re-inferred after forwarding: %+v", forwarded)
	}
	if cdp, _ := ToCDP([]proto.BrowserCookie{forwarded}, time.Now()); cdp[0].Domain != ".app.example.com" {
		t.Fatalf("forwarded explicit-false scope = %q, want .app.example.com", cdp[0].Domain)
	}

	// Playwright-shaped omitted hostOnly infers host-only and remains so across the hop.
	playwright := decode(`{"name":"c","domain":"app.example.com","httpOnly":true,"sameSite":"Lax","expires":-1}`)
	if !playwright.HostOnly {
		t.Fatalf("Playwright omitted hostOnly on dotless domain should infer true: %+v", playwright)
	}
	wire, err = json.Marshal(playwright)
	if err != nil {
		t.Fatal(err)
	}
	forwarded = decode(string(wire))
	if !forwarded.HostOnly {
		t.Fatalf("inferred host_only:true lost across forwarding: %+v", forwarded)
	}
	if cdp, _ := ToCDP([]proto.BrowserCookie{forwarded}, time.Now()); cdp[0].Domain != "app.example.com" {
		t.Fatalf("forwarded host-only scope = %q, want app.example.com", cdp[0].Domain)
	}

	// Playwright explicit hostOnly:false is honored even on a dotless domain and survives the hop.
	pwFalse := decode(`{"name":"d","domain":"app.example.com","httpOnly":true,"sameSite":"Lax","hostOnly":false}`)
	if pwFalse.HostOnly {
		t.Fatalf("explicit Playwright hostOnly:false must be honored: %+v", pwFalse)
	}
	wire, _ = json.Marshal(pwFalse)
	forwarded = decode(string(wire))
	if forwarded.HostOnly {
		t.Fatalf("Playwright explicit false re-inferred after forwarding: %+v", forwarded)
	}
}
