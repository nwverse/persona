package local

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/preview"
	"pgregory.net/rapid"
)

type handoffFixtureCase struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Input       struct {
		Kind         string `json:"kind"`
		URL          string `json:"url"`
		Origin       string `json:"origin"`
		AllowPrivate bool   `json:"allow_private"`
	} `json:"input"`
	Expected struct {
		IncludeEligible bool   `json:"include_eligible"`
		HandoffEligible bool   `json:"handoff_eligible"`
		HandoffReason   string `json:"handoff_reason"`
		HandoffURL      string `json:"handoff_url"`
		HandoffHost     string `json:"handoff_host"`
	} `json:"expected"`
}

func loadHandoffFixture(t *testing.T) []handoffFixtureCase {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "preview-handoff", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read handoff fixture %s: %v", path, err)
	}
	var fixture struct {
		Version int                  `json:"version"`
		Cases   []handoffFixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode handoff fixture %s: %v", path, err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("handoff fixture version=%d cases=%d", fixture.Version, len(fixture.Cases))
	}
	return fixture.Cases
}

func TestHandoffFixtureCases(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range loadHandoffFixture(t) {
		if tc.Name == "" || tc.Description == "" || tc.Source == "" {
			t.Errorf("fixture case missing name/description/source: %+v", tc)
		}
		if seen[tc.Name] {
			t.Errorf("duplicate fixture case name %q", tc.Name)
		}
		seen[tc.Name] = true
		switch tc.Input.Kind {
		case "blocked":
			got := classifyBlockedHandoff(tc.Input.URL, tc.Input.Origin, tc.Input.AllowPrivate)
			if got.IncludeEligible != tc.Expected.IncludeEligible ||
				got.Eligible != tc.Expected.HandoffEligible ||
				got.Reason != tc.Expected.HandoffReason ||
				got.URL != tc.Expected.HandoffURL {
				t.Errorf("%s: classifyBlockedHandoff(%q, %q, %v) = %+v, want include=%v eligible=%v reason=%q url=%q",
					tc.Name, tc.Input.URL, tc.Input.Origin, tc.Input.AllowPrivate, got,
					tc.Expected.IncludeEligible, tc.Expected.HandoffEligible, tc.Expected.HandoffReason, tc.Expected.HandoffURL)
			}
		case "page":
			got, ok := classifyPageHandoff(tc.Input.URL, tc.Input.AllowPrivate)
			if ok != tc.Expected.HandoffEligible {
				t.Errorf("%s: classifyPageHandoff(%q, %v) eligible=%v, want %v", tc.Name, tc.Input.URL, tc.Input.AllowPrivate, ok, tc.Expected.HandoffEligible)
				continue
			}
			if ok && (got.Reason != tc.Expected.HandoffReason || got.URL != tc.Expected.HandoffURL || got.Host != tc.Expected.HandoffHost) {
				t.Errorf("%s: classifyPageHandoff(%q, %v) = %+v, want reason=%q url=%q host=%q",
					tc.Name, tc.Input.URL, tc.Input.AllowPrivate, got,
					tc.Expected.HandoffReason, tc.Expected.HandoffURL, tc.Expected.HandoffHost)
			}
		default:
			t.Errorf("%s: unknown fixture input kind %q", tc.Name, tc.Input.Kind)
		}
	}
	if len(seen) < 30 {
		t.Fatalf("handoff fixture has only %d cases", len(seen))
	}
}

