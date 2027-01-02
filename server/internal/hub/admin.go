package hub

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The hub admin UI (docs/operations/admin.md): /admin and /api/v1/admin/, signed in with the administrator's password, reachable
// only from admin.access. Outside that scope neither exists: page paths fall through to the web client and API paths
// to the app's API, exactly as on a hub without an admin UI.

// processStart is when this personad started (the overview's uptime).
var processStart = time.Now()

// adminState wires the admin handlers to the hub and keeps the public API gateway log timer.
type adminState struct {
	mu       sync.Mutex
	coreOnce sync.Once
	core     *httpauth.Admin
	dr       httpauth.DRRuntime

	// apiGatewayLogged: when plaintext API traffic from the container's gateway was last said to be refused (gate.go).
	apiGatewayLogged time.Time

	// Seams for tests.
	prefixes  func() []httpauth.InterfacePrefix
	container func() bool
	gateways  func() []netip.Addr
	restart   func()
	now       func() time.Time
}

func (h *Hub) adminNow() time.Time {
	if h.admin.now != nil {
		return h.admin.now()
	}
	return time.Now()
}

// adminRoutes puts the admin API on mux and returns the handler for every other path: the web client, with /admin
// in front of it for sources in scope. api is the app's API, where admin requests from outside the scope go.
func (h *Hub) adminRoutes(mux *http.ServeMux, api, web http.Handler) http.Handler {
	open := http.NewServeMux()   // before signing in
	closed := http.NewServeMux() // signed in
	h.adminCore().RegisterAuthRoutes(open, closed)
	h.adminCore().RegisterHubRoutes(closed)
	h.adminCore().RegisterMachineRoutes(closed, h.machineRevokeDeps)
	h.adminLinkSwitchRoutes(closed)   // relayed to the computer's manager (link_switch.go)
	h.adminUsageRoutesRelayed(closed) // the usage sources page, the manager's (devices_routes.go, #2595)
	h.adminCore().RegisterDeviceRoutes(closed)
	h.adminPasswordLoginRoutes(closed)
	h.adminOwnerRoutes(closed)
	h.sharing().RegisterAdminShareRoutes(closed)
	h.sharing().RegisterAdminSessionRoutes(closed)
	h.artifactOwner().RegisterAdminRoutes(closed)
	h.adminCore().RegisterNetworkRoutes(closed)
	h.adminExtensionRoutes(closed)
	// Hub mesh (docs/archive/operations/plan-hub-mesh.md 2.7): /peers and /routes, from the mesh's own file.
	h.registerPeerAdmin(closed)
	httpauth.RegisterDRRoutes(closed, h.drHandlerDeps)
	h.peerCLIRoutes(open) // personad hub pair --peer, personad hub peer … (peer_admin.go)
	h.peerTokenRoutes(open)
	embedded, _ := fs.Sub(webDist, "webdist")
	page := httpauth.AdminPage(filepath.Join(h.cfg.dir, "web"), embedded)
	adminAPI, pages := h.adminCore().Gate(open, jsonRouteErrors(closed), api, web, page, httpauth.AdminIngress{
		Public: func(r *http.Request) bool { return h.sourceOf(r) == sourcePublic },
		DR:     &h.admin.dr, Begin: h.quiesce.begin, End: h.quiesce.end,
	})
	mux.Handle("/api/v1/admin/", adminAPI)
	return pages
}

// supervised is whether something restarts the hub when it exits: systemd (INVOCATION_ID), a container's restart
// policy, or PERSONA_SUPERVISED=1 for anything else that does.
func (h *Hub) supervised() bool {
	return identity.HasServiceSupervisor() || h.adminContainer()
}

// restartHub ends this process the way systemctl stop / docker stop would (SIGTERM: a clean shutdown); systemd's
// Restart=always or the container's restart policy starts it again.
func (h *Hub) restartHub() {
	if h.admin.restart != nil {
		h.admin.restart()
		return
	}
	h.logf("admin: restart requested from the admin UI")
	osproc.TerminateSelf()
}

func (h *Hub) adminCore() *httpauth.Admin {
	h.admin.coreOnce.Do(func() {
		h.admin.core = httpauth.New(h.adminDeps())
	})
	return h.admin.core
}

