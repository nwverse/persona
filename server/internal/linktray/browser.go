package linktray

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/link"
)

// BrowserURL chooses the Persona server URL for the browser without changing link state: the live hub URL, the
// connected active address, then the highest-ranked saved active-mode endpoint. Passive mode never falls back to the
// separate active-mode pairing kept in link.json.
func BrowserURL(s Snapshot) string {
	st := s.live()
	if st != nil {
		if st.State == "unpaired" {
			return ""
		}
		if st.Attention != nil {
			if raw := sanitizedBrowserURL(st.Attention.WebURL); raw != "" {
				return raw
			}
		}
		if st.State == "connected" && s.Mode() != link.ModePassive {
			if raw := sanitizedBrowserURL(st.Address); raw != "" {
				return raw
			}
		}
	}
	if s.Mode() == link.ModePassive || !s.Paired() || s.Config == nil {
		return ""
	}
	for _, endpoint := range link.Ranked(s.Config.Endpoints) {
		if raw := sanitizedBrowserURL(endpoint.URL); raw != "" {
			return raw
		}
	}
	return ""
}

// sanitizedBrowserURL keeps an HTTP(S) hub URL and its percent-encoded reverse-proxy path, without user info, query
// or fragment. Ambiguous URLs fail closed so the browser action is hidden.
func sanitizedBrowserURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, '\\') {
		return ""
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	u.Scheme = scheme
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}
