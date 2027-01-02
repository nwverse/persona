package setupservice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/pgdocker"
	"github.com/nwverse/persona/server/internal/update"
)

// ManagerConfig is the hub.json slice the built-in manager service step reads.
type ManagerConfig = managerConfig

type managerConfig struct {
	Listen            string
	Token             string
	AssistantExternal bool
	AssistantMode     string
}

// StartsBuiltin says the hub starts the built-in manager itself.
func (c ManagerConfig) StartsBuiltin() bool {
	return !c.AssistantExternal && (c.AssistantMode == "" || c.AssistantMode == "child")
}

// ServiceBound says the built-in manager is a service of its own bound with a one-time code.
func (c ManagerConfig) ServiceBound() bool {
	return !c.AssistantExternal && c.AssistantMode == "service"
}

// ManagerDeps are the Setup instance's process, output and code ports. HubRestart dynamically calls the callback the
// service step installed; Code and VoidCode open the configured database only when the manager step needs them.
type ManagerDeps = managerDeps

type managerDeps struct {
	SetupServiceEnv
	IsContainer func() bool
	Sleep       func(time.Duration)
	Wait        time.Duration
	HubRestart  func(context.Context) error
	Code        func(context.Context) (string, error)
	VoidCode    func(context.Context, string) error
}

// Manager owns one setup run's mode switch and rollback state. A new value is created for each `hub setup` config
// phase; no package-global previous mode or switch flag exists.
type Manager = manager

type manager struct {
	ManagerDeps
	service  *setupService
	switched bool
	prevMode string
}

// NewManager binds the manager step to this setup run.
func NewManager(deps ManagerDeps) *Manager {
	if deps.Sleep == nil {
		deps.Sleep = time.Sleep
	}
	m := &Manager{ManagerDeps: deps}
	m.service = newSetupService(deps.SetupServiceEnv, SetupServiceConfig{})
	return m
}

func (m *manager) container() bool { return m.IsContainer != nil && m.IsContainer() }

func (m *manager) systemctl(ctx context.Context, args ...string) error {
	return m.service.systemctl(ctx, args...)
}

func (m *manager) programVersion(ctx context.Context, path string) (string, error) {
	out, err := m.Run(ctx, nil, path, "version", "-v")
	return strings.TrimSpace(string(out)), err
}

func (m *manager) unitProgram(name string) string { return m.service.unitProgram(name) }

// managerInfo is the connected manager entry the loopback roster endpoint returns.
type managerInfo struct {
	ID      string `json:"id"`
	Online  bool   `json:"online"`
	Deploy  string `json:"deploy"`
	Version string `json:"version"`
}

// The built-in manager's own service in `personad hub setup` (docs/assistant/managers.md "The built-in manager as its
// own service"). A new install's hub.json says assistant.mode service, so the hub never starts the built-in manager;
// an existing hub's stays as it is unless --manager-service. Setup then makes the one-time code (as `persona-hub
// manager-code` does) and runs `<root>/bin/personad manager install --builtin --join <the hub on loopback>` with the
// code in its environment: the manager's program keeps a binding that works or trades the code, and writes its
// manager.json and its own unit (persona-manager-assistant.service, or the launchd agent com.persona.manager.assistant)
// itself; the hub writes neither. Last, setup waits until the hub has it on the bus. A switch of an existing hub
// (--manager-service) is checked with the manager's program first, and undone when it cannot be finished: the hub
// starts its child again, so the built-in manager is never left with nothing to run it.

// canManagerService: setup installs services here, and so the built-in manager's own service too: a Mac, or Linux
// with a systemd user instance (without one the service step stops and says to rerun with --no-service).
func (m *manager) CanManagerService(ctx context.Context) bool {
	if m.NoService || m.container() {
		return false
	}
	switch m.GOOS {
	case "darwin":
		return true
	case "linux":
		return m.UserSystemd(ctx)
	}
	return false
}

// userSystemd: systemctl --user works here.
func (m *manager) UserSystemd(ctx context.Context) bool {
	if _, err := m.LookPath("systemctl"); err != nil {
		return false
	}
	return m.systemctl(ctx, "show-environment") == nil
}

// noManagerServiceWhy says why canManagerService is false.
func (m *manager) NoManagerServiceWhy(ctx context.Context) string {
	switch {
	case m.NoService:
		return "--no-service"
	case m.container():
		return i18n.T(m.Lang, "hub-setup.why_container")
	case m.GOOS == "linux" && !m.UserSystemd(ctx):
		return i18n.T(m.Lang, "hub-setup.why_no_systemd")
	}
	return i18n.T(m.Lang, "hub-setup.why_no_service", i18n.Args{"os": m.GOOS})
}