// adminDeps builds the component dependency surface. The seam closures read h.admin fields at call time so the
// existing test overrides (h.admin.prefixes/container/gateways/now) keep working even when assigned after construction.
func (h *Hub) adminDeps() httpauth.Deps {
	d := httpauth.Deps{
		Dir:       h.cfg.dir,
		Listen:    h.cfg.Listen,
		Token:     h.cfg.Token,
		Version:   func() string { return h.version },
		HubName:   h.hubName,
		HubID:     h.hubID,
		PublicURL: h.cfg.PublicURL,
		Public: func() httpauth.PublicView {
			return httpauth.PublicView{
				TLSListen:     h.cfg.Public.TLSListen,
				Advertise:     h.cfg.Public.Advertise,
				AdvertiseIPv6: h.cfg.Public.AdvertiseIPv6,
				AdvertiseLAN:  h.cfg.Public.AdvertiseLAN,
			}
		},
		Security:          h.httpSecurity,
		File:              h.cfg.Admin,
		Env:               httpauth.AdminEnv,
		FirstSetup:        func() string { return h.cfg.Admin.FirstSetup },
		Now:               h.adminNow,
		Logf:              h.logf,
		RequestLang:       h.requestLang,
		PendingRestart:    h.pendingRestart,
		InitialName:       func() string { return h.cfg.Name },
		DefaultName:       h.defaultHubName,
		StartedAt:         func() time.Time { return processStart.UTC() },
		Supervised:        h.supervised,
		Restart:           h.restartHub,
		SendLinkEndpoints: h.sendLinkEndpoints,
		AdminManagers: func(ctx context.Context) (string, []httpauth.AdminManager, error) {
			def := h.defaultOwner(ctx)
			list, err := h.managerDirectory().AdminList(ctx, def)
			if err != nil {
				return def, nil, err
			}
			managers := make([]httpauth.AdminManager, len(list))
			for i, m := range list {
				managers[i] = httpauth.AdminManager{
					ID: m.ID, Name: m.Name, Online: m.Online, Default: m.ID == def, Builtin: m.Builtin,
					Host: m.Host, Version: m.Version, LastSeen: m.LastSeen,
				}
			}
			return def, managers, nil
		},
		DoctorDir: func() string {
			if h.cfg.dir != "" {
				return h.cfg.dir
			}
			return dataDir()
		},
		Doctor: func(ctx context.Context, dir string, l i18n.Lang) httpauth.DoctorReport {
			report := runDoctor(ctx, dir, l)
			items := report.itemsOrEmpty()
			next := report.nextOrEmpty()
			out := make([]httpauth.DoctorItem, len(items))
			for i, item := range items {
				out[i] = httpauth.DoctorItem{Level: item.Level, Item: item.Item, Detail: item.Detail}
			}
			return httpauth.DoctorReport{Items: out, Next: next}
		},
		Prefixes: func() []httpauth.InterfacePrefix {
			if h.admin.prefixes != nil {
				return h.admin.prefixes()
			}
			return httpauth.LocalInterfacePrefixes()
		},
		Container: h.adminContainer,
		Gateways: func() []netip.Addr {
			if h.admin.gateways != nil {
				return h.admin.gateways()
			}
			if !httpauth.InContainer() {
				return nil
			}
			return httpauth.CachedContainerGateways()
		},
		RemoteIP:   func(r *http.Request) netip.Addr { return remoteIP(r) },
		FromPublic: fromPublicProxy,
		LogGateway: func(ip netip.Addr) {
			h.logf("admin: %s is this container's gateway (port mapping hides the real source): not let into the admin UI as LAN; "+
				"see docs/operations/admin.md for Docker Desktop / OrbStack", ip)
		},
		AdminStore: func() (httpauth.AdminStore, bool) {
			s, ok := h.store.(httpauth.AdminStore)
			return s, ok && h.store != nil
		},
		DeviceStore: func() (httpauth.DeviceTokenStore, bool) {
			s, ok := h.store.(httpauth.DeviceTokenStore)
			return s, ok && h.store != nil
		},
		OwnerBindings: func() (httpauth.OwnerBindingStore, bool) {
			s, ok := h.store.(httpauth.OwnerBindingStore)
			return s, ok && h.store != nil
		},
		OwnerAuto: func() (httpauth.OwnerAutoStore, bool) {
			s, ok := h.store.(httpauth.OwnerAutoStore)
			return s, ok && h.store != nil
		},
		Disk: func() (*httpauth.DiskConfigView, error) {
			cfg, err := h.diskConfig()
			if err != nil || cfg == nil {
				return nil, err
			}
			return &httpauth.DiskConfigView{
				PublicURL: cfg.PublicURL,
				Public: httpauth.PublicView{
					TLSListen:     cfg.Public.TLSListen,
					Advertise:     cfg.Public.Advertise,
					AdvertiseIPv6: cfg.Public.AdvertiseIPv6,
					AdvertiseLAN:  cfg.Public.AdvertiseLAN,
				},
			}, nil
		},
		TLSPin:  h.tlsPin,
		TLSPins: h.tlsPins,
		Endpoints: func() []httpauth.EndpointView {
			eps := h.endpointList()
			out := make([]httpauth.EndpointView, len(eps))
			for i, e := range eps {
				out[i] = httpauth.EndpointView{URL: e.URL, Kind: e.Kind, Port: e.Port, Scheme: e.Scheme, SeenAt: e.SeenAt}
			}
			return out
		},
		Machines: h.machineDeps(),
	}
	return d
}

