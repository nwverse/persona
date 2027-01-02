package previeworigin

import "testing"

func TestPreviewOriginConfigValidation(t *testing.T) {
	validBase := func() *SiteConfig {
		return &SiteConfig{
			PublicURL: "https://hub.example.com",
			Public:    PublicOrigins{TLSListen: ":18662", Advertise: []string{"https://hub.example.com:18662"}},
		}
	}
	if err := validBase().CheckPreview(); err != nil {
		t.Fatalf("empty preview config failed: %v", err)
	}
	okReverseProxy := validBase()
	okReverseProxy.Public.TLSListen = ""
	okReverseProxy.Preview = PreviewConfig{Domain: "preview.example.com", Port: 8443, AllowedAncestors: []string{"https://app.example.com"}}
	if err := okReverseProxy.CheckPreview(); err != nil {
		t.Fatalf("valid reverse-proxy preview config failed: %v", err)
	}
	okHubTLS := validBase()
	okHubTLS.Preview = PreviewConfig{Domain: "preview.example.com", CertFile: "/a.crt", KeyFile: "/a.key"}
	if err := okHubTLS.CheckPreview(); err != nil {
		t.Fatalf("valid hub-TLS preview config failed: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*SiteConfig)
	}{
		{"wildcard prefix", func(c *SiteConfig) { c.Preview.Domain = "*.preview.example.com" }},
		{"scheme in domain", func(c *SiteConfig) { c.Preview.Domain = "https://preview.example.com" }},
		{"port in domain", func(c *SiteConfig) { c.Preview.Domain = "preview.example.com:443" }},
		{"ip literal", func(c *SiteConfig) { c.Preview.Domain = "127.0.0.1" }},
		{"single label", func(c *SiteConfig) { c.Preview.Domain = "localhost" }},
		{"other fields without domain", func(c *SiteConfig) { c.Preview.Port = 8443 }},
		{"cert without key", func(c *SiteConfig) { c.Preview = PreviewConfig{Domain: "preview.example.com", CertFile: "/a.crt"} }},
		{"cert without tls_listen", func(c *SiteConfig) {
			c.Public.TLSListen = ""
			c.Preview = PreviewConfig{Domain: "preview.example.com", CertFile: "/a.crt", KeyFile: "/a.key"}
		}},
		{"bad port", func(c *SiteConfig) { c.Preview = PreviewConfig{Domain: "preview.example.com", Port: 70000} }},
		{"overlaps public_url", func(c *SiteConfig) { c.Preview.Domain = "example.com" }},
		{"equals public_url host", func(c *SiteConfig) { c.Preview.Domain = "hub.example.com" }},
		{"overlaps advertise", func(c *SiteConfig) {
			c.Public.Advertise = []string{"https://sub.preview.example.com:18662"}
			c.Preview.Domain = "preview.example.com"
		}},
		{"overlaps sharing", func(c *SiteConfig) {
			c.Sharing = &SharingOrigins{PublicOrigin: "https://share.preview.example.com"}
			c.Preview.Domain = "preview.example.com"
		}},
		{"invalid ancestor", func(c *SiteConfig) {
			c.Preview = PreviewConfig{Domain: "preview.example.com", AllowedAncestors: []string{"https://hub.example.com/path"}}
		}},
		{"ancestor under preview domain", func(c *SiteConfig) {
			c.Preview = PreviewConfig{Domain: "preview.example.com", AllowedAncestors: []string{"https://x.preview.example.com"}}
		}},
	}
	for _, tc := range cases {
		c := validBase()
		tc.mutate(c)
		if err := c.CheckPreview(); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestSandboxOriginConfigValidation(t *testing.T) {
	valid := SiteConfig{PublicURL: "https://persona.example.com"}
	if err := valid.CheckSandboxOrigin(); err != nil {
		t.Fatalf("empty sandbox_origin failed: %v", err)
	}
	valid.SandboxOrigin = "https://sandbox.example.net"
	if err := valid.CheckSandboxOrigin(); err != nil {
		t.Fatalf("valid sandbox_origin failed: %v", err)
	}
	badConfigs := []SiteConfig{
		{PublicURL: "https://persona.example.com", SandboxOrigin: "https://persona.example.com"},
		{PublicURL: "https://persona.example.com", SandboxOrigin: "https://persona.example.com:8443"},
		{PublicURL: "https://persona.example.com", SandboxOrigin: "http://sandbox.example.net"},
		{PublicURL: "https://persona.example.com", SandboxOrigin: "https://sandbox.example.net/proxy"},
		{PublicURL: "https://persona.example.com", SandboxOrigin: "https://user:pass@sandbox.example.net"},
		{PublicURL: "https://persona.example.com", Preview: PreviewConfig{Domain: "preview.example.com"}, SandboxOrigin: "https://a.preview.example.com"},
	}
	for i, cfg := range badConfigs {
		if err := cfg.CheckSandboxOrigin(); err == nil {
			t.Errorf("case %d (%q): expected CheckSandboxOrigin error, got nil", i, cfg.SandboxOrigin)
		}
	}
}
