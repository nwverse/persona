package registry

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type nodePackagesConfig struct {
	URL     string `json:"url,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	PullURL string `json:"pull_url,omitempty"`
}

type NodePackagesConfig = nodePackagesConfig

func (config nodePackagesConfig) DirectPullURL() *string {
	base := strings.TrimSpace(config.PullURL)
	if base == "" {
		return nil
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(base, "?#") {
		return new(string)
	}
	return &base
}

// ConfigHost supplies communication/update/mesh details that remain in hub.
type ConfigHost interface {
	HubIdentity() (id, name string)
	HubVersion() string
	SharePublicOrigin() string
	IsRevokedMachineID(id string) bool
	ShareRoute(ctx context.Context, hubID, mid, manager string) (handle []byte, authority devicewire.ShareAuthority, ok bool)
	ManagerShareHandle(ctx context.Context, manager string) []byte
	AutoUpdateNodes() bool
	ApplyManagerUpdateConfig(manager string, out *devicewire.Config)
	NodePackages(manager string) (url, proxy string)
	ApplyLinkConfig(out *devicewire.Config)
	DevicesMesh() *devicewire.Mesh
	OwnsList(manager string) bool
	WarnKeeperOld(manager string)
	TrustUnknown() bool
	PendingMachineIDs() []string
	Revocations() (machines []wireids.MachineID, uids []devicewire.NodeUID)
}

// ConfigForManager builds one manager's hand-over. Ownership filtering and the
// own-list/legacy-keeper overrides are registry rules; all external details
// come from ConfigHost.
func (s *service[M, C]) ConfigForManager(id string) devicewire.Config {
	h := s.host.(ConfigHost)
	self, name := h.HubIdentity()
	out := devicewire.Config{Machines: []json.RawMessage{}, HubID: self, HubName: name, HubVersion: h.HubVersion()}
	if origin := h.SharePublicOrigin(); origin != "" {
		out.SharePublicOrigin = origin
	}
	out.ShareAuthorities = map[string]devicewire.ShareAuthority{}
	for _, mc := range s.KnownEntries() {
		if s.EntryOwner(mc.ID) != id || h.IsRevokedMachineID(mc.ID) {
			continue
		}
		if handle, authority, ok := h.ShareRoute(context.Background(), self, mc.ID, id); ok {
			out.ShareRoutingHandle = handle
			out.ShareAuthorities[mc.ID] = authority
		}
	}
	if len(out.ShareRoutingHandle) == 0 {
		out.ShareRoutingHandle = h.ManagerShareHandle(context.Background(), id)
	}
	out.AutoUpdateNodes = h.AutoUpdateNodes()
	for _, mc := range s.ConfigEntries() {
		if s.EntryOwner(mc.ID) != id {
			continue
		}
		if b, err := json.Marshal(mc); err == nil {
			out.Machines = append(out.Machines, b)
		}
	}
	url, proxy := h.NodePackages(id)
	out.NodePackagesURL, out.NodePackagesProxy = url, proxy
	h.ApplyManagerUpdateConfig(id, &out)
	h.ApplyLinkConfig(&out)
	if id == s.host.CarrierManager() {
		out.Mesh = h.DevicesMesh()
	}
	out.MachinesOwn = h.OwnsList(id)
	if out.MachinesOwn && s.OwnListHeld(id) {
		out.Machines = nil
	}
	if !out.MachinesOwn && s.keepsAny(id) {
		out.Machines = nil
		h.WarnKeeperOld(id)
	}
	out.PendingUnknown = h.TrustUnknown()
	for _, mid := range h.PendingMachineIDs() {
		if s.EntryOwner(mid) == id {
			out.Pending = append(out.Pending, mid)
		}
	}
	out.RevokedMachines, out.RevokedNodeUIDs = h.Revocations()
	return out
}
