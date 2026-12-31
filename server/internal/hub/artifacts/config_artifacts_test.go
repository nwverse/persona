//go:build !hub_shard || hub_artifacts

package artifacts

import (
	"strings"
	"testing"
)

type configTestHost struct {
	Host
	view *ConfigView
}

func (h configTestHost) ConfigView() *ConfigView { return h.view }

func TestArtifactsOriginStartupCheck(t *testing.T) {
	baseView := func() *ConfigView {
		return &ConfigView{
			PublicURL: "https://app.example.com",
			Public: PublicConfigView{
				Advertise:     []string{"https://hub.example.com:8443", "lan.example.com"},
				LinkAdvertise: []string{"https://link.example.com"},
			},
			Sharing:       &SharingConfigView{PublicOrigin: "https://share.example.com"},
			Preview:       PreviewConfigView{Domain: "preview.example.com", AllowedAncestors: []string{"https://embed.example.com"}},
			SandboxOrigin: "https://sandbox.example.com",
		}
	}

	cases := []struct {
		name         string
		mutate       func(*ConfigView)
		wantErr      bool
		wantConflict string
	}{
		{
			name:   "empty_disabled",
			mutate: func(c *ConfigView) { c.Artifacts = nil },
		},
		{
			name: "sibling_subdomain_allowed",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
			},
		},
		{
			name: "sibling_subdomain_with_port_and_trailing_dot_allowed",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "HTTPS://Pages.Example.COM.:8443"}
			},
		},
		{
			name: "independent_apex_domain_allowed",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://example-pages.org"}
			},
		},
		{
			name: "loopback_http_allowed_for_local_dev",
			mutate: func(c *ConfigView) {
				c.PublicURL = "http://localhost:18660"
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "http://pages.localhost:18660"}
			},
		},
		{
			name: "localhost_same_host_refused",
			mutate: func(c *ConfigView) {
				c.PublicURL = "http://localhost:18660"
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "http://localhost:18661"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "child_of_pages_localhost_refused",
			mutate: func(c *ConfigView) {
				c.PublicURL = "http://app.localhost:18660"
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "http://sub.app.localhost:18660"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "same_host_as_app_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://app.example.com"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "same_host_case_insensitive_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://APP.EXAMPLE.COM"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "same_host_trailing_dot_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://app.example.com."}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "same_host_different_port_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://app.example.com:9443"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "same_host_as_advertise_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://hub.example.com"}
			},
			wantErr:      true,
			wantConflict: "public.advertise",
		},
		{
			name: "same_host_as_sharing_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://share.example.com:8443"}
			},
			wantErr:      true,
			wantConflict: "sharing.public_origin",
		},
		{
			name: "same_host_as_preview_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://preview.example.com"}
			},
			wantErr:      true,
			wantConflict: "preview.domain",
		},
		{
			name: "child_of_preview_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.preview.example.com"}
			},
			wantErr:      true,
			wantConflict: "preview.domain",
		},
		{
			name: "same_host_as_sandbox_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://sandbox.example.com"}
			},
			wantErr:      true,
			wantConflict: "sandbox_origin",
		},
		{
			name: "parent_domain_of_app_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://example.com"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "child_domain_of_app_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://sub.app.example.com"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "parent_domain_of_app_when_app_is_child_of_pages_refused",
			mutate: func(c *ConfigView) {
				c.PublicURL = "https://x.pages.example.com"
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "alias_origin_conflicts_with_app_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{
					PublicOrigin: "https://pages.example.com",
					AliasOrigins: []string{"https://app.example.com"},
				}
			},
			wantErr:      true,
			wantConflict: "public_url",
		},
		{
			name: "non_loopback_http_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "http://pages.example.com"}
			},
			wantErr: true,
		},
		{
			name: "path_in_origin_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com/sub"}
			},
			wantErr: true,
		},
		{
			name: "invalid_default_network_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{
					PublicOrigin:   "https://pages.example.com",
					DefaultNetwork: "unrestricted",
				}
			},
			wantErr: true,
		},
		{
			name: "unsupported_mode_refused",
			mutate: func(c *ConfigView) {
				c.Artifacts = &ArtifactsConfig{
					PublicOrigin: "https://pages.example.com",
					Mode:         "wildcard-invalid",
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := baseView()
			tc.mutate(view)
			err := ValidateConfig(view.Artifacts, *view)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected startup error, got nil")
				}
				if tc.wantConflict != "" && !strings.Contains(err.Error(), tc.wantConflict) {
					t.Fatalf("error %q does not mention conflict %q", err.Error(), tc.wantConflict)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestArtifactStateLimitsDefaultsAndOverrides(t *testing.T) {
	view := &ConfigView{}
	h := New(configTestHost{view: view})
	got := h.artifactStateLimits()
	if got.MaxValueBytes != 256<<10 || got.MaxPageBytes != 10<<20 || got.MaxPageKeys != 5000 || got.MaxOwnerBytes != 100<<20 || got.MaxHubBytes != 1<<30 {
		t.Fatalf("default page storage limits = %+v", got)
	}
	if p := h.artifactPreviewStateLimits(); p.MaxPageBytes != 1<<20 || p.MaxPageKeys != 200 || p.MaxValueBytes != 256<<10 || p.MaxOwnerBytes != 0 || p.MaxHubBytes != 0 {
		t.Fatalf("default preview storage limits = %+v", p)
	}
	view.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com", Limits: ArtifactsLimitsConfig{MaxStateKeysPerPage: 10, MaxPreviewStateBytes: 4096}}
	if got := h.artifactStateLimits(); got.MaxPageKeys != 10 || got.MaxPageBytes != 10<<20 {
		t.Fatalf("overridden page storage limits = %+v", got)
	}
	if p := h.artifactPreviewStateLimits(); p.MaxPageBytes != 4096 || p.MaxPageKeys != 200 {
		t.Fatalf("overridden preview storage limits = %+v", p)
	}
}
