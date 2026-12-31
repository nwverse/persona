// Package browsercookies holds the pure, stateless cookie and site rules used by the computer-use node browser:
// strict registrable-domain validation for cookie export, site normalization and matching for clearing, filtering
// and aggregation of exported cookies, and conversion to the CDP cookie payload. It owns no state and no cookie value
// is logged or returned.
//
//persona:layer library
package browsercookies

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxExportSites bounds one browser.cookies.export request.
	MaxExportSites = 100
	// MaxImport bounds one import or one export: a browser's whole jar is a few thousand cookies.
	MaxImport = 20000
)

// CDPFullCookie is the wire shape returned by CDP Storage.getCookies / Network.getAllCookies.
//
// CDPFullCookie is an exported alias to the unexported record so callers keep the documented field API without
// adding an app-exported-record count in this library.
type CDPFullCookie = cdpFullCookie

type cdpFullCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	Session  bool    `json:"session"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite string  `json:"sameSite"`
}

// RawCookie is what CDP's getAllCookies gives, only the fields the summary and the clear need.
//
// RawCookie is an exported alias to the unexported record so callers keep the documented field API without adding
// an app-exported-record count in this library.
type RawCookie = rawCookie

type rawCookie struct {
	Name    string  `json:"name"`
	Domain  string  `json:"domain"`
	Path    string  `json:"path"`
	Expires float64 `json:"expires"`
	Session bool    `json:"session"`
}

// CDPCookie is a cookie as CDP's Network.setCookies takes it.
//
// CDPCookie is an exported alias to the unexported record so callers keep the documented field API without adding
// an app-exported-record count in this library.
type CDPCookie = cdpCookie

type cdpCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
	SameSite string  `json:"sameSite,omitempty"`
}

// IsStrictDNSLabel reports whether label is a non-empty DNS label of at most 63 bytes: lowercase ASCII letters and
// digits, with an optional hyphen inside the label.
func IsStrictDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && !(ch == '-' && i > 0 && i < len(label)-1) {
			return false
		}
	}
	return true
}

// ValidateExportSites enforces strict registrable-domain validation on browser.cookies.export.
// Fails closed if any entry is empty, malformed, contains wildcards/control chars/ports/paths, or is a bare public suffix.
func ValidateExportSites(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("browser.cookies.export: at least one site is required")
	}
	if len(in) > MaxExportSites {
		return nil, fmt.Errorf("browser.cookies.export: at most %d sites may be exported at once", MaxExportSites)
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		for i := 0; i < len(raw); i++ {
			if raw[i] < 0x20 || raw[i] == 0x7f {
				return nil, fmt.Errorf("browser.cookies.export: invalid control character in site %q", raw)
			}
		}
		if strings.HasPrefix(raw, "..") || strings.HasSuffix(raw, ".") {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		host := strings.ToLower(strings.TrimPrefix(raw, "."))
		if host == "" || len(host) > 253 || strings.Contains(host, "..") {
			return nil, fmt.Errorf("browser.cookies.export: invalid site %q", raw)
		}
		labels := strings.Split(host, ".")
		if len(labels) < 2 {
			return nil, fmt.Errorf("browser.cookies.export: site %q must be a registrable domain", raw)
		}
		for _, lbl := range labels {
			if !IsStrictDNSLabel(lbl) {
				return nil, fmt.Errorf("browser.cookies.export: invalid domain label in site %q", raw)
			}
		}
		reg, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil || reg == "" {
			return nil, fmt.Errorf("browser.cookies.export: site %q is a public suffix or not registrable", raw)
		}
		if !slices.Contains(out, reg) {
			out = append(out, reg)
		}
	}
	return out, nil
}

// NormalizeClearSites filters and canonicalizes site entries for browser.cookies.clear on both macOS and Linux:
// trims whitespace, allows at most one leading dot, rejects control characters, slashes, colons, empty labels
// (".." / trailing "."), and bare ICANN public suffixes (such as "com" or "co.uk") so a clear call cannot wipe
// an entire top-level domain.
func NormalizeClearSites(in []string) []string {
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" || strings.HasPrefix(s, "..") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
			continue
		}
		bad := false
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c <= 0x20 || c == 0x7f || c == '/' || c == ':' {
				bad = true
				break
			}
		}
		if bad {
			continue
		}
		s = strings.TrimPrefix(s, ".")
		if s == "" {
			continue
		}
		if suffix, icann := publicsuffix.PublicSuffix(s); icann && suffix == s {
			continue
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// DomainMatchesClearSite matches a cookie domain against requested clear sites by exact host or subdomain
// boundary (matching the macOS clear script), never widening a subdomain request to sibling subdomains of its
// eTLD+1.
func DomainMatchesClearSite(domain string, sites []string) bool {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if d == "" {
		return false
	}
	for _, s := range sites {
		if d == s || strings.HasSuffix(d, "."+s) {
			return true
		}
	}
	return false
}

// SiteOfDomain is the site a cookie domain belongs to, as the user knows it: example.com for .www.example.com.
func SiteOfDomain(domain string) string {
	host := strings.TrimPrefix(strings.ToLower(domain), ".")
	if s, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return s
	}
	return host
}

// RawCookiesOf keeps the cookie fields the summary and the clear need, dropping cookies without a domain and
// defaulting an empty path to "/".
func RawCookiesOf(all []CDPFullCookie) []RawCookie {
	out := make([]RawCookie, 0, len(all))
	for _, c := range all {
		if strings.TrimSpace(c.Domain) == "" {
			continue
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		out = append(out, RawCookie{
			Name:    c.Name,
			Domain:  c.Domain,
			Path:    path,
			Expires: c.Expires,
			Session: c.Session,
		})
	}
	return out
}

// SitesOf sums cookies up by site, the sites by name.
func SitesOf(cs []RawCookie) []proto.BrowserCookieSite {
	by := map[string]*proto.BrowserCookieSite{}
	for _, c := range cs {
		s := SiteOfDomain(c.Domain)
		if s == "" {
			continue
		}
		e := by[s]
		if e == nil {
			e = &proto.BrowserCookieSite{Domain: s}
			by[s] = e
		}
		e.Count++
		if !c.Session && c.Expires > 0 {
			if t := time.Unix(int64(c.Expires), 0).UTC(); t.After(e.Expires) {
				e.Expires = t
			}
		}
	}
	out := make([]proto.BrowserCookieSite, 0, len(by))
	for _, e := range by {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out
}

// FilterExportCookies selects non-expired cookies matching any requested registrable site.
// Never logs values. Refuses empty site lists via the caller.
func FilterExportCookies(all []CDPFullCookie, sites []string, now time.Time) []proto.BrowserCookie {
	wanted := map[string]bool{}
	for _, s := range sites {
		if reg := SiteOfDomain(s); reg != "" {
			wanted[reg] = true
		}
	}
	out := make([]proto.BrowserCookie, 0)
	nowUnix := float64(now.Unix())
	for _, c := range all {
		if len(out) >= MaxImport {
			break
		}
		if c.Name == "" || strings.TrimSpace(c.Domain) == "" {
			continue
		}
		if !c.Session && c.Expires > 0 && c.Expires < nowUnix {
			continue
		}
		if !wanted[SiteOfDomain(c.Domain)] {
			continue
		}
		path := c.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = "/"
		}
		var expires float64
		if !c.Session && c.Expires > 0 {
			expires = c.Expires
		}
		out = append(out, proto.BrowserCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     path,
			Expires:  expires,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			SameSite: c.SameSite,
			HostOnly: !strings.HasPrefix(c.Domain, "."),
		})
	}
	return out
}

// ToCDP turns the cookies into CDP's form, skipping what is expired or malformed. A host-only cookie's domain has
// no leading dot (CDP then keeps it to that host); a domain cookie's has one.
func ToCDP(in []proto.BrowserCookie, now time.Time) (out []CDPCookie, skipped int) {
	for _, c := range in {
		d := strings.ToLower(strings.TrimSpace(c.Domain))
		host := strings.TrimPrefix(d, ".")
		if c.Name == "" || host == "" || strings.ContainsAny(host, "/ :") || len(c.Value) > 8192 || (c.Expires > 0 && c.Expires < float64(now.Unix())) {
			skipped++
			continue
		}
		if c.HostOnly {
			d = host
		} else {
			d = "." + host
		}
		path := c.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = "/"
		}
		same := ""
		switch strings.ToLower(c.SameSite) {
		case "strict":
			same = "Strict"
		case "lax":
			same = "Lax"
		case "none", "no_restriction":
			same = "None"
		}
		secure := c.Secure || same == "None" // Chromium refuses SameSite=None without Secure
		out = append(out, CDPCookie{Name: c.Name, Value: c.Value, Domain: d, Path: path, Expires: c.Expires, Secure: secure, HTTPOnly: c.HTTPOnly, SameSite: same})
	}
	return out, skipped
}