// toManagerService sets an existing hub's assistant.mode to service (--manager-service); changed false when it was.
// Before it changes anything, the manager's program that will run the service says it can be installed here (an
// older one does not know how: the hub would be left with no built-in manager).
func (m *manager) ToManagerService(ctx context.Context) (changed bool, err error) {
	var mode string
	if raw, err := httpauth.ReadHubJSON(m.Root); err == nil {
		if a, err := raw.Object("assistant"); err == nil && a != nil {
			if m, ok := a.Get("mode"); ok {
				_ = json.Unmarshal(m, &mode)
			}
		}
	}
	// The binary the service step will run: personad, or an older layout's compat.DaemonBinary it links personad to.
	bin := filepath.Join(m.Root, "bin", "personad")
	if _, err := os.Stat(bin); err != nil {
		bin = filepath.Join(m.Root, "bin", compat.DaemonBinary)
	}
	if _, statErr := os.Stat(bin); statErr == nil && mode != "service" {
		if out, err := m.Run(ctx, []string{"PERSONA_HOME=" + m.Root}, bin, managerconf.BuiltinCheckArgs()...); err != nil {
			why := lastLine(string(out))
			if why == "" {
				why = err.Error()
			}
			return false, m.Fail("config", i18n.T(m.Lang, "hub-setup.manager_check_failed", i18n.Args{"error": why}),
				i18n.T(m.Lang, "hub-setup.manager_check_failed_next", i18n.Args{"bin": bin}))
		}
	}
	err = httpauth.EditHubJSON(m.Root, func(o *httpauth.JSONObject) error {
		a, err := o.Object("assistant")
		if err != nil {
			return err
		}
		if a == nil {
			a = &httpauth.JSONObject{}
		}
		var external bool
		if raw, ok := a.Get("external"); ok && json.Unmarshal(raw, &external) == nil && external {
			return errManagerExternal
		}
		var mode string
		if raw, ok := a.Get("mode"); ok {
			_ = json.Unmarshal(raw, &mode)
		}
		if mode == "service" {
			return nil
		}
		changed, m.prevMode = true, mode
		if err := a.Set("mode", "service"); err != nil {
			return err
		}
		o.SetObject("assistant", a)
		return nil
	})
	switch {
	case errors.Is(err, errManagerExternal):
		return false, m.Fail("config", i18n.T(m.Lang, "hub-setup.manager_external"),
			i18n.T(m.Lang, "hub-setup.manager_external_next", i18n.Args{"path": m.HubJSON()}))
	case err != nil:
		return false, m.Fail("config", m.WriteFailed(m.HubJSON(), err), i18n.T(m.Lang, "hub-setup.check_permissions"))
	}
	m.switched = changed
	return changed, nil
}

// undoSwitch puts assistant.mode back as it was before this run's --manager-service, takes away the built-in
// manager's service as far as it got (its binding stays; the hub's child gets a token of its own), and restarts the
// hub so that it starts its child again. It says what it did.
func (m *manager) UndoSwitch(ctx context.Context, bin string) string {
	err := httpauth.EditHubJSON(m.Root, func(o *httpauth.JSONObject) error {
		a, err := o.Object("assistant")
		if err != nil || a == nil {
			return err
		}
		if m.prevMode == "" {
			a.Del("mode")
		} else if err := a.Set("mode", m.prevMode); err != nil {
			return err
		}
		o.SetObject("assistant", a)
		return nil
	})
	if err != nil {
		return i18n.T(m.Lang, "hub-setup.undo_failed", i18n.Args{"error": err.Error()})
	}
	m.switched = false
	_, _ = m.Run(ctx, []string{"PERSONA_HOME=" + m.Root}, bin, "manager", "uninstall", "--builtin")
	if m.HubRestart == nil {
		return i18n.T(m.Lang, "hub-setup.undo_done")
	}
	if err := m.HubRestart(ctx); err != nil {
		return i18n.T(m.Lang, "hub-setup.undo_restart_failed", i18n.Args{"error": err.Error()})
	}
	return i18n.T(m.Lang, "hub-setup.undo_restarted")
}

var errManagerExternal = errors.New("assistant.external")

