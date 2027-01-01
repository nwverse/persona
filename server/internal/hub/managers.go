package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/updatelayers"
)

// Managers (docs/assistant/managers.md): every bus identity of role manager is one, all equal, each a whole assistant. The
// hub keeps the roster (bus_identities, migration 0419: name, its token's hash, where it said it runs, when it was
// last connected), the one-time install codes a new manager trades for its token, and which manager answers what
// belongs to none (the default, at first the assistant the hub starts). All of it is the hub's own: identities,
// connections and auth. The HTTP layer for the roster, join and install scripts lives in hub/federation; this file
// keeps the store, roster projection, bus lifecycle and permission state it is wired to.

// The default manager: the assistant the hub starts (assistantwire.AssistantID), unless the user picked another.
const managerDefaultKey = "managers.default"

// managerBuiltinHideKey: the user asked to keep the built-in manager out of the switcher while it is not used (#9055).
const managerBuiltinHideKey = "managers.builtin_hide"

// managerStore is what the roster needs of the store beyond busStore (internal/db/bus.go on Postgres).
type managerStore interface {
	busStore
	BusIdentityByID(ctx context.Context, id string) (*db.BusIdentity, error)
	SeeBusIdentity(ctx context.Context, id string, where *db.BusIdentity) error
	RenameBusIdentity(ctx context.Context, id, name string) (bool, error)
	AddManagerInstallCode(ctx context.Context, hash string, c db.ManagerInstallCode) error
	RedeemManagerInstallCode(ctx context.Context, codeHash, tokenHash string) (*db.ManagerInstallCode, string, error)
	ExpireManagerInstallCode(ctx context.Context, hash string) (bool, error)
	ManagerInstallCodeByHash(ctx context.Context, hash string) (*db.ManagerInstallCode, error)
	PendingManagerInstalls(ctx context.Context) ([]db.ManagerInstallCode, error)
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

var _ managerStore = (*db.DB)(nil)

func (h *Hub) managerStore() managerStore {
	s, _ := h.busStore().(managerStore)
	return s
}

// defaultManager is the manager the entries that belong to none go to (Siri, the shortcuts, the assistant page as
// the app opens): the user's pick when it is still in the roster, else the assistant.
func (h *Hub) defaultManager(ctx context.Context) string {
	id, _ := h.defaultManagerOrErr(ctx)
	return id
}

// defaultManagerOrErr is defaultManager saying when it is the assistant only because the store did not answer.
func (h *Hub) defaultManagerOrErr(ctx context.Context) (string, error) {
	s := h.managerStore()
	if s == nil {
		return assistantwire.AssistantID, nil
	}
	var id string
	ok, err := s.Setting(ctx, managerDefaultKey, &id)
	if err != nil {
		return assistantwire.AssistantID, err
	}
	if !ok || id == "" {
		return assistantwire.AssistantID, nil
	}
	b, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return assistantwire.AssistantID, err
	}
	if b == nil || b.Role != bus.RoleManager {
		return assistantwire.AssistantID, nil
	}
	return id, nil
}

