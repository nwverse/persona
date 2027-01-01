package previeworigin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PreviewConfig configures isolated wildcard-subdomain origins for web dev-server previews
// (docs/web/preview.md "Isolated preview origin", docs/operations/config.md).
// Empty (the default) disables preview-origin proxying completely.
type PreviewConfig = previewConfig

type previewConfig struct {
	// Domain is the wildcard base domain (e.g. "preview.example.com"), serving each
	// (machine, port) at https://<label>.<domain>. Empty disables the feature.
	Domain string `json:"domain,omitempty"`
	// Port is an optional external HTTPS port included in preview URLs (1..65535).
	// When omitted or 0, defaults to the hub's TLS listener port if cert_file is set, else 443.
	Port int `json:"port,omitempty"`
	// CertFile and KeyFile are an optional wildcard TLS certificate and private key for
	// *.<domain>, served by public.tls_listen on matching SNI and reloaded periodically.
	// Omit both when a reverse proxy in front of the hub terminates TLS.
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// AllowedAncestors lists additional canonical http(s)://host[:port] web origins
	// permitted to embed preview iframes via Content-Security-Policy: frame-ancestors
	// alongside the hub's own web origins (public_url, public.advertise).
	AllowedAncestors []string `json:"allowed_ancestors,omitempty"`
}

// PublicOrigins is the part of public config the origin conflict rules read.
type PublicOrigins = publicOrigins

type publicOrigins struct {
	TLSListen string
	Advertise []string
}

// SharingOrigins is the public sharing origin that must stay distinct from preview and sandbox origins.
type SharingOrigins = sharingOrigins

type sharingOrigins struct {
	PublicOrigin string
}

// SiteConfig is the complete set of configured public origins checked at startup and before sharing is enabled.
type SiteConfig = siteConfig

type siteConfig struct {
	PublicURL     string
	Public        PublicOrigins
	Sharing       *SharingOrigins
	Preview       PreviewConfig
	SandboxOrigin string
}

// FeatureSandboxOrigin is advertised in hello.features and trusted /api/v1/ health ONLY when hub.json explicitly
// configures a valid cross-origin sandbox_origin for pure-Web Lane 2C. Empty single-domain deployments never
// advertise it.
const FeatureSandboxOrigin = "sandbox_origin"

// CheckPreview validates hub.json's preview section at startup.
func (c SiteConfig) CheckPreview() error {
	p := c.Preview
	hasOther := p.Port != 0 || p.CertFile != "" || p.KeyFile != "" || len(p.AllowedAncestors) > 0
	if strings.TrimSpace(p.Domain) == "" {
		if hasOther {
			return errors.New("preview.domain is required when other preview.* settings are configured")
		}
		return nil
	}
	domain, err := DomainOf(p.Domain)
	if err != nil {
		return err
	}
	if p.Port < 0 || p.Port > 65535 {
		return fmt.Errorf("preview.port %d: must be between 1 and 65535", p.Port)
	}
	if (p.CertFile == "") != (p.KeyFile == "") {
		return errors.New("preview.cert_file and preview.key_file must be set together")
	}
	if p.CertFile != "" && strings.TrimSpace(c.Public.TLSListen) == "" {
		return errors.New("preview.cert_file requires public.tls_listen")
	}
	if o := CanonicalOrigin(c.PublicURL, true); o != "" {
		if u, err := url.Parse(o); err == nil && MatchesDomain(u.Hostname(), domain) {
			return fmt.Errorf("preview.domain %q must not overlap public_url %q", domain, c.PublicURL)
		}
	}
	for _, adv := range c.Public.Advertise {
		o := CanonicalOrigin(adv, true)
		if o == "" && !strings.Contains(adv, "://") {
			o = CanonicalOrigin("https://"+strings.TrimSpace(adv), true)
		}
		if o != "" {
			if u, err := url.Parse(o); err == nil && MatchesDomain(u.Hostname(), domain) {
				return fmt.Errorf("preview.domain %q must not overlap public.advertise %q", domain, adv)
			}
		}
	}
	if c.Sharing != nil && c.Sharing.PublicOrigin != "" {
		if o := CanonicalOrigin(c.Sharing.PublicOrigin, false); o != "" {
			if u, err := url.Parse(o); err == nil && MatchesDomain(u.Hostname(), domain) {
				return fmt.Errorf("preview.domain %q must not overlap sharing.public_origin %q", domain, c.Sharing.PublicOrigin)
			}
		}
	}
	for _, anc := range p.AllowedAncestors {
		o := CanonicalOrigin(anc, false)
		if o == "" {
			return fmt.Errorf("preview.allowed_ancestors: %q must be a canonical http:// or https:// origin", anc)
		}
		if u, err := url.Parse(o); err == nil && MatchesDomain(u.Hostname(), domain) {
			return fmt.Errorf("preview.allowed_ancestors: %q must not be under preview.domain %q", anc, domain)
		}
	}
	return nil
}

