package hub

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/hub/setupservice"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The service step (docs/assistant/onboarding.md 4.1 step 3) lives in hub/setupservice: the
// systemd user units and launchd agent, their rendering and compatibility rewrites, binary stamps and lifecycle
// orchestration. This file keeps the setupEnv port and the thin lowercase seams the rest of the root package and
// its tests call.

// setupServiceEnv binds setupEnv to setupservice's narrow service-install port. cfg is the hub.json config the
// hub-answers check reads; entry points that never call it pass nil.
func (e *setupEnv) setupServiceEnv(cfg *Config) setupservice.SetupServiceEnv {
	env := setupservice.SetupServiceEnv{
		Home: e.home, Root: e.root, GOOS: e.goos, UID: e.uid, User: e.user, Lang: e.l,
		NoService: e.o.noService, Yes: e.o.yes,

		Run: e.run, RunTTY: e.runTTY, LookPath: e.lookPath, Ask: e.ask,
		PortFree: e.portFree, Exe: e.exe, Getenv: e.getenv, InspectPID: e.inspectPID,

		RestartHub: e.restartHub, RestartWhy: e.restartWhy,
		SetHubRestart: func(fn func(context.Context) error) {
			e.hubRestart = fn
			if e.manager != nil {
				e.manager.HubRestart = fn
			}
		},

		UserSystemd: func(ctx context.Context) bool { return e.setupManager().UserSystemd(ctx) }, HubJSON: e.hubJSON,
		Report: e.report, ErrText: e.errText, Fail: e.fail,
		WriteFailed: e.writeFailed, Sep: e.sep,
	}
	if cfg != nil {
		env.HubAnswers = func(ctx context.Context) bool { return e.hubAnswers(ctx, cfg) }
	}
	return env
}

// setupServiceConfig carries the hub.json fields the service step reads.
func setupServiceConfig(cfg *Config) setupservice.SetupServiceConfig {
	return setupservice.SetupServiceConfig{
		Listen:           cfg.Listen,
		TLSListen:        cfg.Public.TLSListen,
		AssistantBuiltin: cfg.Assistant.StartsBuiltin(),
	}
}

func (e *setupEnv) service(ctx context.Context, cfg *setupConfig) error {
	return setupservice.RunSetupService(ctx, e.setupServiceEnv(cfg.Config), setupServiceConfig(cfg.Config))
}

func (e *setupEnv) splitHub(ctx context.Context) (prog, note string) {
	return setupservice.SplitHub(e.setupServiceEnv(nil), ctx)
}

func (e *setupEnv) programVersion(ctx context.Context, path string) (string, error) {
	return setupservice.ProgramVersion(e.setupServiceEnv(nil), ctx, path)
}

func (e *setupEnv) unitProgram(name string) string {
	return setupservice.UnitProgram(e.setupServiceEnv(nil), name)
}

func (e *setupEnv) runningProgram(ctx context.Context) string {
	return setupservice.RunningProgram(e.setupServiceEnv(nil), ctx)
}

func (e *setupEnv) systemctl(ctx context.Context, args ...string) error {
	return setupservice.Systemctl(e.setupServiceEnv(nil), ctx, args...)
}

func (e *setupEnv) systemdService(ctx context.Context, cfg *Config, bin string) error {
	return setupservice.SystemdService(ctx, e.setupServiceEnv(cfg), setupServiceConfig(cfg), bin)
}

func (e *setupEnv) launchdService(ctx context.Context, cfg *Config, bin string) error {
	return setupservice.LaunchdService(ctx, e.setupServiceEnv(cfg), setupServiceConfig(cfg), bin)
}

func (e *setupEnv) hubBinary() (string, error) {
	return setupservice.HubBinary(e.setupServiceEnv(nil))
}

func (e *setupEnv) unitDir() string {
	return setupservice.UnitDir(e.setupServiceEnv(nil))
}