// managerList is the roster: every manager, then the ones being installed; the default first, then by name.
func (h *Hub) managerList(ctx context.Context) ([]federation.ManagerInfo, error) {
	s := h.managerStore()
	if s == nil {
		return nil, errors.New("no database")
	}
	idents, err := h.busIdentities(ctx, s)
	if err != nil {
		return nil, err
	}
	def := h.defaultOwner(ctx)
	hide := h.builtinHide(ctx)
	builtinNameCustom := h.builtinNameCustom(ctx)
	live := map[string]busPresence{}
	for _, p := range h.busRoster() {
		live[p.ID] = p
	}
	needsYou := h.inboxNeedsYou()
	out := []federation.ManagerInfo{}
	for _, b := range idents {
		if b.Role != bus.RoleManager {
			continue
		}
		builtin := h.builtinManager(b.ID)
		// The built-in assistant's seeded default follows request language; an owner-chosen name (even the seed literal, recorded by the rename marker) is kept.
		m := federation.ManagerInfo{ID: b.ID, Name: managerDisplayName(h.contextLang(ctx), builtin, b.Name, builtinNameCustom), Default: b.ID == def, Builtin: builtin,
			Host: b.Host, MachineUID: b.MachineUID, OS: b.OS, Arch: b.Arch, Deploy: b.Deploy, Version: b.Version, LastSeen: b.LastSeen}
		if p, ok := live[b.ID]; ok {
			since := p.Since
			m.Online, m.Since = true, &since
			m.Host, m.MachineUID, m.OS, m.Arch, m.Deploy, m.Version = p.Host, p.MachineUID, p.OS, p.Arch, p.Deploy, p.Version
			m.PendingRestart = p.PendingRestart
			if p.Switch != nil {
				sw := updatelayers.RedactSwitch(*p.Switch)
				m.Switch = &sw
			}
			m.InboxNeedsYou, m.InboxUnreadNeedsYou = needsYou[b.ID].Count, needsYou[b.ID].Unread
			m.InboxHasOpenHandoffs = needsYou[b.ID].HasOpenHandoffs
			m.Main, m.MainMachineID = h.rosterMainConversation(b.ID)
			federation.ApplyManagerCapabilities(&m, p.Capabilities)
			m.TasksContractsV1 = p.offersTaskContracts()
			m.TasksWriteRoutesV1 = p.offersTaskWrites()
			m.TasksInboxV1 = p.offersTaskInbox()
			m.TasksDecisionLaterV1 = p.offersTaskDecisionLater()
			m.TasksSearchV1 = p.offersTaskSearch()
			m.TasksSummaryV2 = p.offersTaskSummaryV2()
			m.TasksConversationFilter = p.offersTaskConversationFilter()
			m.TasksRoundsV1 = p.offersTaskRounds()
			m.TasksWriteAckV2 = p.offersTaskWriteAckV2()
			m.ModuleFeatures = h.managerModuleFeatures(p)
		}
		if m.Builtin {
			// Not hidden while it is used: the default, a computer of its own, or something in its inbox that needs
			// the user (else the apps would mark that something waits where the switcher cannot go).
			waiting := m.InboxNeedsYou != nil && *m.InboxNeedsYou > 0
			m.Hide = hide
			m.Hidden = hide && !m.Default && !waiting && !h.managerOwnsMachine(b.ID)
		}
		out = append(out, m)
	}
	pending, err := s.PendingManagerInstalls(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range pending {
		if c.ManagerID == assistantwire.AssistantID { // the built-in manager's binding code: it is in the roster already
			continue
		}
		until := c.ExpiresAt
		out = append(out, federation.ManagerInfo{ID: c.ManagerID, Name: c.Name, Installing: &until})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Default != out[j].Default {
			return out[i].Default
		}
		if (out[i].Installing == nil) != (out[j].Installing == nil) {
			return out[i].Installing == nil
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// builtinHide: the user asked to keep the built-in manager out of the switcher (managerInfo.Hide); false when the
// store cannot say.
func (h *Hub) builtinHide(ctx context.Context) bool {
	s := h.managerStore()
	if s == nil {
		return false
	}
	var hide bool
	ok, err := s.Setting(ctx, managerBuiltinHideKey, &hide)
	return err == nil && ok && hide
}

// devicesOwner is the manager that carries the unassigned machines.
func (h *Hub) devicesOwner() string {
	if h != nil && h.cfg != nil && h.cfg.DevicesOwner != "" {
		return h.cfg.DevicesOwner
	}
	return assistantwire.AssistantID
}

func (h *Hub) validateDevicesOwner(ctx context.Context) error {
	return h.validateFixedManager(ctx, "devices_owner", h.cfg.DevicesOwner)
}

// validateFixedManager checks the persisted role. An identity can be enrolled after the Hub starts.
func (h *Hub) validateFixedManager(ctx context.Context, field, id string) error {
	if id == "" {
		return nil
	}
	if !busManagerID.MatchString(id) {
		return fmt.Errorf("%s %q is not a valid manager ID", field, clip(id, 64))
	}
	s := h.managerStore()
	if s == nil {
		return fmt.Errorf("%s cannot be checked without the manager store", field)
	}
	ident, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return fmt.Errorf("check %s %q: %w", field, id, err)
	}
	if ident != nil && ident.Role != bus.RoleManager {
		return fmt.Errorf("%s %q requires a manager identity", field, id)
	}
	return nil
}

// managerOwnsMachine: a machine of hub.json's, or one the apps see (a member hub's), is manager id's (machineOwner).
func (h *Hub) managerOwnsMachine(id string) bool {
	for _, mc := range h.cfgEntries() {
		if h.reg().MachineOwner(mc.ID) == id {
			return true
		}
	}
	for _, m := range h.reg().MachinesNow() {
		if h.reg().MachineOwner(m.cfg.ID) == id {
			return true
		}
	}
	return false
}

// builtinManager: id is the assistant this hub starts itself.
func (h *Hub) builtinManager(id string) bool {
	return id == assistantwire.AssistantID && !h.cfg.Assistant.External
}

// managersChanged tells the apps that asked for it (feature "managers", on ?features= or in client_hello) that the
// roster changed: they read GET /api/v1/managers again. Not in the event log: an app that reconnects reads the list
// anyway.
func (h *Hub) managersChanged() {
	h.ownersChanged() // the default may be another one now (ownership.go)
	h.tellManagers()
	h.phoneToolsChanged()
	h.peerComponent().MeshTouch()
}

// tellManagers is managersChanged's push alone: what the roster says of a manager moved (its inbox's "Needs you"
// count), not who is in it or which is the default, so nothing kept of those is forgotten.
func (h *Hub) tellManagers() {
	h.featuresChanged() // what a manager offers is part of the hello's features (hello.go)
	b := []byte(`{"type":"managers"}`)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.wants("managers") {
			c.queue(b)
		}
	}
}

// The inbox's "Needs you" count of each manager (docs/assistant/managers.md "What the hub keeps of each manager"): the
// inbox is the manager's, so it counts and says the number (inbox.needs_you, after its handshake and on every change),
// and the hub keeps the last one of the connection for the roster. A number that differs from the one before tells
// the apps to read the roster again, once for the numbers that change within inboxNeedsYouPushDelay: a round's items
// triaged one by one move the count a step each, and the apps reload more than the roster on that push.
func init() {
	handleBusEvent(assistantwire.EventInboxNeedsYou, func(h *Hub, c *busConn, params json.RawMessage) {
		var p inboxCounts
		if json.Unmarshal(params, &p) != nil || p.Count == nil || *p.Count < 0 || c.ident.Role != bus.RoleManager {
			return
		}
		if p.Unread != nil && (*p.Unread < 0 || *p.Unread > *p.Count) {
			return
		}
		h.bus.mu.Lock()
		old := c.inboxNeedsYou
		same := sameInboxValue(old.Count, p.Count) && sameInboxValue(old.Unread, p.Unread) && sameInboxValue(old.HasOpenHandoffs, p.HasOpenHandoffs)
		c.inboxNeedsYou = p
		push := !same && !h.bus.needsYouPush
		if push {
			h.bus.needsYouPush = true
		}
		delay := cmp.Or(h.bus.needsYouDelay, inboxNeedsYouPushDelay)
		h.bus.mu.Unlock()
		if push {
			time.AfterFunc(delay, func() {
				h.bus.mu.Lock()
				h.bus.needsYouPush = false // before the push: a count that changes from here on gets its own
				h.bus.mu.Unlock()
				h.tellManagers()
			})
		}
	})
	handleBusEvent(assistantwire.EventManagerStatus, func(h *Hub, c *busConn, params json.RawMessage) {
		var p assistantwire.ManagerStatus
		if json.Unmarshal(params, &p) != nil || c.ident.Role != bus.RoleManager {
			return
		}
		if h.updateManagerStatus(c, p) {
			h.tellManagers()
			h.phoneToolsChanged()
		}
	})
}

// updateManagerStatus commits the update only if this connection still represents the manager.
func (h *Hub) updateManagerStatus(c *busConn, status assistantwire.ManagerStatus) bool {
	capabilities, _ := capabilityList(status.Capabilities)
	modules, _ := capabilityList(status.ModuleFeatures)
	h.bus.mu.Lock()
	if h.bus.current[c.ident.ID] != c {
		h.bus.mu.Unlock()
		return false
	}
	current := c.presence
	next := current
	next.PendingRestart = status.PendingRestart
	next.Switch = status.Switch
	if status.Capabilities != nil {
		next.Capabilities = capabilities
	}
	if status.ModuleFeatures != nil {
		next.Features = replaceModuleFeatures(current.Features, modules)
	}
	if current.sameStatus(next) {
		h.bus.mu.Unlock()
		return false
	}
	c.presence.PendingRestart = next.PendingRestart
	c.presence.Switch = next.Switch
	c.presence.Capabilities = next.Capabilities
	c.presence.Features = next.Features
	h.bus.mu.Unlock()
	if !slices.Equal(disabledNodeModules(current.Features), disabledNodeModules(next.Features)) {
		go h.pushNodeFeatures(c.ident.ID)
	}
	return true
}

// inboxNeedsYouPushDelay is how long after a manager's inbox count changed the apps are told: the changes within it
// are one push, and the roster they then read has the newest numbers.
const inboxNeedsYouPushDelay = time.Second

// A missing count differs from zero. Each event replaces this immutable snapshot.
type inboxCounts struct {
	Count           *int  `json:"count"`
	Unread          *int  `json:"unread"`
	HasOpenHandoffs *bool `json:"has_open_handoffs"`
}

func sameInboxValue[T comparable](a, b *T) bool { return a == b || a != nil && b != nil && *a == *b }

// inboxNeedsYou is the count each connected manager reported on its connection, by id; none for one that has not.
func (h *Hub) inboxNeedsYou() map[string]inboxCounts {
	out := map[string]inboxCounts{}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	for id, c := range h.bus.current {
		if c.inboxNeedsYou.Count != nil {
			out[id] = c.inboxNeedsYou
		}
	}
	return out
}

// newManagerID is an id for a manager made in the app: m- and six hex digits, not one in the roster.
func (h *Hub) newManagerID(ctx context.Context) (string, error) {
	s := h.managerStore()
	pending, err := s.PendingManagerInstalls(ctx)
	if err != nil {
		return "", err
	}
	for range 8 {
		id := "m-" + randomHex(3)
		b, err := s.BusIdentityByID(ctx, id)
		if err != nil {
			return "", err
		}
		if b == nil && !slices.ContainsFunc(pending, func(c db.ManagerInstallCode) bool { return c.ManagerID == id }) {
			return id, nil // nor one made and still waiting for its install
		}
	}
	return "", errors.New("no free manager id")
}

// managerRoutes are the roster's endpoints for the apps (docs/protocol/protocol.md "Managers"). Reading is open to every
// signed-in device; changing it needs a full device (allowed()). The HTTP mechanics live in hub/federation.
func (h *Hub) managerRoutes(api *http.ServeMux) {
	federation.RegisterManagerRoutes(api, h.managerDeps())
}

// managerJoinRoutes is the one route a new manager reaches without a credential: it trades its install code for
// its bus token (`personad manager join`). Outside the apps' auth, like the bus itself; failures count towards the
// source's limit, as a bad token does.
func (h *Hub) managerJoinRoutes(mux *http.ServeMux) {
	federation.RegisterManagerJoinRoute(mux, h.managerDeps())
}

// managerInstallRoutes mounts GET /i/<code> beside the join, outside the apps' auth.
func (h *Hub) managerInstallRoutes(mux *http.ServeMux) {
	federation.RegisterManagerInstallRoutes(mux, h.managerDeps())
}

// managerDeps wires the federation manager HTTP layer to the root's roster, store, lifecycle and permission state.
func (h *Hub) managerDeps() federation.ManagerDeps {
	return federation.ManagerDeps{
		List:           h.managerList,
		DefaultOwner:   h.defaultOwner,
		BotConflicts:   h.managerBotConflicts,
		HasStore:       func() bool { return h.managerStore() != nil },
		NewManagerID:   h.newManagerID,
		NewInstallCode: h.installCodeService().New,
		ManagerByID:    h.managerByID,
		RenameIdentity: func(ctx context.Context, id, name string) error {
			_, err := h.managerStore().RenameBusIdentity(ctx, id, name)
			return err
		},
		MarkBuiltinCustom: func(ctx context.Context) error {
			return h.managerStore().PutSetting(ctx, managerBuiltinNameCustomKey, true)
		},
		SetDefault: func(ctx context.Context, id string) error {
			return h.managerStore().PutSetting(ctx, managerDefaultKey, id)
		},
		SetBuiltinHidden: func(ctx context.Context, hidden bool) error {
			return h.managerStore().PutSetting(ctx, managerBuiltinHideKey, hidden)
		},
		OwnsMachine: h.managerOwnsMachine,

		Commands:       h.managerCommands,
		RestartManager: h.restartManager,
		MoveMachine:    h.reg().MoveMachine,
		MoveSource: h.sourceMoves.Bind(h.reg().WithSourceMove, h.knownManager, func(id string) buswire.Caller {
			if h.busConnOf(id) == nil {
				return nil
			}
			return h.managerCaller(id)
		}, h.logf, registry.ErrUnknownManager, registry.ErrMoveOffline, errSourceInDoubt),
		DevicesOwner:             h.devicesOwner,
		UIPlacementsOwner:        h.uiPlacementsOwner,
		RemovingManager:          h.removingManager,
		HoldLinkSwitch:           h.holdManagerLinkSwitch,
		KeepsAnyKnown:            h.reg().KeepsAnyKnown,
		ReleaseDedicatedMachines: h.reg().ReleaseManagerDedicatedMachines,
		RevokeToken: func(ctx context.Context, id string) error {
			_, err := h.revokeBusToken(ctx, id)
			return err
		},
		ReleaseMachines:    func(ctx context.Context, id string) { h.reg().ReleaseMachines(ctx, id) },
		ForgetManagerState: h.forgetManagerState,
		PushNodeFeatures:   h.pushNodeFeatures,
		ManagerUpdated:     h.managerUpdated,
		ManagersChanged:    h.managersChanged,
		WriteAddMachineErr: writeAddMachineErr,
		Logf:               h.logf,

		ErrInstallCode:          federation.ErrInstallCode,
		ErrNoManager:            errNoManager,
		ErrNotMovable:           registry.ErrNotMovable,
		ErrUnknownManager:       registry.ErrUnknownManager,
		ErrOwnersUnknown:        registry.ErrOwnersUnknown,
		ErrKeeperAway:           errKeeperAway,
		ErrLinkSwitchInProgress: errLinkSwitchInProgress,
		ErrKeepsMachines:        errKeepsMachines,
		ErrMoveOffline:          registry.ErrMoveOffline,
		ErrSourceInDoubt:        errSourceInDoubt,

		SourceKey:            authSourceKey,
		IsPublicSource:       func(r *http.Request) bool { return h.sourceOf(r) == sourcePublic },
		AllowPublicPlaintext: func() bool { return h.cfg.Security.AllowPublicPlaintext },
		ProxyHTTPS:           h.managerProxyHTTPS,
		RateRetry: func(key string, now time.Time) time.Duration {
			return h.devtok.failures.retry(key, now, h.cfg.Security)
		},
		RateFail:          func(key string, now time.Time) { h.devtok.failures.fail(key, now, h.cfg.Security) },
		SecurityError:     h.securityError,
		VoidPlaintextCode: h.installCodeService().VoidPlaintext,

		DRQuarantined:      h.admin.dr.Quarantined,
		DRErrorCode:        func() string { return h.admin.dr.ErrorCode() },
		QuiesceBegin:       func() bool { return h.quiesce.begin() },
		QuiesceEnd:         h.quiesce.end,
		BuiltinJoinRefused: h.installCodeService().BuiltinJoinRefused,
		RedeemCode:         h.installCodeService().Redeem,
		HubID:              h.hubID,
		TLSPins:            h.tlsPins,

		CodeValid: federation.ValidInstallCode,
		LookupInstallCode: func(ctx context.Context, codeHash string) (*db.ManagerInstallCode, error) {
			return h.managerStore().ManagerInstallCodeByHash(ctx, codeHash)
		},
		ManagerImage: h.managerImage,
		Release:      h.managerReleaseSums,
		Build:        h.managerBuild,
		UpdateURL:    h.updateURL,
		Address:      h.managerAddress,
	}
}

// managerByID is manager id as the roster has it (installing ones too).
func (h *Hub) managerByID(ctx context.Context, id string) (federation.ManagerInfo, error) {
	list, err := h.managerList(ctx)
	if err != nil {
		return federation.ManagerInfo{}, err
	}
	for _, m := range list {
		if m.ID == id {
			return m, nil
		}
	}
	return federation.ManagerInfo{}, errNoManager
}

var errNoManager = errors.New("no such manager")

// findManager is managerByID for a handler: false once it answered (404, 503). The federation roster handlers have
// their own equivalent; this one stays for the root admin-machines call site.
func (h *Hub) findManager(w http.ResponseWriter, r *http.Request, id string) (federation.ManagerInfo, bool) {
	m, err := h.managerByID(r.Context(), id)
	switch {
	case errors.Is(err, errNoManager):
		writeErrCode(w, http.StatusNotFound, "no_manager", fmt.Errorf("no manager %q", clip(id, 64)))
		return m, false
	case err != nil:
		writeErr(w, http.StatusServiceUnavailable, err)
		return m, false
	}
	return m, true
}

// installCodeService wires federation's code owner to this Hub's store and connection lifecycle. The once value is
// only initialization: every port closure reads the current store, config and rate limiter.
func (h *Hub) installCodeService() *federation.InstallCodes {
	h.bus.installCodesOnce.Do(func() {
		h.bus.installCodes.Configure(federation.InstallCodeDeps{
			Store: func() federation.InstallCodeStore {
				s := h.managerStore()
				if s == nil {
					return nil
				}
				return s
			},
			ValidManagerID:  busManagerID.MatchString,
			NewManagerToken: func() string { return busTokenPrefix + randomHex(24) },
			BuiltinServiceBound: func() bool {
				return h.cfg != nil && h.cfg.Assistant.ServiceBound()
			},
			PublicSource:  func(r *http.Request) bool { return h.sourceOf(r) == sourcePublic },
			DRQuarantined: h.admin.dr.Quarantined,
			RateFail:      func(key string, now time.Time) { h.devtok.failures.fail(key, now, h.cfg.Security) },
			Logf:          h.logf,
			Changed:       h.managersChanged,
			HangUp: func(id string) {
				h.busHangUp(id, bus.CloseRevoked, "its token was replaced")
			},
		})
	})
	return &h.bus.installCodes
}
