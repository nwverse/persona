package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/taskcaps/moduleholdtest"
	"github.com/nwverse/persona/server/internal/rpc"
)

func helloManager(t *testing.T, h *Hub, id string, features ...string) *busConn {
	t.Helper()
	c := &busConn{ident: db.BusIdentity{ID: id, Role: bus.RoleManager}, presence: busPresence{ID: id, Features: slices.Clone(features)}, peer: rpc.New("h", io.Discard), helloed: make(chan struct{})}
	h.bus.mu.Lock()
	putEntry(&h.bus.current, id, c)
	h.bus.mu.Unlock()
	return c
}

func managerGone(h *Hub, id string) {
	h.bus.mu.Lock()
	delete(h.bus.current, id)
	h.bus.mu.Unlock()
}

func reportFrom(t *testing.T, h *Hub, c *busConn, r extwire.Report) {
	t.Helper()
	moduleholdtest.AcceptReport(t, r, func(raw json.RawMessage) { busEvents[extwire.EventReport](h, c, raw) })
}

func volcReport(on bool) extwire.Report {
	return extwire.Report{Features: []string{"example_feed"}, Modules: []extwire.ModuleProvider{{ID: "volc", On: on}}}
}

func wantFeatures(t *testing.T, step string, got []string, has, hasNot []string) {
	t.Helper()
	moduleholdtest.WantFeatures(t, step, got, has, hasNot)
}

func TestRealtimeHelloAwaitsManager(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	h.bus.initialHello.Configure(true, h.defaultOwnerOrErr, h.managerStore(), h.liveManagerHello)
	srv := httptest.NewServer(h.routes())
	t.Cleanup(func() { srv.Close(); waitHubWorkers(t, h) })
	moduleholdtest.CheckStartupHello(t, moduleholdtest.HubHarness{BaseURL: srv.URL, Client: srv.Client(), Token: h.cfg.Token,
		BusTokens: map[string]string{assistantwire.AssistantID: busToken(t, h, assistantwire.AssistantID, "Primary")}})
}

func TestRealtimeHelloReadinessTransitions(t *testing.T) {
	moduleholdtest.CheckReadinessTransitions(t, func(t *testing.T, promotion bool, persist func(context.Context, string, *db.BusIdentity) error) moduleholdtest.ReadinessTransition[principal] {
		h := newTestHub(t)
		h.bus.idents = &busSeenCtxStore{managerStore: newMemManagerStore(), onSee: persist}
		busToken(t, h, "m-ready", "Ready")
		c := helloManager(t, h, "m-ready", "modules", "module.recording")
		h.bus.initialHello.Configure(true, h.defaultOwnerOrErr, h.managerStore(), h.liveManagerHello)
		if promotion {
			managerGone(h, c.ident.ID)
			requireNoError(t, h.busAccept(t.Context(), c, busPresence{probation: true, writerEpoch: 2, Features: c.presence.Features}))
			requireNoError(t, h.managerStore().PutSetting(t.Context(), federation.ManagerDefaultKey, c.ident.ID))
			h.ownersChanged()
		}
		return moduleholdtest.ReadinessTransition[principal]{Admission: h.clientAdmission(), Principal: principal{Role: roleFull}, Cleanup: func() { managerGone(h, c.ident.ID) }, Change: func() error {
			if err := h.managerStore().PutSetting(t.Context(), federation.ManagerDefaultKey, c.ident.ID); err != nil {
				return err
			}
			if promotion {
				_, err := h.handleManagerHandover(t.Context(), c, assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseConfirmed, Epoch: 2})
				return err
			}
			h.ownersChanged()
			return nil
		}}
	})
}

