package hub

import "github.com/nwverse/persona/server/internal/hub/previeworigin"

// PreviewConfig remains the JSON record nested in Config; its fields and tags are owned by previeworigin.
type PreviewConfig = previeworigin.PreviewConfig

// originSite converts the root's persisted config to the public-origin rules. No network or filesystem decision is
// made here; the same snapshot is used by startup, sharing and sandbox feature advertisement.
func (c *Config) originSite() previeworigin.SiteConfig {
	if c == nil {
		return previeworigin.SiteConfig{}
	}
	var sharing *previeworigin.SharingOrigins
	if c.Sharing != nil {
		sharing = &previeworigin.SharingOrigins{PublicOrigin: c.Sharing.PublicOrigin}
	}
	return previeworigin.SiteConfig{
		PublicURL:     c.PublicURL,
		Public:        previeworigin.PublicOrigins{TLSListen: c.Public.TLSListen, Advertise: c.Public.Advertise},
		Sharing:       sharing,
		Preview:       c.Preview,
		SandboxOrigin: c.SandboxOrigin,
	}
}
