package hub

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	handleTypedBus(assistantwire.FleetApprovalApplyMethod, "invalid prepared setting apply: ", (*Hub).busPreparedSettingApply)
	handleTypedBus(assistantwire.FleetApprovalDiscardMethod, "invalid prepared setting discard: ", (*Hub).busPreparedSettingDiscard)
}

func (h *Hub) busPreparedSettingApply(ctx context.Context, c *busConn, p assistantwire.FleetApprovalApply) (assistantwire.FleetApprovalApplyResult, error) {
	return h.prepared.Apply(ctx, c.ident.ID, p)
}
func (h *Hub) busPreparedSettingDiscard(_ context.Context, c *busConn, p assistantwire.FleetApprovalDiscard) (assistantwire.FleetApprovalDiscardResult, error) {
	return h.prepared.Discard(c.ident.ID, p)
}

func (h *Hub) settingCoordinator() httpauth.SettingCoordinator {
	return h.prepared.Coordinate(h.askVia, h.reg().MachineOwner, func(ctx context.Context, manager, method string, params, out any) error {
		return h.asstOf(manager).callAsIs(ctx, method, params, out)
	})
}

type settingsHost struct{ h *Hub }

func (a settingsHost) Computers() []httpauth.SettingComputer {
	machines := a.h.reg().MachinesNow()
	out := make([]httpauth.SettingComputer, len(machines))
	for i, m := range machines {
		out[i] = settingComputer{m}
	}
	return out
}

func (a settingsHost) Computer(id string) httpauth.SettingComputer {
	m := a.h.reg().MachineByID(id)
	if m == nil {
		return nil
	}
	return settingComputer{m}
}

type settingComputer struct{ m *Machine }

func (c settingComputer) ID() string   { return c.m.cfg.ID }
func (c settingComputer) Name() string { return c.m.name() }
func (c settingComputer) ClaudeDirs(ctx context.Context) ([]string, []proto.ClaudeDir) {
	state := c.m.claudeDirsState(ctx)
	return state.Blocked, state.Dirs
}
func (c settingComputer) CodexDirs(ctx context.Context) ([]string, []proto.CodexDir) {
	state := c.m.codexDirsState(ctx)
	return state.Blocked, state.Dirs
}
func (c settingComputer) ReadClaude(ctx context.Context) ([]string, error) {
	return c.m.readBlockedClaudeDirs(ctx)
}
func (c settingComputer) ReadCodex(ctx context.Context) ([]string, error) {
	return c.m.readBlockedCodexDirs(ctx)
}
func (c settingComputer) WriteClaude(ctx context.Context, patterns []string) error {
	return c.m.setBlockedClaudeDirs(ctx, patterns)
}
func (c settingComputer) WriteCodex(ctx context.Context, patterns []string) error {
	return c.m.setBlockedCodexDirs(ctx, patterns)
}

// managerSettingsTool hands persona_settings on one of manager id's own settings to it (extwire.HubSettingsTool) and
// answers what it says. A change is a card the manager shows, waits for (its own fifteen minutes) and then makes; the
// hub only passes the call on. So it waits as long as its caller does, not callBus's two minutes: those told the
// assistant the change had failed while the card stayed on the phone and was still applied when approved later
// (#5907). When the caller stops waiting, so does the manager, which withdraws its card (serveBus's Cancels). Reading
// (get) shows no card and keeps the two minutes.
func (a settingsHost) ManagerTool(ctx context.Context, id, action string, params any) (string, error) {
	c := a.h.managerCaller(id)
	if action != "get" {
		c.call = a.h.callBusAsIs
	}
	var res struct {
		Text string `json:"text"`
	}
	if err := callExtensionManager(ctx, c, extwire.HubSettingsTool, params, &res); err != nil {
		return "", err
	}
	return res.Text, nil
}

// managerSettings are the manager's persona_settings entries (none while it is away).
func (a settingsHost) ManagerSettings(ctx context.Context, id string) []extwire.Setting {
	if a.h.busConnOf(id) == nil {
		return nil
	}
	var res struct {
		Settings []extwire.Setting `json:"settings"`
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.h.extCallTo(ctx, id, extwire.HubSettingsList, map[string]any{}, &res); err != nil {
		a.h.logf("settings: the manager's: %v", err)
	}
	return res.Settings
}

func (h *Hub) selfSettings() *httpauth.SelfSettings {
	withStore, withPush := h.store != nil, h.push.Stored()
	out := httpauth.NewSelfSettings(settingsHost{h}, withStore, h.userLang, randomHex, h.settingCoordinator())
	var pushOn func() bool
	var setPush func(context.Context, bool) error
	if withPush {
		pushOn, setPush = h.push.GradingOn, h.setPushGrading
	}
	var rd func(context.Context) (i18n.Lang, bool, error)
	var wr func(context.Context, i18n.Lang) (bool, error)
	var rm func(context.Context) (bool, error)
	var sm func(context.Context, bool) error
	if withStore {
		rd = func(c context.Context) (i18n.Lang, bool, error) {
			st, err := h.accountLanguage(c)
			return st.Locale, st.Configured, err
		}
		wr = func(c context.Context, l i18n.Lang) (bool, error) {
			_, ch, err := h.setAccountLanguage(c, l)
			return ch, err
		}
		rm, sm = h.manualRead, h.saveManualRead
	}
	httpauth.HubSelfSettingSpecs(h.userLang, pushOn, setPush, rd, wr, h.assistantUpdated, rm, sm, out.AddScalar)
	if withStore {
		httpauth.MachineSettings(h.userLang, h.reg().MachineList, func(id string) string {
			if m := h.reg().MachineByID(id); m != nil {
				return m.cfg.ID
			}
			return id
		}, func(c context.Context, mid, method, path string, body, out any) error {
			return h.managerHTTP(c, h.reg().MachineOwner(mid), method, path, body, out)
		}, out.AddScalar)
	}
	return out
}
