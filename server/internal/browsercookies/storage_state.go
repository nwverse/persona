package browsercookies

// Playwright-compatible storage state rules for sidebar remote browser profiles: strict origin validation,
// site membership by registrable domain (or an explicit loopback host), cookie membership, and the origin,
// localStorage key and byte quotas. Pure and stateless; validation errors never include cookie values,
// localStorage values or raw origins.

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxStorageStateBody bounds one storage-state import request body.
	MaxStorageStateBody = 8 << 20
	// MaxStorageStateOrigins bounds origins in one storage-state import.
	MaxStorageStateOrigins = 20
	// MaxLocalStorageKeys bounds localStorage entries in one origin.
	MaxLocalStorageKeys = 500
	// MaxLocalStorageOriginBytes bounds the UTF-8 bytes of all localStorage names and values in one origin.
	MaxLocalStorageOriginBytes = 1 << 20
)

// IsLoopbackStorageHost reports whether host is an explicit loopback host accepted for http origins.
func IsLoopbackStorageHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// ValidateStorageStateSites validates the declared sites of a storage-state payload. Normal entries are
// registrable domains validated like export sites and normalized to their eTLD+1; explicit loopback hosts are
// kept as their canonical host.
func ValidateStorageStateSites(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("browser storage state: at least one site is required")
	}
	if len(in) > MaxExportSites {
		return nil, fmt.Errorf("browser storage state: at most %d sites may be imported at once", MaxExportSites)
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return nil, errors.New("browser storage state: invalid site")
		}
		for i := 0; i < len(raw); i++ {
			if raw[i] < 0x20 || raw[i] == 0x7f {
				return nil, errors.New("browser storage state: invalid site")
			}
		}
		host := strings.ToLower(strings.TrimPrefix(raw, "."))
		if host == "[::1]" {
			host = "::1"
		}
		if IsLoopbackStorageHost(host) {
			if !slices.Contains(out, host) {
				out = append(out, host)
			}
			continue
		}
		if net.ParseIP(host) != nil {
			return nil, errors.New("browser storage state: invalid site")
		}
		regs, err := ValidateExportSites([]string{raw})
		if err != nil || len(regs) != 1 {
			return nil, errors.New("browser storage state: invalid site")
		}
		if !slices.Contains(out, regs[0]) {
			out = append(out, regs[0])
		}
	}
	return out, nil
}

// ValidateStorageStateOrigin validates one origin and returns its canonical form and its site key (eTLD+1 via
// publicsuffix, or the explicit loopback host). Only https origins or explicit loopback http origins without
// userinfo, path, query or fragment are accepted.
func ValidateStorageStateOrigin(raw string) (origin, site string, err error) {
	invalid := errors.New("browser storage state: invalid origin")
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "?#\\") {
		return "", "", invalid
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", "", invalid
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", "", invalid
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", invalid
	}
	if u.Path != "" && u.Path != "/" || u.RawPath != "" && u.RawPath != "/" {
		return "", "", invalid
	}
	hostname, port, ok := parseOriginHost(u.Host)
	if !ok || hostname == "" || strings.HasSuffix(hostname, ".") {
		return "", "", invalid
	}
	if scheme == "http" && !IsLoopbackStorageHost(hostname) {
		return "", "", errors.New("browser storage state: http origins must be explicit loopback")
	}
	if IsLoopbackStorageHost(hostname) {
		site = hostname
	} else {
		if net.ParseIP(hostname) != nil || len(hostname) > 253 || strings.Contains(hostname, "..") {
			return "", "", invalid
		}
		labels := strings.Split(hostname, ".")
		if len(labels) < 2 {
			return "", "", invalid
		}
		for _, label := range labels {
			if !IsStrictDNSLabel(label) {
				return "", "", invalid
			}
		}
		reg, regErr := publicsuffix.EffectiveTLDPlusOne(hostname)
		if regErr != nil || reg == "" {
			return "", "", invalid
		}
		site = reg
	}
	canonicalHost := hostname
	if strings.Contains(hostname, ":") {
		canonicalHost = "[" + hostname + "]"
	}
	// Omit default ports so explicit :443/:80 canonicalize to the same origin as the bare form; otherwise the
	// duplicate-origin check would treat them as distinct and import the same Chromium origin twice.
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		canonicalHost += ":" + port
	}
	return scheme + "://" + canonicalHost, site, nil
}