func TestHandoffSchemeAllowlistAndDenyCoverage(t *testing.T) {
	for _, scheme := range []string{
		"lark", "feishu", "slack", "vscode", "vscode-insiders", "zoommtg",
		"teams", "msteams", "notion", "linear", "figma",
	} {
		if _, ok := handoffAllowedCustomSchemes[scheme]; !ok {
			t.Errorf("allowlisted handoff scheme %q missing", scheme)
		}
		if got := handoffCustomScheme(strings.ToUpper(scheme) + "://open/item"); got != scheme {
			t.Errorf("handoffCustomScheme(%q) = %q, want %q", scheme, got, scheme)
		}
		if handoffSchemeDenied(scheme + "://open/item") {
			t.Errorf("handoffSchemeDenied(%q) = true, want false", scheme)
		}
	}
	if len(handoffAllowedCustomSchemes) != 11 {
		t.Errorf("allowlisted custom schemes = %d, want 11", len(handoffAllowedCustomSchemes))
	}
	for _, scheme := range []string{
		"javascript", "file", "data", "chrome", "chrome-extension", "vbscript", "about", "blob",
	} {
		if _, ok := handoffDeniedSchemes[scheme]; !ok {
			t.Errorf("explicitly denied handoff scheme %q missing", scheme)
		}
		if !handoffSchemeDenied(strings.ToUpper(scheme) + ":payload") {
			t.Errorf("handoffSchemeDenied(%q) = false, want true", scheme)
		}
		got := classifyBlockedHandoff(scheme+":payload", "https://docs.example.com/a", false)
		if !got.IncludeEligible || got.Eligible || got.Reason != "" || got.URL != "" {
			t.Errorf("classifyBlockedHandoff(%q) = %+v, want explicit ineligible without handoff URL", scheme, got)
		}
	}
	if len(handoffDeniedSchemes) != 8 {
		t.Errorf("explicitly denied schemes = %d, want 8", len(handoffDeniedSchemes))
	}
	if handoffSchemeDenied("https://docs.example.com/a") || handoffSchemeDenied("http://docs.example.com/a") {
		t.Error("http(s) must not be classified as a denied custom scheme")
	}
	if !handoffSchemeDenied("unknownapp://open") {
		t.Error("unknown custom scheme must fail closed")
	}
	if got := classifyBlockedHandoff("https://docs.example.com/a", "https://docs.example.com/a", false); got.IncludeEligible || got.Eligible || got.Reason != "" || got.URL != "" {
		t.Errorf("http block must keep its existing fields, got %+v", got)
	}
}

func TestHandoffOriginLengthBoundary(t *testing.T) {
	prefix := "https://docs.example.com/"
	exact := prefix + strings.Repeat("a", netaddr.MaxURLLength-len(prefix))
	if len(exact) != netaddr.MaxURLLength {
		t.Fatalf("fixture setup length = %d", len(exact))
	}
	if got := classifyBlockedHandoff("lark://applink/open", exact, false); !got.Eligible || got.URL != exact {
		t.Errorf("origin at MaxURLLength should be accepted: %+v", got)
	}
	tooLong := exact + "b"
	if got := classifyBlockedHandoff("lark://applink/open", tooLong, false); got.Eligible || got.URL != "" {
		t.Errorf("origin over MaxURLLength must be rejected: %+v", got)
	}
	if _, ok := classifyPageHandoff("https://applink.larkoffice.com/client/open?x="+strings.Repeat("a", netaddr.MaxURLLength), false); ok {
		t.Error("page URL over MaxURLLength must be rejected")
	}
}

func TestHandoffRapidBlockedNeverEmitsNonHTTPSURL(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		blocked := rapid.String().Draw(t, "blocked")
		origin := rapid.String().Draw(t, "origin")
		allow := rapid.Bool().Draw(t, "allow")
		got := classifyBlockedHandoff(blocked, origin, allow)
		if got.Eligible {
			if got.URL == "" {
				t.Fatalf("eligible handoff without URL for blocked=%q origin=%q", blocked, origin)
			}
			if handoffCustomScheme(got.URL) != "" || handoffSchemeDenied(got.URL) {
				t.Fatalf("handoff_url %q carries a non-http(s) scheme", got.URL)
			}
			if _, ok := validHandoffHTTPURL(got.URL, allow); !ok {
				t.Fatalf("handoff_url %q failed strict http(s) validation", got.URL)
			}
			if got.Reason != handoffReasonCustomScheme {
				t.Fatalf("eligible handoff has reason %q, want custom_scheme", got.Reason)
			}
		} else if got.URL != "" {
			t.Fatalf("ineligible handoff still carries handoff_url %q", got.URL)
		}
		if got.Reason != "" && got.Reason != handoffReasonCustomScheme {
			t.Fatalf("unexpected blocked handoff reason %q", got.Reason)
		}
		// A blocked http(s) URL keeps its existing policy fields only.
		if handoffRawScheme(blocked) == "http" || handoffRawScheme(blocked) == "https" {
			if got.IncludeEligible || got.Eligible || got.Reason != "" || got.URL != "" {
				t.Fatalf("http(s) block %q produced handoff fields %+v", blocked, got)
			}
		}
	})
}

