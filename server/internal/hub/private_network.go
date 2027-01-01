package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/setupservice"
)

// Check every route, including requests whose original source was classified by a mesh member.
func (h *Hub) privateNetworkOnly(next http.Handler) http.Handler {
	return httpauth.PrivateNetworkOnly(h.cfg.Security.PrivateNetworkOnly,
		func(r *http.Request) bool { return h.sourceOf(r) == sourcePublic },
		func(w http.ResponseWriter, r *http.Request) {
			h.securityError(w, r, http.StatusForbidden, codePrivateNetworkOnly, 0)
		}, next)
}

const codePrivateNetworkOnly = httpauth.PrivateNetworkOnlyCode

// checkPrivateNetworkOnly adapts the persisted Config to the setup/startup rule. The conflict list and public
// address classification live in setupservice.
func (c *Config) checkPrivateNetworkOnly() error {
	in := setupservice.PrivateNetworkConfig{
		Enabled:              c.Security.PrivateNetworkOnly,
		AllowPublicPlaintext: c.Security.AllowPublicPlaintext,
		PublicURL:            c.PublicURL,
		Advertise:            c.Public.Advertise,
		LinkAdvertise:        c.Public.LinkAdvertise,
		AdvertiseIPv6:        c.Public.AdvertiseIPv6,
		DDNS:                 c.Public.DDNS != nil,
		Development:          c.Update.Development != nil,
	}
	if c.Sharing != nil {
		in.SharingPublicOrigin = c.Sharing.PublicOrigin
	}
	if c.Artifacts != nil {
		in.ArtifactPublicOrigin, in.ArtifactAliases = c.Artifacts.PublicOrigin, c.Artifacts.AliasOrigins
	}
	for _, m := range c.Machines {
		in.Machines = append(in.Machines, setupservice.PrivateNetworkMachine{ID: m.ID, Kind: m.Kind, TailcatAddr: m.TailcatAddr})
	}
	return setupservice.CheckPrivateNetworkOnly(in)
}
