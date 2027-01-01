package local

// Remote-browser app-link and device-bound SSO handoff rules (RFC #51948 Stage A1 Slice 4, T8). Pure helpers that
// classify a top-frame navigation URL and decide whether the owning web panel may offer a one-click handoff to the
// target computer's real browser through the existing POST /api/v1/machines/{mid}/open-url route.
//
// Security invariant: open-url stays strictly http(s)-only (netaddr.Validate). An allowlisted custom app scheme is
// blocked in the remote browser and the additive handoff_url is only ever the tab's current valid http(s) originating
// page URL, never the custom scheme itself. Unknown or dangerous schemes fail closed. Audit and logs keep host-only
// detail; this file never emits logs.

import (
	"context"
	_ "embed"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/netaddr"
)

const (
	handoffReasonCustomScheme     = "custom_scheme"
	handoffReasonAppLink          = "app_link"
	handoffReasonSSODeviceBinding = "sso_device_binding"
)

// handoffAllowedCustomSchemes are the normalized custom schemes a blocked top-frame navigation may offer as a
// one-click handoff through the tab's current http(s) origin. Every scheme is lower-case and listed in the embedded
// policy table alongside this file.
//
//go:embed handoff_custom_schemes.txt
var handoffCustomSchemesTable string

var handoffAllowedCustomSchemes = parseHandoffCustomSchemes(handoffCustomSchemesTable)

func parseHandoffCustomSchemes(table string) map[string]struct{} {
	schemes := make(map[string]struct{})
	for _, line := range strings.Split(table, "\n") {
		scheme := strings.TrimSpace(line)
		if scheme == "" {
			continue
		}
		schemes[scheme] = struct{}{}
	}
	return schemes
}

// handoffDeniedSchemes are explicitly refused as dangerous or non-handoff schemes. Every scheme outside http(s) and
// the allowlist above fails closed the same way, including unknown schemes.
var handoffDeniedSchemes = map[string]struct{}{
	"javascript":       {},
	"file":             {},
	"data":             {},
	"chrome":           {},
	"chrome-extension": {},
	"vbscript":         {},
	"about":            {},
	"blob":             {},
}

// handoffAppLinkHosts are known http(s) app-link redirector hosts. A host matches only at an exact domain boundary
// (the domain itself or a subdomain), never by substring.
var handoffAppLinkHosts = []string{
	"applink.larkoffice.com",
	"applink.larksuite.com",
	"applink.feishu.cn",
}

// handoffSSODeviceBindingHosts are known http(s) device-bound SSO hosts. A host matches only at an exact domain
// boundary (the domain itself or a subdomain), never by substring.
var handoffSSODeviceBindingHosts = []string{
	"login.microsoftonline.com",
	"login.microsoft.com",
	"login.live.com",
	"okta.com",
	"oktapreview.com",
}

// handoffNoLookupResolver keeps handoff validation off the tab's event loop. The tab already validated the current
// http(s) origin when it navigated there, and the hub and node revalidate with resolution before open-url launches a
// browser. Syntactic, metadata, private-literal and allowlist policy still come from netaddr.Validate.
type handoffNoLookupResolver struct{}

var errHandoffNoLookup = errors.New("handoff validation does not resolve DNS")

func (handoffNoLookupResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return nil, errHandoffNoLookup
}

// handoffRawScheme returns the lower-case scheme before the first colon, or "" when raw has no valid scheme.
func handoffRawScheme(raw string) string {
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == ':' {
			if i == 0 {
				return ""
			}
			return strings.ToLower(raw[:i])
		}
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return ""
		}
	}
	return ""
}

// handoffCustomScheme returns the normalized allowlisted custom handoff scheme of raw, or "".
func handoffCustomScheme(raw string) string {
	scheme := handoffRawScheme(raw)
	if _, ok := handoffAllowedCustomSchemes[scheme]; ok {
		return scheme
	}
	return ""
}

// handoffSchemeDenied reports whether raw uses a dangerous, unknown or otherwise non-handoff scheme. http and https
// are not schemes this helper denies; they go through the normal http(s) navigation policy.
func handoffSchemeDenied(raw string) bool {
	scheme := handoffRawScheme(raw)
	if scheme == "" || scheme == "http" || scheme == "https" {
		return false
	}
	if _, ok := handoffDeniedSchemes[scheme]; ok {
		return true
	}
	_, allowed := handoffAllowedCustomSchemes[scheme]
	return !allowed
}