func TestHandoffRapidDeniedAndUnknownSchemes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.StringMatching(`[a-z][a-z0-9+.-]{0,12}`).Draw(t, "scheme")
		if scheme == "http" || scheme == "https" {
			return
		}
		if _, allowed := handoffAllowedCustomSchemes[scheme]; allowed {
			return
		}
		raw := scheme + "://open/item"
		if !handoffSchemeDenied(raw) {
			t.Fatalf("denied/unknown scheme %q was not denied", scheme)
		}
		if got := classifyBlockedHandoff(raw, "https://docs.example.com/a", false); got.IncludeEligible != true || got.Eligible || got.Reason != "" || got.URL != "" {
			t.Fatalf("scheme %q classified as %+v", scheme, got)
		}
		if got, ok := classifyPageHandoff(raw, false); ok || got != (pageHandoff{}) {
			t.Fatalf("custom scheme %q produced page handoff %+v", scheme, got)
		}
	})
}

func TestHandoffRapidHostBoundary(t *testing.T) {
	domains := append(append([]string{}, handoffAppLinkHosts...), handoffSSODeviceBindingHosts...)
	rapid.Check(t, func(t *rapid.T) {
		label := rapid.StringMatching(`[a-z0-9][a-z0-9-]{0,11}`).Draw(t, "label")
		domain := domains[rapid.IntRange(0, len(domains)-1).Draw(t, "domain")]
		for _, host := range []string{
			domain + ".evil.example",
			domain + "." + label,
			"evil" + domain,
			label + domain,
		} {
			normalized := handoffNormalizedHost(host)
			if handoffHostMatches(normalized, handoffAppLinkHosts) || handoffHostMatches(normalized, handoffSSODeviceBindingHosts) {
				t.Fatalf("spoof host %q matched a known handoff host", host)
			}
			if _, ok := classifyPageHandoff("https://"+host+"/client/open", false); ok {
				t.Fatalf("spoof URL host %q classified as page handoff", host)
			}
		}
		if !handoffHostMatches(domain, domains) {
			t.Fatalf("exact known host %q did not match", domain)
		}
		if !handoffHostMatches("open."+domain, domains) {
			t.Fatalf("subdomain %q of known host did not match", domain)
		}
	})
}

func TestHandoffRapidSchemeCaseInsensitive(t *testing.T) {
	for _, scheme := range []string{
		"lark", "feishu", "slack", "vscode", "vscode-insiders", "zoommtg",
		"teams", "msteams", "notion", "linear", "figma",
	} {
		rapid.Check(t, func(t *rapid.T) {
			mixed := rapid.SampledFrom([]func(string) string{
				strings.ToLower,
				strings.ToUpper,
				func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
			}).Draw(t, "caser")(scheme)
			raw := mixed + "://open/item?x=1"
			origin := "https://docs.example.com/page?q=1#top"
			got := classifyBlockedHandoff(raw, origin, false)
			if !got.Eligible || got.Reason != handoffReasonCustomScheme || got.URL != origin || got.Scheme != scheme {
				t.Fatalf("scheme %q classified as %+v", mixed, got)
			}
		})
	}
}

type handoffBufferConn struct{ bytes.Buffer }

func (c *handoffBufferConn) Close() error { return nil }

func readHandoffMessage(t *testing.T, conn *handoffBufferConn) map[string]any {
	t.Helper()
	kind, payload, err := preview.ReadFrame(bufio.NewReader(io.Reader(conn)))
	if err != nil {
		t.Fatalf("read preview frame: %v", err)
	}
	if kind != preview.Text {
		t.Fatalf("frame kind = %q, want text", kind)
	}
	var msg map[string]any
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatalf("decode preview message %q: %v", payload, err)
	}
	return msg
}