func TestManagerOfflineModuleHelloHold(t *testing.T) {
	h := newTestHub(t)
	h.bus.idents = newMemManagerStore()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	h.bus.moduleHold.SetClock(func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now })
	srv := httptest.NewServer(h.routes())
	t.Cleanup(func() { srv.Close(); waitHubWorkers(t, h) })
	moduleholdtest.RunHubScenarios(t, moduleholdtest.HubHarness{
		BaseURL: srv.URL, Client: srv.Client(), Token: h.cfg.Token,
		BusTokens: map[string]string{assistantwire.AssistantID: busToken(t, h, assistantwire.AssistantID, "Primary"), "m-other": busToken(t, h, "m-other", "Other")},
		WaitOffline: func(t *testing.T, id string) {
			eventually(t, 5*time.Second, "offline", func() bool { h.bus.mu.Lock(); defer h.bus.mu.Unlock(); return h.bus.current[id] == nil })
		},
		AdvanceClock:        func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() },
		SeedUntrustedReport: func(id string, feats []string) { h.keepExtReport(id, &extwire.Report{Features: feats}) },
		HealthModuleState:   h.defaultModuleState, RevokeManager: h.revokeBusToken, ForgetManager: h.forgetManagerState,
	})
}

// Only approved default-manager providers with a modules marker can override their own listed module.
func TestReportedModulesNeedMarker(t *testing.T) {
	h := newTestHub(t)
	t.Cleanup(func() { waitHubWorkers(t, h) })
	a := helloManager(t, h, assistantwire.AssistantID) // an older manager: no marker, no module flags
	reportFrom(t, h, a, volcReport(true))
	wantFeatures(t, "no marker", h.features(), []string{"example_feed"}, []string{"modules", "module.volc"})

	helloManager(t, h, assistantwire.AssistantID, "modules", "module.briefing")
	wantFeatures(t, "marker", h.features(), []string{"modules", "module.briefing", "module.volc"}, nil)

	// The built-in volc announced in the hello gives way to an installed provider that is off.
	a = helloManager(t, h, assistantwire.AssistantID, "modules", "module.briefing", "module.volc")
	wantFeatures(t, "built-in and installed on", h.features(), []string{"module.volc", "module.briefing"}, nil)
	reportFrom(t, h, a, volcReport(false))
	wantFeatures(t, "installed off", h.features(), []string{"modules", "module.briefing"}, []string{"module.volc"})

	// An older manager's report has no modules: the hello's built-in flags stand as they are.
	reportFrom(t, h, a, extwire.Report{Features: []string{"example_feed"}})
	wantFeatures(t, "report without modules", h.features(), []string{"module.volc", "module.briefing"}, nil)

	// Only listed ids count, and only the default manager's report.
	reportFrom(t, h, a, extwire.Report{Modules: []extwire.ModuleProvider{{ID: "volc2", On: true}, {ID: "briefing", On: false}}})
	wantFeatures(t, "unlisted ids", h.features(), []string{"module.volc", "module.briefing"}, []string{"module.volc2"})
	other := helloManager(t, h, "m-other", "modules")
	reportFrom(t, h, other, volcReport(false))
	wantFeatures(t, "another manager's report", h.features(), []string{"module.volc"}, nil)
	a = helloManager(t, h, assistantwire.AssistantID, "modules")
	reportFrom(t, h, a, extwire.Report{})
	reportFrom(t, h, other, volcReport(true))
	wantFeatures(t, "another manager's provider", h.features(), []string{"modules"}, []string{"module.volc"})
}

// The default manager going offline takes its providers' flags with it, as it takes its built-in modules' flags.
func TestReportedModulesGoneWhileManagerOffline(t *testing.T) {
	h := newTestHub(t)
	t.Cleanup(func() { waitHubWorkers(t, h) })
	a := helloManager(t, h, assistantwire.AssistantID, "modules")
	reportFrom(t, h, a, volcReport(true))
	wantFeatures(t, "online", h.features(), []string{"modules", "module.volc"}, nil)
	managerGone(h, assistantwire.AssistantID)
	wantFeatures(t, "offline", h.features(), nil, []string{"modules", "module.volc"})
	if r := h.extReportOf(assistantwire.AssistantID); r == nil || len(r.Modules) != 1 {
		t.Fatalf("the report was not kept while the manager is away: %+v", r)
	}
}

