package browsercookies

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/publicsuffix"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsStrictDNSLabel(t *testing.T) {
	for _, ok := range []string{"a", "0", "example", "a-b", "x1-y2", strings.Repeat("a", 63)} {
		if !IsStrictDNSLabel(ok) {
			t.Errorf("IsStrictDNSLabel(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "A", "a_b", "a.b", "a b", strings.Repeat("a", 64), "a\x00b"} {
		if IsStrictDNSLabel(bad) {
			t.Errorf("IsStrictDNSLabel(%q) = true, want false", bad)
		}
	}
}

func TestValidateExportSites(t *testing.T) {
	got, err := ValidateExportSites([]string{"Example.COM", ".www.example.com", "a.b.example.co.uk", "example.com", "sub.demo.co.uk"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com", "example.co.uk", "demo.co.uk"}
	if !slices.Equal(got, want) {
		t.Fatalf("ValidateExportSites = %q, want %q", got, want)
	}

	tooMany := make([]string, MaxExportSites+1)
	for i := range tooMany {
		tooMany[i] = "example.com"
	}
	for _, tc := range []struct {
		name  string
		in    []string
		empty bool
		want  string
	}{
		{name: "empty list", in: nil, want: "at least one site is required"},
		{name: "over max", in: tooMany, want: "at most 100 sites"},
		{name: "empty entry", in: []string{""}, want: "invalid site"},
		{name: "leading space", in: []string{" example.com"}, want: "invalid site"},
		{name: "trailing space", in: []string{"example.com "}, want: "invalid site"},
		{name: "control char", in: []string{"exa\x01mple.com"}, want: "invalid control character"},
		{name: "delete char", in: []string{"example.com\x7f"}, want: "invalid control character"},
		{name: "double dot prefix", in: []string{"..example.com"}, want: "invalid site"},
		{name: "trailing dot", in: []string{"example.com."}, want: "invalid site"},
		{name: "double dot inside", in: []string{"a..example.com"}, want: "invalid site"},
		{name: "bare dot", in: []string{"."}, want: "invalid site"},
		{name: "single label", in: []string{"localhost"}, want: "must be a registrable domain"},
		{name: "bare public suffix", in: []string{"com"}, want: "must be a registrable domain"},
		{name: "two label public suffix", in: []string{"co.uk"}, want: "public suffix or not registrable"},
		{name: "private suffix", in: []string{"github.io"}, want: "public suffix or not registrable"},
		{name: "ip address", in: []string{"127.0.0.1"}, want: "public suffix or not registrable"},
		{name: "wildcard", in: []string{"*.example.com"}, want: "invalid domain label"},
		{name: "port", in: []string{"example.com:443"}, want: "invalid domain label"},
		{name: "path", in: []string{"example.com/x"}, want: "invalid domain label"},
		{name: "underscore", in: []string{"bad_label.com"}, want: "invalid domain label"},
		{name: "leading hyphen", in: []string{"-bad.example.com"}, want: "invalid domain label"},
		{name: "trailing hyphen", in: []string{"bad-.example.com"}, want: "invalid domain label"},
		{name: "uppercase input becomes lowercase and valid", in: []string{"EXAMPLE.COM"}, want: "", empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateExportSites(tc.in)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
			if got != nil {
				t.Fatalf("sites = %q on error, want nil", got)
			}
		})
	}
}

func TestNormalizeClearSites(t *testing.T) {
	got := NormalizeClearSites([]string{
		"  .Example.COM ", "example.com", "a.example.com", "COM", ".co.uk", "..example.com",
		"example.com.", "a..b.com", "bad site", "example.com:443", "/slash", "github.io", "",
	})
	want := []string{"example.com", "a.example.com", "github.io"}
	if !slices.Equal(got, want) {
		t.Fatalf("NormalizeClearSites = %q, want %q", got, want)
	}
	if empty := NormalizeClearSites(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("NormalizeClearSites(nil) = %#v, want non-nil empty slice", empty)
	}
}

func TestDomainMatchesClearSite(t *testing.T) {
	sites := []string{"a.example.com"}
	for domain, want := range map[string]bool{
		"a.example.com":     true,
		".a.example.com":    true,
		"SUB.A.Example.com": true,
		"b.example.com":     false,
		"xa.example.com":    false,
		"example.com":       false,
		"other.org":         false,
		"":                  false,
		".":                 false,
	} {
		if got := DomainMatchesClearSite(domain, sites); got != want {
			t.Errorf("DomainMatchesClearSite(%q, %q) = %v, want %v", domain, sites, got, want)
		}
	}
	if !DomainMatchesClearSite(".Example.com", []string{"example.com"}) {
		t.Error("apex clear site should match subdomains of that site")
	}
}

func TestSiteOfDomain(t *testing.T) {
	for domain, want := range map[string]string{
		".www.example.com":   "example.com",
		"WWW.EXAMPLE.COM":    "example.com",
		"a.b.example.co.uk":  "example.co.uk",
		"example.com":        "example.com",
		"localhost":          "localhost",
		"127.0.0.1":          "127.0.0.1",
		"":                   "",
		".":                  "",
		"sub.example.org":    "example.org",
		".deep.example.test": "example.test",
	} {
		if got := SiteOfDomain(domain); got != want {
			t.Errorf("SiteOfDomain(%q) = %q, want %q", domain, got, want)
		}
	}
}

func TestRawCookiesOfAndSitesOf(t *testing.T) {
	all := []browsercookieswire.CDPFullCookie{
		{Name: "a", Domain: ".www.example.com", Path: "/p", Expires: 200, Session: false},
		{Name: "b", Domain: "api.example.com", Path: "", Expires: 300, Session: true},
		{Name: "c", Domain: "   ", Path: "/"},
		{Name: "d", Domain: "other.org", Expires: 0},
	}
	raw := RawCookiesOf(all)
	if len(raw) != 3 {
		t.Fatalf("RawCookiesOf len = %d, want 3", len(raw))
	}
	if raw[0].Path != "/p" || raw[1].Path != "/" || raw[2].Path != "/" {
		t.Fatalf("paths = %q/%q/%q", raw[0].Path, raw[1].Path, raw[2].Path)
	}
	got := SitesOf(raw)
	want := []proto.BrowserCookieSite{
		{Domain: "example.com", Count: 2, Expires: time.Unix(200, 0).UTC()},
		{Domain: "other.org", Count: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SitesOf = %#v, want %#v", got, want)
	}
	if empty := SitesOf(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("SitesOf(nil) = %#v, want non-nil empty slice", empty)
	}
}

func TestFilterExportCookies(t *testing.T) {
	now := time.Unix(1000, 0)
	all := []browsercookieswire.CDPFullCookie{
		{Name: "host", Value: "v1", Domain: "www.example.com", Path: "/app", Expires: 2000, Secure: true, HTTPOnly: true, SameSite: "Lax"},
		{Name: "domain", Value: "v2", Domain: ".api.example.com", Path: "", Expires: 3000},
		{Name: "session", Value: "v3", Domain: "m.example.com", Path: "relative", Session: true, Expires: 500},
		{Name: "expired", Value: "v4", Domain: "www.example.com", Expires: 999},
		{Name: "sibling", Value: "v5", Domain: "other.org", Expires: 2000},
		{Name: "", Value: "v6", Domain: "www.example.com", Expires: 2000},
		{Name: "blank", Value: "v7", Domain: " ", Expires: 2000},
	}
	got := FilterExportCookies(all, []string{".Example.com"}, now)
	if len(got) != 3 {
		t.Fatalf("FilterExportCookies len = %d, want 3: %#v", len(got), got)
	}
	if got[0].Name != "host" || got[0].Path != "/app" || !got[0].HostOnly || got[0].Expires != 2000 || !got[0].Secure || !got[0].HTTPOnly || got[0].SameSite != "Lax" {
		t.Fatalf("host cookie = %#v", got[0])
	}
	if got[1].Name != "domain" || got[1].Path != "/" || got[1].HostOnly || got[1].Expires != 3000 {
		t.Fatalf("domain cookie = %#v", got[1])
	}
	if got[2].Name != "session" || got[2].Path != "/" || got[2].Expires != 0 {
		t.Fatalf("session cookie = %#v", got[2])
	}
	if none := FilterExportCookies(all, nil, now); len(none) != 0 {
		t.Fatalf("FilterExportCookies with no sites = %d cookies, want 0", len(none))
	}

	many := make([]browsercookieswire.CDPFullCookie, MaxImport+5)
	for i := range many {
		many[i] = browsercookieswire.CDPFullCookie{Name: "c", Domain: "example.com", Expires: 2000}
	}
	if capped := FilterExportCookies(many, []string{"example.com"}, now); len(capped) != MaxImport {
		t.Fatalf("FilterExportCookies cap = %d, want %d", len(capped), MaxImport)
	}
}

func TestToCDP(t *testing.T) {
	now := time.Unix(1000, 0)
	in := []proto.BrowserCookie{
		{Name: "h", Value: "1", Domain: "WWW.Example.com", HostOnly: true, Path: "/x", Expires: 2000, Secure: true, HTTPOnly: true, SameSite: "Strict"},
		{Name: "d", Value: "2", Domain: ".api.example.com", HostOnly: false, SameSite: "lax"},
		{Name: "none", Value: "3", Domain: "example.com", SameSite: "no_restriction"},
		{Name: "none2", Value: "4", Domain: "example.com", SameSite: "None"},
		{Name: "other", Value: "5", Domain: "example.com", SameSite: "bogus"},
		{Name: "", Value: "x", Domain: "example.com"},
		{Name: "nodomain", Value: "x", Domain: " . "},
		{Name: "slash", Value: "x", Domain: "example.com/evil"},
		{Name: "space", Value: "x", Domain: "exa mple.com"},
		{Name: "colon", Value: "x", Domain: "example.com:80"},
		{Name: "big", Value: strings.Repeat("v", 8193), Domain: "example.com"},
		{Name: "expired", Value: "x", Domain: "example.com", Expires: 999},
		{Name: "expired-equal", Value: "x", Domain: "example.com", Expires: 1000},
	}
	got, skipped := ToCDP(in, now)
	if skipped != 7 {
		t.Fatalf("skipped = %d, want 7", skipped)
	}
	if len(got) != 6 {
		t.Fatalf("len = %d, want 6: %#v", len(got), got)
	}
	if got[0].Domain != "www.example.com" || got[0].Path != "/x" || got[0].SameSite != "Strict" || !got[0].Secure || !got[0].HTTPOnly || got[0].Expires != 2000 {
		t.Fatalf("host-only = %#v", got[0])
	}
	if got[1].Domain != ".api.example.com" || got[1].Path != "/" || got[1].SameSite != "Lax" || got[1].Secure {
		t.Fatalf("domain = %#v", got[1])
	}
	if got[2].Domain != ".example.com" || got[2].SameSite != "None" || !got[2].Secure {
		t.Fatalf("none = %#v", got[2])
	}
	if got[3].SameSite != "None" || !got[3].Secure {
		t.Fatalf("none2 = %#v", got[3])
	}
	if got[4].SameSite != "" || got[4].Secure {
		t.Fatalf("other = %#v", got[4])
	}
	if got[5].Name != "expired-equal" || got[5].Domain != ".example.com" || got[5].Expires != 1000 {
		t.Fatalf("expired-equal = %#v", got[5])
	}
	raw, err := json.Marshal(got[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"httpOnly":false`, `"sameSite":"Lax"`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("marshaled cookie %s misses %s", raw, field)
		}
	}
	expiredEqual, skippedEqual := ToCDP([]proto.BrowserCookie{{Name: "e", Domain: "example.com", Expires: 1000}}, now)
	if len(expiredEqual) != 1 || skippedEqual != 0 {
		t.Fatalf("cookie expiring exactly now = %#v (skipped %d), want kept", expiredEqual, skippedEqual)
	}
}

func TestValidateExportSitesRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		label := rapid.StringMatching(`[a-z][a-z0-9-]{0,8}[a-z0-9]`).Draw(rt, "label")
		sub := rapid.StringMatching(`[a-z][a-z0-9-]{0,4}[a-z0-9]`).Draw(rt, "sub")
		base := rapid.SampledFrom([]string{"example.com", "example.org", "demo.co.uk", "example.net"}).Draw(rt, "base")
		raw := sub + "." + label + "." + base
		if rapid.Bool().Draw(rt, "dot") {
			raw = "." + raw
		}
		if rapid.Bool().Draw(rt, "upper") {
			raw = strings.ToUpper(raw)
		}
		got, err := ValidateExportSites([]string{raw})
		if err != nil {
			rt.Fatalf("ValidateExportSites(%q): %v", raw, err)
		}
		if len(got) != 1 || got[0] != base {
			rt.Fatalf("ValidateExportSites(%q) = %q, want [%q]", raw, got, base)
		}
		again, err := ValidateExportSites(got)
		if err != nil || !slices.Equal(again, got) {
			rt.Fatalf("ValidateExportSites(%q) = %q (%v), want idempotent", got, again, err)
		}
		if suffix, icann := publicsuffix.PublicSuffix(got[0]); icann && suffix == got[0] {
			rt.Fatalf("ValidateExportSites returned bare public suffix %q", got[0])
		}
		for _, suffix := range []string{"com", "co.uk", "github.io"} {
			bad := rapid.SampledFrom([]string{suffix, "." + suffix, strings.ToUpper(suffix)}).Draw(rt, "suffix")
			if _, err := ValidateExportSites([]string{bad}); err == nil {
				rt.Fatalf("ValidateExportSites accepted public suffix %q", bad)
			}
		}
		for _, bad := range []string{" " + raw, raw + " ", raw + ".", ".." + base, raw + ":443", raw + "/x", raw + "\x00"} {
			if _, err := ValidateExportSites([]string{bad}); err == nil {
				rt.Fatalf("ValidateExportSites accepted malformed site %q", bad)
			}
		}
	})
}

func TestNormalizationIdempotenceRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		items := rapid.SliceOfN(rapid.SampledFrom([]string{
			"example.com", ".example.com", "WWW.Example.COM", "  a.example.com ",
			"com", ".co.uk", "..bad.com", "bad.com.", "a..b.com", "bad site",
			"host:443", "path/x", "github.io", "sub.demo.co.uk", "", ".",
		}), 0, 12).Draw(rt, "items")
		clear := NormalizeClearSites(items)
		if again := NormalizeClearSites(clear); !slices.Equal(again, clear) {
			rt.Fatalf("NormalizeClearSites not idempotent: %q then %q", clear, again)
		}
		for _, s := range clear {
			if s == "" || strings.HasPrefix(s, ".") || strings.ToLower(s) != s || strings.ContainsAny(s, "/: \t") {
				rt.Fatalf("NormalizeClearSites kept malformed site %q from %q", s, items)
			}
		}
		for _, raw := range clear {
			if raw == "" {
				rt.Fatalf("NormalizeClearSites kept an empty site from %q", items)
			}
		}
		domain := rapid.SampledFrom([]string{"example.com", ".www.example.com", "Sub.Example.ORG", "a.b.demo.co.uk", "localhost", "127.0.0.1"}).Draw(rt, "domain")
		site := SiteOfDomain(domain)
		if site == "" || strings.HasPrefix(site, ".") || strings.ToLower(site) != site {
			rt.Fatalf("SiteOfDomain(%q) = %q, want non-empty lowercase without leading dot", domain, site)
		}
		if second := SiteOfDomain(site); second != site {
			rt.Fatalf("SiteOfDomain not idempotent: %q -> %q -> %q", domain, site, second)
		}
	})
}

func TestFilterAndClearScopingRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.SampledFrom([]string{"example.com", "example.org", "demo.co.uk"}).Draw(rt, "base")
		subA := rapid.SampledFrom([]string{"a", "app", "mail"}).Draw(rt, "subA")
		subB := rapid.SampledFrom([]string{"b", "admin", "docs"}).Draw(rt, "subB")
		if subA == subB {
			rt.Skip("subdomains coincide")
		}
		target := subA + "." + base
		sibling := subB + "." + base
		nested := "v1." + target
		future := float64(time.Now().Add(time.Hour).Unix())
		past := float64(time.Now().Add(-time.Hour).Unix())
		domainPrefix := "."
		request := target
		if rapid.Bool().Draw(rt, "dot") {
			request = "." + target
		}
		if rapid.Bool().Draw(rt, "upper") {
			request = strings.ToUpper(request)
		}
		all := []browsercookieswire.CDPFullCookie{
			{Name: "target", Value: "1", Domain: target, Path: "/", Expires: future},
			{Name: "nested", Value: "2", Domain: domainPrefix + nested, Path: "/", Expires: future},
			{Name: "sibling", Value: "3", Domain: sibling, Path: "/", Expires: future},
			{Name: "apex", Value: "4", Domain: "." + base, Path: "/", Expires: future},
			{Name: "trap", Value: "5", Domain: "x" + target, Path: "/", Expires: future},
			{Name: "expired", Value: "6", Domain: target, Path: "/", Expires: past},
			{Name: "session-target", Value: "7", Domain: "." + target, Path: "/", Session: true, Expires: past},
			{Name: "session", Value: "8", Domain: ".session.other.org", Path: "/", Session: true},
			{Name: "unrelated", Value: "9", Domain: "www.other.org", Path: "/", Expires: future},
		}
		got := FilterExportCookies(all, []string{request}, time.Now())
		names := map[string]bool{}
		for _, c := range got {
			names[c.Name] = true
			if wantHostOnly := !strings.HasPrefix(c.Domain, "."); c.HostOnly != wantHostOnly {
				rt.Fatalf("cookie %q HostOnly=%v, want %v", c.Name, c.HostOnly, wantHostOnly)
			}
			if !strings.HasPrefix(c.Path, "/") {
				rt.Fatalf("cookie %q path %q does not start with /", c.Name, c.Path)
			}
			if SiteOfDomain(c.Domain) != base {
				rt.Fatalf("cookie %q site %q outside requested %q", c.Name, SiteOfDomain(c.Domain), base)
			}
		}
		for _, want := range []string{"target", "nested", "sibling", "apex", "trap", "session-target"} {
			if !names[want] {
				rt.Fatalf("FilterExportCookies(%q) missed %q: %v", request, want, names)
			}
		}
		for _, excluded := range []string{"expired", "session", "unrelated"} {
			if names[excluded] {
				rt.Fatalf("FilterExportCookies(%q) included %q", request, excluded)
			}
		}
		wantSite := NormalizeClearSites([]string{request})
		if len(wantSite) != 1 {
			rt.Fatalf("NormalizeClearSites(%q) = %q", request, wantSite)
		}
		matches := map[string]bool{
			target:          true,
			nested:          true,
			"." + target:    true,
			sibling:         false,
			base:            false,
			"." + base:      false,
			"x" + target:    false,
			"sub." + nested: true,
		}
		for domain, want := range matches {
			if DomainMatchesClearSite(domain, wantSite) != want {
				rt.Fatalf("DomainMatchesClearSite(%q, %q) = %v, want %v", domain, wantSite, !want, want)
			}
		}
	})
}

func TestToCDPRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		host := rapid.SampledFrom([]string{"example.com", "www.example.com", ".api.example.com", "Sub.Example.ORG"}).Draw(rt, "host")
		hostOnly := rapid.Bool().Draw(rt, "hostOnly")
		sameSite := rapid.SampledFrom([]string{"", "strict", "Lax", "none", "no_restriction", "other"}).Draw(rt, "sameSite")
		secure := rapid.Bool().Draw(rt, "secure")
		path := rapid.SampledFrom([]string{"", "/", "/app", "relative"}).Draw(rt, "path")
		in := []proto.BrowserCookie{{Name: "n", Value: "v", Domain: host, HostOnly: hostOnly, SameSite: sameSite, Secure: secure, Path: path}}
		out, skipped := ToCDP(in, time.Now())
		if len(out) != 1 || skipped != 0 {
			rt.Fatalf("ToCDP(%#v) = %#v skipped=%d", in, out, skipped)
		}
		got := out[0]
		trimmed := strings.ToLower(strings.TrimSpace(host))
		plain := strings.TrimPrefix(trimmed, ".")
		if hostOnly && got.Domain != plain {
			rt.Fatalf("host-only domain = %q, want %q", got.Domain, plain)
		}
		if !hostOnly && got.Domain != "."+plain {
			rt.Fatalf("domain cookie = %q, want %q", got.Domain, "."+plain)
		}
		if !strings.HasPrefix(got.Path, "/") {
			rt.Fatalf("path = %q, want leading slash", got.Path)
		}
		if got.SameSite == "None" && !got.Secure {
			rt.Fatalf("SameSite=None without Secure: %#v", got)
		}
		if !slices.Contains([]string{"", "Strict", "Lax", "None"}, got.SameSite) {
			rt.Fatalf("unexpected SameSite %q", got.SameSite)
		}
	})
}

func TestBrowserCookieProfileClosedTypeAndWireShape(t *testing.T) {
	for raw, wantRemote := range map[string]bool{
		"":                       false,
		"remote_strict":          true,
		"remote_private_allowed": true,
	} {
		got, err := ValidateCookieProfile(raw)
		if err != nil || string(got) != raw || !got.Valid() || got.IsRemote() != wantRemote || IsRemoteCookieProfile(got) != wantRemote {
			t.Fatalf("ValidateCookieProfile(%q) = (%q, %v) valid=%v remote=%v", raw, got, err, got.Valid(), got.IsRemote())
		}
	}
	for _, raw := range []string{"assistant", "bogus", "remote_strict ", "REMOTE_STRICT"} {
		if got, err := proto.ParseBrowserCookieProfile(raw); err == nil || got != proto.BrowserCookieProfileUnknown || got.Valid() || got.IsRemote() {
			t.Fatalf("ParseBrowserCookieProfile(%q) = (%q, %v), want explicit unknown with error", raw, got, err)
		}
		if got, err := ValidateCookieProfile(raw); err == nil || got != proto.BrowserCookieProfileUnknown || got.Valid() {
			t.Fatalf("ValidateCookieProfile(%q) = (%q, %v), want explicit unknown with error", raw, got, err)
		}
	}
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict}
	raw, err := json.Marshal(params)
	if err != nil || string(raw) != `{"profile":"remote_strict"}` {
		t.Fatalf("BrowserCookiesParams JSON = %s (%v)", raw, err)
	}
	var decoded proto.BrowserCookiesParams
	if err := json.Unmarshal([]byte(`{"profile":"remote_future"}`), &decoded); err != nil || decoded.Profile != proto.BrowserCookieProfileUnknown || decoded.Profile.Valid() || decoded.Profile.IsRemote() {
		t.Fatalf("unknown wire profile decoded as (%q, valid=%v, remote=%v, err=%v)", decoded.Profile, decoded.Profile.Valid(), decoded.Profile.IsRemote(), err)
	}
	for _, raw := range []string{`null`, `123`, `{}`, `[]`, `true`} {
		p := proto.BrowserCookieProfileRemoteStrict
		err := json.Unmarshal([]byte(raw), &p)
		if raw == `null` {
			if err != nil || p != proto.BrowserCookieProfileUnknown || p.Valid() || p.IsRemote() {
				t.Fatalf("null profile decoded as (%q, valid=%v, remote=%v, err=%v)", p, p.Valid(), p.IsRemote(), err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("non-string profile %s decoded as %q without error", raw, p)
		}
	}
	for _, tc := range []struct {
		raw  string
		want proto.BrowserCookieProfile
	}{
		{`{}`, proto.BrowserCookieProfileAssistant},
		{`{"profile":""}`, proto.BrowserCookieProfileAssistant},
		{`{"profile":null}`, proto.BrowserCookieProfileUnknown},
		{`{"profile":"remote_strict"}`, proto.BrowserCookieProfileRemoteStrict},
	} {
		var got proto.BrowserCookiesParams
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil || got.Profile != tc.want || got.Profile.Valid() != (tc.want != proto.BrowserCookieProfileUnknown) {
			t.Fatalf("BrowserCookiesParams %s = (%q, valid=%v, err=%v), want %q", tc.raw, got.Profile, got.Profile.Valid(), err, tc.want)
		}
	}
}