// CanonicalSandboxOrigin validates and normalizes sandbox_origin into "scheme://host[:port]".
// Non-loopback origins must use https://; path, query, fragment, and credentials are forbidden.
func CanonicalSandboxOrigin(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	orig := CanonicalOrigin(s, false)
	if orig == "" {
		return "", fmt.Errorf("sandbox_origin %q: must be a canonical http(s)://host[:port] origin without path, query, fragment, or credentials", raw)
	}
	u, err := url.Parse(orig)
	if err != nil {
		return "", fmt.Errorf("sandbox_origin %q: %w", raw, err)
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !isLoopbackSandboxHost(host) {
		return "", fmt.Errorf("sandbox_origin %q: non-loopback sandbox_origin must use https://", raw)
	}
	return orig, nil
}

func isLoopbackSandboxHost(host string) bool {
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// CheckSandboxOrigin validates hub.json's optional sandbox_origin setting against the hub's own origins.
// Empty (the default) disables Lane 2C and returns nil.
func (c SiteConfig) CheckSandboxOrigin() error {
	if strings.TrimSpace(c.SandboxOrigin) == "" {
		return nil
	}
	sandboxOrig, err := CanonicalSandboxOrigin(c.SandboxOrigin)
	if err != nil {
		return err
	}
	su, _ := url.Parse(sandboxOrig)
	sandboxHost := strings.ToLower(su.Hostname())

	checkAgainst := func(label, raw string, allowPath bool) error {
		hubOrig := CanonicalOrigin(raw, allowPath)
		if hubOrig == "" && !strings.Contains(raw, "://") && strings.TrimSpace(raw) != "" {
			hubOrig = CanonicalOrigin("https://"+strings.TrimSpace(raw), allowPath)
		}
		if hubOrig == "" {
			return nil
		}
		if hubOrig == sandboxOrig {
			return fmt.Errorf("sandbox_origin %q must be strictly cross-origin from %s %q", sandboxOrig, label, raw)
		}
		if hu, err := url.Parse(hubOrig); err == nil && strings.ToLower(hu.Hostname()) == sandboxHost {
			return fmt.Errorf("sandbox_origin %q must use a distinct host from %s %q", sandboxOrig, label, raw)
		}
		return nil
	}
	if err := checkAgainst("public_url", c.PublicURL, true); err != nil {
		return err
	}
	for _, adv := range c.Public.Advertise {
		if err := checkAgainst("public.advertise", adv, true); err != nil {
			return err
		}
	}
	if c.Sharing != nil && c.Sharing.PublicOrigin != "" {
		if err := checkAgainst("sharing.public_origin", c.Sharing.PublicOrigin, false); err != nil {
			return err
		}
	}
	if previewDom, err := DomainOf(c.Preview.Domain); err == nil && previewDom != "" {
		if MatchesDomain(sandboxHost, previewDom) {
			return fmt.Errorf("sandbox_origin %q must not overlap preview.domain %q", sandboxOrig, previewDom)
		}
	}
	return nil
}

// ValidSandboxOrigin returns the canonical configured origin, or "" when it is absent or invalid.
func (c SiteConfig) ValidSandboxOrigin() string {
	if c.CheckSandboxOrigin() != nil {
		return ""
	}
	orig, err := CanonicalSandboxOrigin(c.SandboxOrigin)
	if err != nil {
		return ""
	}
	return orig
}

// SandboxOriginFeatures returns the hello feature only for a valid configured origin.
func (c SiteConfig) SandboxOriginFeatures() []string {
	if c.ValidSandboxOrigin() == "" {
		return nil
	}
	return []string{FeatureSandboxOrigin}
}

// ProbeSandboxOrigin performs a health and CSP header check against the configured sandbox_origin
// (no redirects followed, bounded timeout) to confirm the external Lane 2C proxy is reachable and isolated.
func ProbeSandboxOrigin(ctx context.Context, cfg *SiteConfig, client *http.Client) error {
	if cfg == nil {
		return errors.New("sandbox_origin is not configured")
	}
	if strings.TrimSpace(cfg.SandboxOrigin) == "" {
		return errors.New("sandbox_origin is not configured")
	}
	if err := cfg.CheckSandboxOrigin(); err != nil {
		return err
	}
	orig, err := CanonicalSandboxOrigin(cfg.SandboxOrigin)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	// Copy client to guarantee redirects are never followed to another origin.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, orig+"/", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("sandbox_origin probe failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sandbox_origin probe returned HTTP %d, want 200", resp.StatusCode)
	}
	csp := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Security-Policy")))
	if csp == "" {
		return errors.New("sandbox_origin probe response missing Content-Security-Policy header")
	}
	if !strings.Contains(csp, "default-src") && !strings.Contains(csp, "sandbox") {
		return errors.New("sandbox_origin Content-Security-Policy must enforce default-src or sandbox")
	}
	if strings.Contains(csp, "frame-ancestors *") {
		return errors.New("sandbox_origin Content-Security-Policy must not allow frame-ancestors *")
	}
	return nil
}