// managerLog is where the built-in manager's service logs, for the lines setup prints.
func (m *manager) managerLog(ctx context.Context) string {
	expectedLog := managerconf.BuiltinLogPath(m.Root)
	if m.GOOS == "darwin" {
		return i18n.T(m.Lang, "hub-setup.manager_log_file", i18n.Args{"path": expectedLog})
	}
	if m.builtinSystemdUsesLogFile(ctx, expectedLog) {
		return i18n.T(m.Lang, "hub-setup.manager_log_file", i18n.Args{"path": expectedLog})
	}
	return i18n.T(m.Lang, "hub-setup.manager_log_journal", i18n.Args{"service": managerconf.BuiltinService})
}

func (m *manager) builtinSystemdUsesLogFile(ctx context.Context, expectedLog string) bool {
	if expectedLog == "" || m.Run == nil {
		return false
	}
	run := func(cctx context.Context, maxBytes int, args ...string) ([]byte, bool, error) {
		out, err := m.Run(cctx, nil, "systemctl", args...)
		if len(out) > maxBytes {
			return out[:maxBytes], true, err
		}
		return out, false, err
	}
	for _, unit := range managerconf.BuiltinSystemdUnits() {
		usesFile, loaded := managerconf.BuiltinSystemdUnitUsesLogFile(ctx, unit, expectedLog, run)
		if loaded {
			return usesFile
		}
	}
	return false
}