func (h *Hub) machineDeps() httpauth.MachineDeps {
	return httpauth.MachineDeps{
		DiskMachines: func() ([]httpauth.MachineEntry, bool) {
			cfg, err := h.diskConfig()
			if err != nil || cfg == nil {
				return nil, false
			}
			return machineEntriesHTTP(cfg.Machines), true
		},
		MachineList: h.reg().MachineList,
		LocalMachine: func(id string) *httpauth.MachineDetail {
			m := h.reg().MachineByID(id)
			if m == nil {
				return nil
			}
			return &httpauth.MachineDetail{Address: m.cfg.Address, Proxy: m.cfg.Proxy, Derived: m.derived, Paths: h.pathInfos(m)}
		},
		KnownEntries: func() []httpauth.MachineEntry { return machineEntriesHTTP(h.knownEntries()) },
		KnownEntry: func(id string) *httpauth.MachineEntry {
			mc := h.knownEntry(id)
			if mc == nil {
				return nil
			}
			e := machineEntryHTTP(*mc)
			return &e
		},
		MachineByID: func(id string) *httpauth.MachineDetail {
			m := h.reg().MachineByID(id)
			if m == nil {
				return nil
			}
			return &httpauth.MachineDetail{Address: m.cfg.Address, Proxy: m.cfg.Proxy, Derived: m.derived, Paths: h.pathInfos(m)}
		},
		KeptBy:         h.keptBy,
		LinkPairable:   h.linkPairable,
		PendingRestart: h.pendingRestart,
		RequestLang:    h.requestLang,
		DeviceCaller: func(r *http.Request) httpauth.DeviceCaller {
			p := principalOf(r.Context())
			caller := p.machineCaller()
			return httpauth.DeviceCaller{Actor: caller.Actor, Full: caller.Allowed, Master: p.ID == ""}
		},
		SourceLoopback: func(r *http.Request) bool { return h.sourceOf(r) == sourceLoopback },

		AddOwnedLocalMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, manager string, raw json.RawMessage) error {
			if len(raw) > 0 {
				// Exact original semantics: decode the full local config object and override only
				// ID/Name/Kind/Icon from the request's top-level fields (`local := *in.Config; …`).
				full := &MachineConfig{}
				if err := json.Unmarshal(raw, full); err != nil {
					return err
				}
				full.ID, full.Name, full.Kind, full.Icon = mc.ID, mc.Name, mc.Kind, mc.Icon
				return h.enrollment().AddOwnedLocal(ctx, full, manager)
			}
			return h.enrollment().AddOwnedLocal(ctx, machineConfigFromHTTP(mc), manager)
		},
		AddSSHMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, actor string) (string, error) {
			cfg := machineConfigFromHTTP(mc)
			err := h.addSSHMachine(ctx, cfg, actor)
			return cfg.ID, err
		},
		AddMachine: func(ctx context.Context, mc *httpauth.MachineConfigView, by string) error {
			return h.enrollment().Add(machineConfigFromHTTP(mc), by)
		},
		RenameMachine: h.naming().Rename,
		ServeRemove:   h.serveMachineRemove,
		TestSSH:       h.testMachineSSH,
		PairConnector: h.connectors().Pair,
		NewPairCode: func(ctx context.Context, machine string) (httpauth.PairInfo, error) {
			p, err := h.newPairCode(ctx, machine)
			if err != nil {
				return httpauth.PairInfo{}, err
			}
			return httpauth.PairInfo{Token: p.Token, ExpiresAt: p.ExpiresAt, URL: p.URL, FP: p.FP, PairURL: p.PairURL}, nil
		},
		EditKept:     h.machineTrust().EditKept,
		KeeperErr:    keeperErr,
		RefuseAdd:    func(status int, code string, err error) error { return trust.Refuse(status, code, err) },
		WriteAddErr:  writeAddMachineErr,
		MachineAudit: h.machineTrust().Audit,
		Reconnect: func(id string) {
			if m := h.reg().MachineByID(id); m != nil {
				m.reconnect()
			}
		},
		IsMachineRevoked: h.isMachineRevoked,

		IsMember:  h.peerComponent().IsMember,
		CenterID:  h.peerComponent().CenterID,
		HubNameOf: h.hubNameOf,
		ShortID:   shortID,

		Revoked: func(id string) {
			h.devtok.devices.RevokeCredential(id, h.revocationDeps())
		},
		SendRevocations: func(to []string) { h.peerComponent().SendRevocations(to) },
		NewlyReachable: func(old, v any) []string {
			var ov *federation.TopologyView
			if v != nil {
				ov = v.(*federation.TopologyView)
			}
			return federation.NewlyReachable(nil, ov)
		},
		MeshView: func() any { return h.topologyView() },
	}
}