func parseOriginHost(hostField string) (hostname, port string, ok bool) {
	hostField = strings.ToLower(hostField)
	if hostField == "" {
		return "", "", false
	}
	if strings.HasPrefix(hostField, "[") {
		closeAt := strings.IndexByte(hostField, ']')
		if closeAt < 0 {
			return "", "", false
		}
		hostname = hostField[1:closeAt]
		rest := hostField[closeAt+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || len(rest) == 1 {
				return "", "", false
			}
			port = rest[1:]
		}
		if !strings.Contains(hostname, ":") {
			return "", "", false
		}
	} else if colon := strings.LastIndexByte(hostField, ':'); colon >= 0 {
		if strings.Contains(hostField[:colon], ":") {
			return "", "", false
		}
		hostname, port = hostField[:colon], hostField[colon+1:]
		if port == "" {
			return "", "", false
		}
	} else {
		hostname = hostField
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", "", false
		}
		port = strconv.Itoa(n)
	}
	return hostname, port, true
}

// ValidateStorageStateCookies verifies that every cookie is well formed and belongs to one of the validated sites.
func ValidateStorageStateCookies(cookies []proto.BrowserCookie, sites []string) error {
	if len(cookies) > MaxImport {
		return fmt.Errorf("browser storage state: at most %d cookies may be imported at once", MaxImport)
	}
	allowed := make(map[string]bool, len(sites))
	for _, s := range sites {
		allowed[s] = true
	}
	for _, c := range cookies {
		if c.Name == "" || len(c.Value) > MaxCookieValueBytes {
			return errors.New("browser storage state: invalid or oversized cookie")
		}
		host := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if host == "[::1]" {
			host = "::1"
		}
		if IsLoopbackStorageHost(host) {
			if host == "::1" {
				// CDP cookie conversion rejects IPv6 hosts; fail closed at validation instead of accepting a payload
				// whose cookies would be silently omitted. IPv6 loopback localStorage origins remain supported.
				return errors.New("browser storage state: IPv6 loopback cookies are not supported")
			}
			if !allowed[host] {
				return errors.New("browser storage state: cookie is outside the declared sites")
			}
			continue
		}
		regs, err := ValidateExportSites([]string{c.Domain})
		if err != nil || len(regs) != 1 || !allowed[regs[0]] {
			return errors.New("browser storage state: cookie is outside the declared sites")
		}
	}
	return nil
}