func (e *setupEnv) plistPath() string {
	return setupservice.PlistPath(e.setupServiceEnv(nil))
}

func (e *setupEnv) otherHubAgent(bin string) string {
	return setupservice.OtherHubAgent(e.setupServiceEnv(nil), bin)
}

func (e *setupEnv) kickstart(ctx context.Context, target string) error {
	return setupservice.Kickstart(e.setupServiceEnv(nil), ctx, target)
}

type compatibleHubUnits = setupservice.CompatibleHubUnits

func (e *setupEnv) compatibleHubUnits() (compatibleHubUnits, error) {
	return setupservice.DetectCompatibleHubUnits(e.setupServiceEnv(nil))
}

func copyFile(from, to string, mode os.FileMode) error {
	return setupservice.CopyFile(from, to, mode)
}

func binaryChanged(bin string) (sum string, changed bool) {
	return setupservice.BinaryChanged(bin)
}

func noteBinary(bin, sum string) {
	setupservice.NoteBinary(bin, sum)
}

func macStaysNote(l i18n.Lang) string { return setupservice.MacStaysNote(l) }

func macSwitchNote(l i18n.Lang, to string) string {
	return setupservice.MacSwitchNote(l, to)
}

func hubServiceUnit(root string, split, socket, splitOff bool) string {
	return setupservice.HubServiceUnit(root, split, socket, splitOff)
}

func hubPlist(home, root, bin, split string, splitOff bool) string {
	return setupservice.HubPlist(home, root, bin, split, splitOff)
}

// compatDropin is the drop-in name hub-systemd.sh writes; setup_split_test.go names it.
const compatDropin = setupservice.CompatDropin

// resolvedPath is the shared symlink-resolving path rule (hub/updateprogram).
func resolvedPath(p string) string { return updateprogram.ResolvePath(p) }

// plistJob/launchdJob are the shared launchd property-list shape and parser (hub/updateprogram); the root setup
// and local-node adapters read its fields through the accessors.
type plistJob = updateprogram.PlistJob

func launchdJob(b []byte) (plistJob, bool) { return updateprogram.ParseLaunchdJob(b) }

// setupManager binds one setupEnv and setup run to setupservice.Manager. The switch/rollback state lives in that
// instance; config() discards it at the start of each run and setup() uses the same value for the manager step.
func (e *setupEnv) setupManager() *setupservice.Manager {
	if e.manager == nil {
		e.manager = e.newSetupManager()
	}
	return e.manager
}

func (e *setupEnv) newSetupManager() *setupservice.Manager {
	return setupservice.NewManager(setupservice.ManagerDeps{
		SetupServiceEnv: e.setupServiceEnv(nil),
		IsContainer:     e.isInsideContainer,
		Sleep:           e.sleep,
		Wait:            e.managerWait,
		Code: func(ctx context.Context) (string, error) {
			if e.builtinCode != nil {
				return e.builtinCode(ctx, e.managerConfig)
			}
			code, _, err := builtinCode(ctx, e.managerConfig)
			return code, err
		},
		VoidCode: func(ctx context.Context, code string) error {
			if e.voidCode != nil {
				return e.voidCode(ctx, e.managerConfig, code)
			}
			return voidBuiltinCode(ctx, e.managerConfig, code)
		},
	})
}

func setupManagerConfig(cfg *Config) setupservice.ManagerConfig {
	return setupservice.ManagerConfig{
		Listen: cfg.Listen, Token: cfg.Token,
		AssistantExternal: cfg.Assistant.External, AssistantMode: cfg.Assistant.Mode,
	}
}

func (e *setupEnv) builtinManager(ctx context.Context, cfg *setupConfig) error {
	e.managerConfig = cfg.Config
	manager := e.setupManager()
	manager.HubRestart = e.hubRestart
	manager.Wait, manager.Sleep = e.managerWait, e.sleep
	return manager.RunBuiltinManager(ctx, setupManagerConfig(cfg.Config))
}