func (h *Hub) loadDRStartup(ctx context.Context) { h.admin.dr.LoadStartup(ctx, h.store, h.logf) }

func (h *Hub) drHandlerDeps() httpauth.DRHandlerDeps {
	var dir, dbURL string
	var externalMgr bool
	if h.cfg != nil {
		dir, dbURL, externalMgr = h.cfg.dir, h.cfg.DatabaseURL, h.cfg.Assistant.External
	}
	return httpauth.DRHandlerDeps{
		Runtime: &h.admin.dr, Store: h.store, Dir: dir, HubDatabaseURL: dbURL, ExternalManager: externalMgr, Logf: h.logf,
		OnUnquarantine: func() {
			h.forceAssistantUpdated()
			h.devicesConfigChanged()
			h.fleetRegroup()
			h.peerComponent().ResumePeerDialers()
			h.peerComponent().MeshTouch()
		},
	}
}

func machineEntriesHTTP(in []MachineConfig) []httpauth.MachineEntry {
	out := make([]httpauth.MachineEntry, 0, len(in))
	for _, m := range in {
		out = append(out, machineEntryHTTP(m))
	}
	return out
}

func machineEntryHTTP(m MachineConfig) httpauth.MachineEntry {
	return httpauth.MachineEntry{
		ID: m.ID, Name: m.Name, Kind: m.Kind, Icon: m.Icon, SSHHost: m.SSHHost,
		TailcatAddr: m.TailcatAddr, Address: m.Address, Proxy: m.Proxy,
	}
}

// machineConfigFromHTTP rebuilds the root MachineConfig. When the handler captured the full local "config" object,
// its raw JSON is decoded first so every field is preserved; the handler's ID/Name/Kind/Icon overrides win, matching
// the original inline copy.
func machineConfigFromHTTP(mc *httpauth.MachineConfigView) *MachineConfig {
	cfg := &MachineConfig{}
	if mc != nil {
		cfg.ID, cfg.Name, cfg.Kind, cfg.Icon = mc.ID, mc.Name, mc.Kind, mc.Icon
		cfg.SSHHost = mc.SSHHost
		if mc.Address != "" {
			cfg.Address = mc.Address
		}
		if mc.Proxy != "" {
			cfg.Proxy = mc.Proxy
		}
	}
	return cfg
}

func (h *Hub) adminContainer() bool {
	if h.admin.container != nil {
		return h.admin.container()
	}
	return httpauth.InContainer()
}