// ValidateStorageState validates a storage-state payload and returns its canonical form: normalized sites,
// canonical origins and checked cookies and localStorage quotas. Errors are value-free.
func ValidateStorageState(in proto.BrowserStorageState) (proto.BrowserStorageState, error) {
	var out proto.BrowserStorageState
	sites, err := ValidateStorageStateSites(in.Sites)
	if err != nil {
		return out, err
	}
	if len(in.Origins) > MaxStorageStateOrigins {
		return out, fmt.Errorf("browser storage state: at most %d origins may be imported at once", MaxStorageStateOrigins)
	}
	if len(in.Cookies) > MaxImport {
		return out, fmt.Errorf("browser storage state: at most %d cookies may be imported at once", MaxImport)
	}
	if len(in.Cookies) == 0 && len(in.Origins) == 0 {
		return out, errors.New("browser storage state: no cookies or localStorage entries to import")
	}
	if err := ValidateStorageStateCookies(in.Cookies, sites); err != nil {
		return out, err
	}
	out.Sites = sites
	out.Cookies = slices.Clone(in.Cookies)
	seen := make(map[string]bool, len(in.Origins))
	out.Origins = make([]browsercookieswire.StorageStateOrigin, 0, len(in.Origins))
	for _, o := range in.Origins {
		canonical, site, err := ValidateStorageStateOrigin(o.Origin)
		if err != nil {
			return proto.BrowserStorageState{}, err
		}
		if !slices.Contains(sites, site) {
			return proto.BrowserStorageState{}, errors.New("browser storage state: origin is outside the declared sites")
		}
		if seen[canonical] {
			return proto.BrowserStorageState{}, errors.New("browser storage state: duplicate origin")
		}
		seen[canonical] = true
		if len(o.LocalStorage) > MaxLocalStorageKeys {
			return proto.BrowserStorageState{}, fmt.Errorf("browser storage state: at most %d localStorage entries may be imported per origin", MaxLocalStorageKeys)
		}
		total := 0
		items := make([]browsercookieswire.StorageStateItem, 0, len(o.LocalStorage))
		for _, item := range o.LocalStorage {
			if !utf8.ValidString(item.Name) || !utf8.ValidString(item.Value) {
				return proto.BrowserStorageState{}, errors.New("browser storage state: localStorage entry is not valid UTF-8")
			}
			total += len(item.Name) + len(item.Value)
			if total > MaxLocalStorageOriginBytes {
				return proto.BrowserStorageState{}, errors.New("browser storage state: localStorage entries exceed the per-origin size limit")
			}
			items = append(items, browsercookieswire.StorageStateItem{Name: item.Name, Value: item.Value})
		}
		out.Origins = append(out.Origins, browsercookieswire.StorageStateOrigin{Origin: canonical, LocalStorage: items})
	}
	return out, nil
}

// StorageStateClearOrigins returns the exact origins whose storage a remote-profile clear must revoke. It combines
// the http/https origins of every in-scope cookie domain and requested site (default ports) with the exact origins
// recorded at import time (which may be cookie-less subdomains or use a non-default port). Scope matches
// DomainMatchesClearSite, so a subdomain clear never widens to the eTLD+1 apex: the apex is added only when a
// requested site or a matching cookie domain is itself in scope for it.
func StorageStateClearOrigins(cookies []browsercookieswire.CDPFullCookie, sites []string, clearAll bool, importedOrigins []string) []string {
	seen := map[string]bool{}
	addHost := func(host string) {
		host = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), ".")
		host = strings.TrimSuffix(host, ".")
		if host == "" {
			return
		}
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		seen["https://"+host] = true
		seen["http://"+host] = true
	}
	inScope := func(host string) bool {
		return clearAll || DomainMatchesClearSite(host, sites)
	}
	for _, c := range cookies {
		if c.Domain == "" {
			continue
		}
		host := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
		if !inScope(host) {
			continue
		}
		addHost(host)
		// The registrable base is added only when it is itself in scope: clearAll always includes it, while a
		// subdomain clear must not widen to the apex eTLD+1.
		if base := SiteOfDomain(host); base != "" && inScope(base) {
			addHost(base)
		}
	}
	if !clearAll {
		for _, s := range sites {
			addHost(s)
		}
	}
	for _, raw := range importedOrigins {
		origin, host, ok := canonicalStorageOrigin(raw)
		if !ok || !inScope(host) {
			continue
		}
		seen[origin] = true
	}
	out := make([]string, 0, len(seen))
	for origin := range seen {
		out = append(out, origin)
	}
	slices.Sort(out)
	return out
}

// canonicalStorageOrigin normalizes an exact storage origin for clearDataForOrigin: scheme, bracketed IPv6 host and
// port, with default http/https ports omitted. It returns the bare hostname (without brackets) for site-scope matching.
func canonicalStorageOrigin(raw string) (origin, host string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	hostname, port, good := parseOriginHost(u.Host)
	if !good || hostname == "" {
		return "", "", false
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	bracketed := hostname
	if strings.Contains(bracketed, ":") {
		bracketed = "[" + bracketed + "]"
	}
	origin = scheme + "://" + bracketed
	if port != "" {
		origin += ":" + port
	}
	return origin, strings.ToLower(hostname), true
}