// validHandoffHTTPURL accepts only a strict http(s) URL within netaddr.MaxURLLength that passes the shared URL
// policy without DNS resolution. It never accepts a custom scheme.
func validHandoffHTTPURL(raw string, allowPrivate bool) (string, bool) {
	if raw == "" || len(raw) > netaddr.MaxURLLength {
		return "", false
	}
	pu, err := url.Parse(raw)
	if err != nil || pu == nil || pu.User != nil {
		return "", false
	}
	if pu.Scheme != "http" && pu.Scheme != "https" {
		return "", false
	}
	if pu.Hostname() == "" {
		return "", false
	}
	if _, err := netaddr.Validate(raw, allowPrivate, netaddr.WithResolver(handoffNoLookupResolver{})); err != nil {
		return "", false
	}
	return raw, true
}

// blockedHandoff is the additive handoff metadata for a blocked top-frame navigation (preview_remote.go sendBlocked).
type blockedHandoff struct {
	IncludeEligible bool   // emit handoff_eligible (true or false) for scheme-based blocks
	Eligible        bool   // the owning web panel may offer a one-click handoff
	Reason          string // custom_scheme when blockedRaw uses an allowlisted custom scheme
	URL             string // validated http(s) originating page URL, never the blocked custom scheme
	Scheme          string // normalized allowlisted custom scheme (for tests and diagnostics)
}

// classifyBlockedHandoff decides the additive blocked-message handoff fields for a top-frame navigation blocked by
// the remote browser policy. originRaw is the tab's current page URL before the blocked navigation.
func classifyBlockedHandoff(blockedRaw, originRaw string, allowPrivate bool) blockedHandoff {
	scheme := handoffRawScheme(blockedRaw)
	if _, ok := handoffAllowedCustomSchemes[scheme]; ok {
		out := blockedHandoff{
			IncludeEligible: true,
			Reason:          handoffReasonCustomScheme,
			Scheme:          scheme,
		}
		if origin, ok := validHandoffHTTPURL(originRaw, allowPrivate); ok {
			out.Eligible = true
			out.URL = origin
		}
		return out
	}
	if scheme == "http" || scheme == "https" {
		// http(s) blocks (metadata, private network, malformed URL) keep their existing policy and fields.
		return blockedHandoff{}
	}
	// Dangerous, unknown or schemeless URLs fail closed with an explicit ineligible field.
	return blockedHandoff{IncludeEligible: true}
}

// pageHandoff is the additive non-blocking handoff metadata for a remote page message.
type pageHandoff struct {
	Reason string
	URL    string
	Host   string
}

// classifyPageHandoff recognizes a validated http(s) top-frame URL on a known app-link or device-bound SSO
// redirector host. Normal rendering is never blocked; the web panel may show a non-blocking handoff banner.
func classifyPageHandoff(raw string, allowPrivate bool) (pageHandoff, bool) {
	handoffURL, ok := validHandoffHTTPURL(raw, allowPrivate)
	if !ok {
		return pageHandoff{}, false
	}
	pu, err := url.Parse(handoffURL)
	if err != nil || pu == nil {
		return pageHandoff{}, false
	}
	host := handoffNormalizedHost(pu.Hostname())
	if host == "" {
		return pageHandoff{}, false
	}
	switch {
	case handoffHostMatches(host, handoffAppLinkHosts):
		return pageHandoff{Reason: handoffReasonAppLink, URL: handoffURL, Host: host}, true
	case handoffHostMatches(host, handoffSSODeviceBindingHosts):
		return pageHandoff{Reason: handoffReasonSSODeviceBinding, URL: handoffURL, Host: host}, true
	default:
		return pageHandoff{}, false
	}
}

func handoffNormalizedHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

// handoffHostMatches matches a normalized host against a domain or any subdomain of it at a dot boundary. A string
// that merely contains the domain (applink.larkoffice.com.evil.example or evilapplink.larkoffice.com) never matches.
func handoffHostMatches(host string, domains []string) bool {
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}
