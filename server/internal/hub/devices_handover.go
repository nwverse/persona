package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Each Manager normally uses the same package source as the Hub.
var managerPackageSource = func(h *Hub, _ string) (string, string) { return h.nodePackages() }

// devicesConfigFor builds one manager's machine hand-over in the registry.

// webURL is public_url as the web app's address for Persona Link (devicewire.Config.WebURL), as addressOf reads it: an
// https one only, its sub-path kept, without a trailing slash; "" otherwise (a plain http one is how the apps reach
// the hub on the LAN).
func (h *Hub) webURL() string {
	if base, _, ok := h.addressOf(h.cfg.PublicURL); ok && strings.HasPrefix(base, "https://") {
		return base
	}
	return ""
}

// nodePackages is where the manager fetches node builds (hub.json's node_packages): its url, else the hub's update
// source (hub.json's update.url, else the build's: a release hub's, a Docker image built with one), then through
// update.proxy unless node_packages.proxy names one; "off" none.
func (h *Hub) nodePackages() (url, proxy string) {
	if h.cfg != nil {
		url, proxy = h.cfg.NodePackages.URL, h.cfg.NodePackages.Proxy
	}
	switch strings.TrimSpace(url) {
	case "off":
		return "", ""
	case "":
		url = h.updateURL()
		if strings.TrimSpace(proxy) == "" && h.cfg != nil {
			proxy = h.cfg.Update.Proxy // as written: the manager's netproxy refuses one that does not read, never goes around it
		}
	}
	return strings.TrimRight(strings.TrimSpace(url), "/"), proxy
}

// devicesMesh is the mesh as the manager needs it (nil without one).
func (h *Hub) devicesMesh() *devicewire.Mesh {
	running, settle := h.peerComponent().SettleStatus(meshSettle)
	if !running {
		if h.admin.dr.Quarantined() {
			return &devicewire.Mesh{Member: true, Hubs: map[string]devicewire.MeshHub{}}
		}
		return nil
	}
	out := &devicewire.Mesh{Member: h.peerComponent().IsMember() || h.admin.dr.Quarantined(), SettleUntil: settle, Hubs: map[string]devicewire.MeshHub{}}
	if h.cfg != nil {
		out.PathSwitchMS = h.cfg.Mesh.pathSwitch().Milliseconds()
	}
	if out.Member {
		out.CenterName = h.hubNameOf(h.peerComponent().CenterID())
	}
	v := h.topologyView()
	if v != nil {
		for id, vh := range v.AllHubs {
			if id == h.hubID() {
				continue
			}
			out.Hubs[id] = devicewire.MeshHub{Name: h.hubNameOf(id), Reachable: vh.Reachable, RTTMS: v.RTTTo(id)}
		}
	}
	if !out.Member {
		for _, r := range h.peerComponent().MemberRecords() {
			mr := devicewire.MemberRecord{HubID: r.HubID}
			for _, rm := range r.Machines {
				cfg, _ := json.Marshal(rm.Cfg)
				mr.Machines = append(mr.Machines, devicewire.RecMachine{ID: rm.ID, Cfg: cfg, Kind: rm.Kind, Avail: rm.Avail, RTTMS: rm.RTTMS})
			}
			out.Members = append(out.Members, mr)
		}
	}
	return out
}

// devicesConfigChanged hands the manager the config again if it changed (a regroup of the mesh, an entry added, the
// hub's addresses), at most every 200 ms.
func (h *Hub) devicesConfigChanged() {
	h.queueDevicesConfig(false)
}

// pushDevicesConfigNow hands every connected manager the latest config synchronously when it changed.
func (h *Hub) pushDevicesConfigNow()   { h.pushDevicesConfigAll(false) }
func (h *Hub) pushDevicesConfigForce() { h.pushDevicesConfigAll(true) }

func (h *Hub) pushDevicesConfigAll(force bool) {
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager {
			h.reg().PushDevicesConfigFor(p.ID, force)
		}
	}
}

func (h *Hub) forgetDevicesSentConn(c *busConn) {
	if c != nil && c.ident.ID != "" {
		h.reg().ForgetDevicesSentConn(c, c.managerID())
	}
}

func (h *Hub) queueDevicesConfig(checkNodes bool) {
	h.reg().QueueConfig(checkNodes, func(check bool) {
		h.pushDevicesConfigNow()
		if check && h.upd.nodesEnabled() && h.upd.IsConfirmed() && !h.admin.dr.Quarantined() {
			h.updateNodes(context.Background())
		}
	})
}

// devicesHello is the hello's devices section for manager id: the machines it carries (none, for most).
func (h *Hub) devicesHello(id string) *devicewire.Config {
	return h.reg().DevicesHelloForConn(id, h.busConnOf(id), false)
}

func (h *Hub) cfgEntries() []MachineConfig       { return h.reg().ConfigEntries() }
func (h *Hub) cfgEntry(id string) *MachineConfig { return h.reg().ConfigEntry(id) }

// addedLive is the entries added while the hub runs (pendingRestart).
func (h *Hub) addedLive() []MachineConfig {
	if h.cfg == nil {
		return nil
	}
	return h.reg().AddedLiveEntries(h.cfg.Machines)
}

func kindOf(c MachineConfig) string { return kindName(c.Kind) }

// kindName is an entry's kind as kindOf says it: "" is ssh.
func kindName(kind string) string {
	if kind == "" {
		return "ssh"
	}
	return kind
}