// Reconnect uses the retained provider report until the manager sends a replacement.
func TestReportedModulesSurviveManagerReconnect(t *testing.T) {
	h := newTestHub(t)
	t.Cleanup(func() { waitHubWorkers(t, h) })
	a := helloManager(t, h, assistantwire.AssistantID, "modules")
	reportFrom(t, h, a, volcReport(true))
	managerGone(h, assistantwire.AssistantID)
	wantFeatures(t, "away", h.features(), nil, []string{"module.volc"})
	a = helloManager(t, h, assistantwire.AssistantID, "modules")
	wantFeatures(t, "back, before its report", h.features(), []string{"modules", "module.volc"}, nil)
	reportFrom(t, h, a, volcReport(false))
	wantFeatures(t, "back, provider off", h.features(), []string{"modules"}, []string{"module.volc"})
	reportFrom(t, h, a, volcReport(true))
	wantFeatures(t, "back, provider on", h.features(), []string{"modules", "module.volc"}, nil)
}

// Restart restores provider flags before the next report (loadExtReport).
func TestReportedModulesSurviveHubRestart(t *testing.T) {
	ctx := context.Background()
	store := newMeshStore()
	h := newTestHub(t)
	h.store = store
	a := helloManager(t, h, assistantwire.AssistantID, "modules")
	reportFrom(t, h, a, volcReport(true))
	waitFor(t, "the report with its modules to be saved", func() bool {
		var got extwire.Report
		ok, err := store.Setting(ctx, extReportKey, &got)
		return err == nil && ok && len(got.Modules) == 1 && got.Modules[0] == extwire.ModuleProvider{ID: "volc", On: true}
	})
	waitHubWorkers(t, h)

	restarted := newTestHub(t)
	restarted.store = store
	t.Cleanup(func() { waitHubWorkers(t, restarted) })
	wantFeatures(t, "restarted, no manager yet", restarted.features(), nil, []string{"modules", "module.volc"})
	restarted.loadExtReport(ctx)
	wantFeatures(t, "restarted, loaded, no manager yet", restarted.features(), nil, []string{"module.volc"})
	helloManager(t, restarted, assistantwire.AssistantID, "modules")
	wantFeatures(t, "restarted, manager's hello", restarted.features(), []string{"modules", "module.volc"}, nil)
}

// Node configuration and client hello carry identical provider-aware features.
func TestNodeHubFeaturesCarryReportedModules(t *testing.T) {
	h := newTestHub(t)
	t.Cleanup(func() { waitHubWorkers(t, h) })
	m := newMachine(h, MachineConfig{ID: "computer"})
	moduleholdtest.CheckNodeModuleFeatures(t,
		func(features ...string) *busConn { return helloManager(t, h, assistantwire.AssistantID, features...) },
		func(c *busConn, on bool) { reportFrom(t, h, c, volcReport(on)) },
		func() json.RawMessage {
			return h.machineConnected(context.Background(), m, time.Now()).Configure["hub_features"]
		}, h.features)
}

func TestReportedModulesCarryVoice(t *testing.T)    { checkReportedModule(t, "voice") }
func TestReportedModulesCarryIMessage(t *testing.T) { checkReportedModule(t, "imessage") }
func TestOfficeReportedModule(t *testing.T)         { checkReportedModule(t, "office") }

// Providers override built-ins; uninstall restores the original flags without duplicates.
func checkReportedModule(t *testing.T, id extwire.ModuleID) {
	t.Helper()
	h := newTestHub(t)
	t.Cleanup(func() { waitHubWorkers(t, h) })
	var a *busConn

	moduleholdtest.CheckReportedModule(t, id,
		func(features ...string) { a = helloManager(t, h, assistantwire.AssistantID, features...) },
		func(r extwire.Report) { reportFrom(t, h, a, r) },
		h.features)
}