func TestRemoteBlockedHandoffWireFields(t *testing.T) {
	send := func(tab *previewTab, raw string, err error) map[string]any {
		t.Helper()
		tab.sendBlocked(raw, err)
		return readHandoffMessage(t, tab.conn.(*handoffBufferConn))
	}

	t.Run("allowlisted custom scheme with valid origin", func(t *testing.T) {
		tab := &previewTab{remote: true, url: "https://docs.example.com/page?q=1#top", conn: &handoffBufferConn{}}
		msg := send(tab, "lark://applink/client/open?url=https%3A%2F%2Fexample.com", netaddr.ErrInvalidURL)
		if msg["handoff_eligible"] != true || msg["handoff_reason"] != handoffReasonCustomScheme {
			t.Fatalf("blocked message = %#v", msg)
		}
		if msg["handoff_url"] != "https://docs.example.com/page?q=1#top" {
			t.Fatalf("handoff_url = %v, want the tab's http(s) origin", msg["handoff_url"])
		}
		if got, _ := msg["handoff_url"].(string); strings.HasPrefix(got, "lark:") {
			t.Fatalf("handoff_url carried the custom scheme: %q", got)
		}
	})

	t.Run("allowlisted custom scheme without origin omits handoff_url", func(t *testing.T) {
		tab := &previewTab{remote: true, conn: &handoffBufferConn{}}
		msg := send(tab, "lark://applink/client/open", netaddr.ErrInvalidURL)
		if msg["handoff_eligible"] != false || msg["handoff_reason"] != handoffReasonCustomScheme {
			t.Fatalf("blocked message = %#v", msg)
		}
		if _, ok := msg["handoff_url"]; ok {
			t.Fatalf("blocked message without origin must omit handoff_url: %#v", msg)
		}
	})

	t.Run("allowlisted custom scheme with non-http origin", func(t *testing.T) {
		tab := &previewTab{remote: true, url: "file:///tmp/page.html", conn: &handoffBufferConn{}}
		msg := send(tab, "slack://channel?team=T1", netaddr.ErrInvalidURL)
		if msg["handoff_eligible"] != false {
			t.Fatalf("blocked message = %#v", msg)
		}
		if _, ok := msg["handoff_url"]; ok {
			t.Fatalf("non-http origin must not become handoff_url: %#v", msg)
		}
	})

	t.Run("dangerous scheme explicitly ineligible", func(t *testing.T) {
		tab := &previewTab{remote: true, url: "https://docs.example.com/a", conn: &handoffBufferConn{}}
		msg := send(tab, "javascript:alert(1)", netaddr.ErrInvalidURL)
		if msg["handoff_eligible"] != false {
			t.Fatalf("blocked message = %#v", msg)
		}
		if _, ok := msg["handoff_url"]; ok {
			t.Fatalf("dangerous scheme must omit handoff_url: %#v", msg)
		}
		if _, ok := msg["handoff_reason"]; ok {
			t.Fatalf("dangerous scheme must omit handoff_reason: %#v", msg)
		}
	})

	t.Run("http policy block keeps existing fields", func(t *testing.T) {
		tab := &previewTab{remote: true, url: "https://docs.example.com/a", conn: &handoffBufferConn{}}
		msg := send(tab, "http://169.254.169.254/latest/meta-data/", netaddr.ErrMetadataBlocked)
		if msg["code"] != "link_metadata_blocked" {
			t.Fatalf("blocked message = %#v", msg)
		}
		for _, key := range []string{"handoff_eligible", "handoff_reason", "handoff_url"} {
			if _, ok := msg[key]; ok {
				t.Fatalf("http policy block must not add %s: %#v", key, msg)
			}
		}
	})
}

func TestRemotePageHandoffMessageFields(t *testing.T) {
	raw := "https://applink.larkoffice.com/client/moments/detail?postId=7000000000000000001"
	tab := &previewTab{remote: true, url: raw}
	msg := tab.pageMessage(false, false)
	if msg["handoff_reason"] != handoffReasonAppLink || msg["handoff_url"] != raw || msg["handoff_host"] != "applink.larkoffice.com" {
		t.Fatalf("page message = %#v", msg)
	}
	if tab.remote = false; true {
		localMsg := tab.pageMessage(false, false)
		for _, key := range []string{"handoff_reason", "handoff_url", "handoff_host"} {
			if _, ok := localMsg[key]; ok {
				t.Fatalf("local tab page message must not add %s: %#v", key, localMsg)
			}
		}
	}
	spoof := &previewTab{remote: true, url: "https://applink.larkoffice.com.evil.example/client/open"}
	spoofMsg := spoof.pageMessage(false, false)
	for _, key := range []string{"handoff_reason", "handoff_url", "handoff_host"} {
		if _, ok := spoofMsg[key]; ok {
			t.Fatalf("spoof host page message must not add %s: %#v", key, spoofMsg)
		}
	}
}