// linkPingTimes are the heartbeats of the Persona Links the hub relays: hub.json's link section (config_link.go), else
// link.PingEvery and PingTimeout; tests set their own (h.linkPing). set: not the defaults, the manager is told them
// (devicesConfigFor) and tells Persona Link.
func (h *Hub) linkPingTimes() (every, timeout time.Duration, set bool) {
	if h.linkPing[0] > 0 {
		return h.linkPing[0], h.linkPing[1], true
	}
	if h.cfg != nil {
		if every, timeout, ok := h.cfg.Link.pingTimes(); ok {
			return every, timeout, true
		}
	}
	return link.PingEvery, link.PingTimeout, false
}

func (h *Hub) HubVersion() string { return h.version }
func (h *Hub) SharePublicOrigin() string {
	if h.cfg != nil && h.sharing().PublicShareBuildExists() {
		return h.sharing().SharingOrigin()
	}
	return ""
}

func (h *Hub) IsRevokedMachineID(id string) bool {
	return h.isMachineRevoked(wireids.MachineID(id), "")
}

func (h *Hub) ShareRoute(ctx context.Context, hubID, mid, manager string) ([]byte, devicewire.ShareAuthority, bool) {
	store := h.shareRoutingStore()
	if store == nil {
		return nil, devicewire.ShareAuthority{}, false
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	route, err := store.ShareRouting(cctx, hubID, mid, manager)
	if err != nil {
		return nil, devicewire.ShareAuthority{}, false
	}
	return route.Handle, route.Authority, true
}

func (h *Hub) ManagerShareHandle(ctx context.Context, manager string) []byte {
	store := h.managerShareHandleStore()
	if store == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	handle, err := store.EnsureManagerShareHandle(cctx, manager)
	if err == nil && len(handle) == 16 {
		return handle
	}
	return nil
}

func (h *Hub) AutoUpdateNodes() bool {
	return h.upd.nodesEnabled() && h.upd.IsConfirmed() && !h.admin.dr.Quarantined()
}

func (h *Hub) NodePackages(manager string) (string, string) { return managerPackageSource(h, manager) }
func (h *Hub) ApplyManagerUpdateConfig(id string, out *devicewire.Config) {
	if h.cfg != nil && out.NodePackagesURL != "" {
		out.NodePackagesPullURL = h.cfg.NodePackages.DirectPullURL()
	}
	if h.upd == nil {
		return
	}
	target, hold := h.upd.ConfirmedDevelopment()
	if id != assistantwire.AssistantID {
		var err error
		out.ManagerFromGeneration, err = managerPredecessor()
		if err != nil {
			h.logf("holding Manager update: %v", err)
			target, hold = nil, true
		} else if publishedManagerPredecessor != nil {
			out.ManagerFromGeneration = publishedManagerPredecessor()
		}
	}
	if !hold && h.managerCan(id, devicewire.PublishedPackagesCapability) {
		out.PublishedTarget = h.upd.PublishedBuild()
	}
	if target != nil && id != assistantwire.AssistantID {
		if h.managerCan(id, devicewire.DevelopmentPackagesCapability) {
			out.DevelopmentTarget = target
		} else {
			hold = true
		}
	}
	if hold {
		out.DevelopmentHold = true
		out.AutoUpdateNodes, out.HubVersion, out.NodePackagesURL, out.NodePackagesPullURL = false, "", "", nil
	}
}

func (h *Hub) ApplyLinkConfig(out *devicewire.Config) {
	if h.cfg != nil {
		out.TailcatDERPMapURL = h.cfg.Tailcat.DERPMapURL
		out.PrivateNetwork = h.cfg.Security.PrivateNetworkOnly
		out.WebURL = h.webURL()
		out.LinkSwitch = h.linkPairable()
	}
	if every, timeout, set := h.linkPingTimes(); set {
		out.LinkPingMS, out.LinkPingTimeoutMS = int(every.Milliseconds()), int(timeout.Milliseconds())
	}
	msg := h.linkEndpoints()
	out.HubFP, out.HubFPNext = msg.FP, msg.FPNext
	out.MeshHubs, out.LinkVia = msg.MeshHubs, msg.Via
	for _, e := range msg.Endpoints {
		out.Endpoints = append(out.Endpoints, devicewire.LinkEndpoint{URL: e.URL, Kind: e.Kind})
	}
}

func (h *Hub) DevicesMesh() *devicewire.Mesh { return h.devicesMesh() }
func (h *Hub) WarnKeeperOld(manager string)  { h.warnKeeperOld(manager) }
func (h *Hub) TrustUnknown() bool            { return h.trust.Unknown() }
func (h *Hub) PendingMachineIDs() []string   { return h.trust.PendingIDs() }
func (h *Hub) Revocations() ([]wireids.MachineID, []devicewire.NodeUID) {
	return h.trust.revocations.Snapshot()
}

func (h *Hub) CurrentConnection(manager string) *busConn { return h.busConnOf(manager) }
func (h *Hub) ConnectionPeerReady(c *busConn) bool       { return c != nil && c.peer != nil }
func (h *Hub) HelloPending(c *busConn) bool              { return c == nil || c.devicesHelloPending.Load() > 0 }
func (h *Hub) SendConfig(c *busConn, raw []byte) error {
	ctx := cmp.Or(c.ctx, context.Background())
	return c.peer.NotifyContext(ctx, devicewire.EventConfig, json.RawMessage(raw))
}

func (h *Hub) ClearHelloPending(c *busConn) { c.devicesHelloPending.Add(-1) }