// builtinManager is setup's manager step.
func (m *manager) RunBuiltinManager(ctx context.Context, cfg ManagerConfig) error {
	a := cfg
	bin := filepath.Join(m.Root, "bin", "personad")
	switch {
	case a.AssistantExternal:
		m.Report("manager", true, i18n.T(m.Lang, "hub-setup.manager_external_ok"), "")
		return nil
	case a.StartsBuiltin():
		next := ""
		if m.CanManagerService(ctx) {
			next = i18n.T(m.Lang, "hub-setup.manager_child_next")
		}
		m.Report("manager", true, i18n.T(m.Lang, "hub-setup.manager_child"), next)
		return nil
	case !a.ServiceBound():
		m.Report("manager", false, i18n.T(m.Lang, "hub-setup.manager_mode_unknown", i18n.Args{"mode": a.AssistantMode}),
			i18n.T(m.Lang, "hub-setup.manager_mode_unknown_next", i18n.Args{"path": m.HubJSON()}))
		return nil
	case !m.CanManagerService(ctx) && m.BuiltinOnline(ctx, cfg):
		m.Report("manager", true, i18n.T(m.Lang, "hub-setup.manager_service_running", i18n.Args{"why": m.NoManagerServiceWhy(ctx)}), "")
		return nil
	case !m.CanManagerService(ctx):
		// Nothing runs the built-in manager here unless the user does: a problem, with both ways out.
		m.Report("manager", false, i18n.T(m.Lang, "hub-setup.manager_service_unattended", i18n.Args{"why": m.NoManagerServiceWhy(ctx)}),
			i18n.T(m.Lang, "hub-setup.manager_service_unattended_next", i18n.Args{"url": managerconf.LocalHubURL(cfg.Listen), "bin": bin}))
		return nil
	}
	retry := i18n.T(m.Lang, "hub-setup.manager_retry_switched")
	if !m.switched {
		// (a switch an earlier run made is not known here: the way back is said every time)
		retry = i18n.T(m.Lang, "hub-setup.manager_retry")
	}
	code, err := m.Code(ctx)
	if err != nil {
		detail := i18n.T(m.Lang, "hub-setup.manager_code_failed", i18n.Args{"error": err.Error()})
		if m.switched {
			detail += m.Sep() + m.UndoSwitch(ctx, bin)
		}
		return m.Fail("manager", detail, retry)
	}
	// The code goes in the environment, never on the command line: any user here can read that while it runs, and
	// the hub trades this code from its own machine without another credential. One the program did not trade (it
	// kept a binding that works, or stopped first) is voided after.
	programBefore := m.builtinProgram()
	_, _, wasActive := m.builtinActiveService(ctx)
	out, err := m.Run(ctx, []string{"PERSONA_HOME=" + m.Root, managerconf.BuiltinCodeEnv + "=" + code},
		bin, managerconf.BuiltinInstallArgs(managerconf.LocalHubURL(cfg.Listen))...)
	_ = m.VoidCode(ctx, code)
	if err != nil {
		why := lastLine(string(out))
		if why == "" {
			why = err.Error()
		}
		detail := i18n.T(m.Lang, "hub-setup.manager_install_failed", i18n.Args{"error": why})
		if m.switched {
			detail += m.Sep() + m.UndoSwitch(ctx, bin)
		}
		return m.Fail("manager", detail, retry)
	}
	unit := managerconf.BuiltinService
	if m.GOOS == "darwin" {
		unit = managerconf.BuiltinLabel
	}
	programAfter := m.builtinProgram()
	programSwitched := programBefore != "" && programAfter != "" && updateprogram.ResolvePath(programBefore) != updateprogram.ResolvePath(programAfter)
	restartedForBinary := strings.Contains(string(out), managerconf.BuiltinRestartedNewVersion)
	if !restartedForBinary && !programSwitched && wasActive && programAfter != "" {
		if activeName, printOut, active := m.builtinActiveService(ctx); active {
			restarted, rerr := m.RestartStaleBuiltinManager(ctx, cfg, activeName, printOut, programAfter)
			if rerr != nil {
				return m.Fail("manager", i18n.T(m.Lang, "hub-setup.manager_restart_failed", i18n.Args{"unit": unit, "error": rerr.Error()}), m.managerLog(ctx))
			}
			restartedForBinary = restarted
		}
	}
	note := ""
	switch {
	case programSwitched && wasActive:
		note = m.Sep() + i18n.T(m.Lang, "hub-setup.switched_restarted_it", i18n.Args{"program": filepath.Base(programAfter)})
	case programSwitched:
		note = m.Sep() + i18n.T(m.Lang, "hub-setup.switched", i18n.Args{"program": filepath.Base(programAfter)})
	case restartedForBinary:
		note = m.Sep() + i18n.T(m.Lang, "hub-setup.manager_updated")
	}
	wantVersion := ""
	if restartedForBinary && programAfter != "" {
		wantVersion = m.binaryVersion(ctx, programAfter)
	}
	wait := m.Wait
	deadline := time.Now().Add(wait)
	for {
		if m.builtinOnlineVersion(ctx, cfg, wantVersion) {
			m.Report("manager", true, i18n.T(m.Lang, "hub-setup.manager_online", i18n.Args{"unit": unit})+note, "")
			return nil
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		m.Sleep(time.Second)
	}
	// The hub runs and the phone can pair: say what is wrong and go on (its service keeps trying).
	// (said every time: a switch an earlier run made is not known here)
	next := m.managerLog(ctx) + m.Sep() + i18n.T(m.Lang, "hub-setup.manager_back_to_child")
	m.Report("manager", false, i18n.T(m.Lang, "hub-setup.manager_offline", i18n.Args{"unit": unit, "count": int(wait.Seconds())})+note, next)
	return nil
}

// binaryVersion returns the first line of `<path> version -v`, or "" when unavailable.
func (m *manager) binaryVersion(ctx context.Context, path string) string {
	out, err := m.programVersion(ctx, path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(line)
}

// restartStaleBuiltinManager checks whether the running built-in manager service is on a deleted/replaced
// executable, a different version than programAfter, or a changed binary hash, and restarts it if so.
func (m *manager) RestartStaleBuiltinManager(ctx context.Context, cfg ManagerConfig, activeName, printOut, programAfter string) (bool, error) {
	stamp := managerconf.BuiltinServiceStamp(m.Root)
	sum, stampChanged, hasBin := update.BinaryStampChanged(stamp, programAfter)
	var liveStale, liveCurrent bool
	switch m.GOOS {
	case "linux":
		if out, err := m.Run(ctx, nil, "systemctl", "--user", "show", "-p", "MainPID", "--value", activeName); err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil && pid > 0 {
				inspect := m.InspectPID
				if inspect == nil {
					inspect = update.InspectLinuxProcessExe
				}
				if exe, deleted, info, ok := inspect(pid); ok {
					liveStale, liveCurrent = update.LinuxExecutableState(exe, deleted, info, programAfter, false)
				}
			}
		}
	case "darwin":
		if pid, prog := update.ParseLaunchdRunningPID(printOut); pid > 0 {
			if lsofOut, err := m.Run(ctx, nil, "/usr/sbin/lsof", "-a", "-p", strconv.Itoa(pid), "-d", "txt", "-F0fiDn"); err == nil {
				liveStale, liveCurrent = update.LaunchdExecutableState(string(lsofOut), programAfter, prog)
			}
		}
	}
	versionStale := false
	if !liveStale {
		if info, ok := m.builtinStatus(ctx, cfg); ok && info.Online && info.Deploy == "service" && info.Version != "" {
			if wantVer := m.binaryVersion(ctx, programAfter); wantVer != "" && info.Version != wantVer {
				versionStale = true
			}
		}
	}
	if !liveStale && !versionStale && (liveCurrent || !hasBin || !stampChanged) {
		if liveCurrent && sum != "" {
			update.WriteBinaryStamp(stamp, sum)
		}
		return false, nil
	}
	var out []byte
	var err error
	switch m.GOOS {
	case "darwin":
		out, err = m.Run(ctx, nil, "launchctl", "kickstart", "-k", "gui/"+strconv.Itoa(m.UID)+"/"+activeName)
	default:
		out, err = m.Run(ctx, nil, "systemctl", "--user", "restart", activeName)
	}
	if err != nil {
		if line := pgdocker.FirstLine(string(out)); line != "" {
			return false, errors.New(line)
		}
		return false, err
	}
	update.WriteBinaryStamp(stamp, sum)
	return true, nil
}

// builtinProgram is the program the built-in manager's service runs, under its name or its former one: its unit as
// the user's systemd reads it, or its launchd agent; "" for none.
func (m *manager) builtinProgram() string {
	id := assistantwire.AssistantID
	if m.GOOS == "darwin" {
		for _, label := range []string{managerconf.BuiltinLabel, compat.LegacyManagerLabel(id)} {
			if job, ok := updateprogram.ReadLaunchdJob(filepath.Join(m.Home, "Library", "LaunchAgents", label+".plist")); ok && len(job.Args()) > 0 {
				return updateprogram.HomePath(job.Args()[0], m.Home)
			}
		}
		return ""
	}
	for _, unit := range []string{managerconf.BuiltinService + ".service", compat.LegacyManagerUnit(id)} {
		if p := m.unitProgram(unit); p != "" {
			return p
		}
	}
	return ""
}

// builtinActiveService returns the active service name (systemd unit or launchd label), any launchctl print
// output on macOS, and whether the built-in manager's service is running under its current or former name.
func (m *manager) builtinActiveService(ctx context.Context) (name, printOut string, active bool) {
	id := assistantwire.AssistantID
	if m.GOOS == "darwin" {
		for _, label := range []string{managerconf.BuiltinLabel, compat.LegacyManagerLabel(id)} {
			if out, err := m.Run(ctx, nil, "launchctl", "print", "gui/"+strconv.Itoa(m.UID)+"/"+label); err == nil {
				return label, string(out), true
			}
		}
		return "", "", false
	}
	for _, unit := range []string{managerconf.BuiltinService + ".service", compat.LegacyManagerUnit(id)} {
		if _, err := m.Run(ctx, nil, "systemctl", "--user", "is-active", "--quiet", unit); err == nil {
			return unit, "", true
		}
	}
	return "", "", false
}

// builtinStatus reads the built-in manager's entry from GET /api/v1/managers on loopback.
func (m *manager) builtinStatus(ctx context.Context, cfg ManagerConfig) (managerInfo, bool) {
	client, done := loopbackClient()
	defer done()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, managerconf.CLIHubURL(cfg.Listen)+"/api/v1/managers", nil)
	if err != nil {
		return managerInfo{}, false
	}
	req.Header = managerconf.CLIHubHeaders(req.URL.Path, cfg.Token)
	resp, err := client.Do(req)
	if err != nil {
		return managerInfo{}, false
	}
	defer resp.Body.Close()
	var body struct {
		Managers []managerInfo `json:"managers"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil {
		return managerInfo{}, false
	}
	for _, m := range body.Managers {
		if m.ID == assistantwire.AssistantID {
			return m, true
		}
	}
	return managerInfo{}, false
}

// builtinOnline: the hub has the built-in manager on its bus as a service of its own (GET /api/v1/managers, from
// loopback: loopbackClient).
func (m *manager) BuiltinOnline(ctx context.Context, cfg ManagerConfig) bool {
	return m.builtinOnlineVersion(ctx, cfg, "")
}

// builtinOnlineVersion is builtinOnline, additionally requiring the connected manager's reported version to match
// wantVersion when both are non-empty.
func (m *manager) builtinOnlineVersion(ctx context.Context, cfg ManagerConfig, wantVersion string) bool {
	info, ok := m.builtinStatus(ctx, cfg)
	if !ok || !info.Online || info.Deploy != "service" {
		return false
	}
	if wantVersion != "" && info.Version != "" && info.Version != wantVersion {
		return false
	}
	return true
}

// lastLine is the last line of s with text.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func loopbackClient() (*http.Client, func()) {
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return managerconf.CLIDial(ctx, network, addr)
	}}
	return &http.Client{Timeout: 5 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, transport.CloseIdleConnections
}

// SetFreshManagerMode applies a new install's assistant.mode rule through managerconf's ordered JSON object.
func SetFreshManagerMode(o *httpauth.JSONObject, service, force bool) error {
	return managerconf.SetFreshAssistantMode(o, service, force)
}
