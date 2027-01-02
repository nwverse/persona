package runtimehost

import (
	"context"
	"log"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host serves runtime connections and owns their registrations; a resident starts it once and attaches each manager session, and runtimes can register without a manager.
type Host struct {
	// Only the standalone node owned by a local slot can transfer a companion.
	slotRelease func() bool

	reg         *runtimeowner.Directory
	nodeLineage func() []int
	dataDir     string
	path        string
	version     string
	logger      *log.Logger
	// pipe is the named pipe runtimes the node starts dial on Windows (runtimepipe_windows.go); "" elsewhere, or
	// when it could not be made. Set before any runtime starts, then fixed.
	pipe          string
	pipePublished bool
	handoverPipe  string // consumed once when the Windows listener starts

	mu                   sync.Mutex
	hub                  sessionexec.ConnectionRef[*Hub]
	hubSeq               uint64                          // monotonic attach/detach transition counter
	hubEpoch             uint64                          // monotonic hub-connection epoch incremented on every attach
	keepSeq              uint64                          // monotonic keep_sessions update counter
	keepSessions         []string                        // latest sorted kept session IDs from node.configure keep_sessions
	releaseGates         func([]string)                  // survives gaps between hub connections
	leaseDisconnectGrace time.Duration                   // zero: runtimeLeaseDisconnectGrace (shortened in tests)
	pendingReleases      map[string]*pendingLeaseRelease // runtime id -> deferred disconnect release while same instance may reconnect
	closed               bool                            // host stopped; no new deferred timers are armed
	hubGate              runtimereg.HubGate              // when the hub went away, for mcp.call to wait out a switch

	// The daemons it dials (daemons.go), by id: their ids are reserved against runtimes on the socket.
	dmu        sync.Mutex
	daemons    map[string]*daemonRun
	daemonsSum [32]byte      // daemons.json as last applied
	dtimes     daemonTimings // zero: defaultDaemonTimings (tests make them quick)

	// Companion and engine bridges run for the lifetime of the local services.
	ctx         context.Context
	socketCheck chan<- struct{}
	// bridges owns the registration and shutdown order for every driver.
	bridges      bridgehub.Registry
	programs     Programs
	reports      Reports
	companions   *companions.Set
	runners      companions.Runners
	remoteBridge *remotedriver.Bridge // W7-2c dynamic relay drivers; nil until SetDriverRegistry
	// orcaBots is what the Orca bridge last learned of the computer's bots for the session list (orcabots.go); nil
	// while it runs no bridge or knows of no bot with a listed Home Chat.
	orcaBots atomic.Pointer[orcahost.BotHomes]
	// orcaChats are the Orca chats the bridge lists, Orca session id → Persona session id, for the workers they dispatch
	// (orcaworkers.go); nil while it runs no bridge.
	orcaChats      atomic.Pointer[map[string]string]
	autoCompanions bool
	bgWG           sync.WaitGroup
	closeWait      time.Duration // zero: runtimePipeCloseTimeout (shortened in tests)
}

func (rh *Host) WaitDone() {
	if rh != nil {
		rh.bgWG.Wait()
	}
}

// Config fixes process-lifetime dependencies before any listener is opened.
type Config struct {
	tabsPoll        time.Duration
	daemon          daemonTimings
	leaseGrace      time.Duration
	monitor         *light.PaseoMonitor
	data            string
	logger          *log.Logger
	directory       *runtimeowner.Directory
	nodeLineage     func() []int
	programs        Programs
	reports         Reports
	companionConfig companions.Config
	env             companions.ProcessEnv
	runners         companions.Runners
	hosting         companions.Hosting
	settings        companions.AgySettings
}

func NewConfig(data string, logger *log.Logger, directory *runtimeowner.Directory, reports Reports, programs Programs, nodeLineage func() []int) Config {
	return Config{monitor: new(light.PaseoMonitor), data: data, logger: logger, directory: directory, reports: reports, programs: programs, nodeLineage: nodeLineage}
}

func (cfg Config) WithCompanions(c companions.Config, env companions.ProcessEnv, runners companions.Runners, hosting companions.Hosting, settings companions.AgySettings) Config {
	cfg.companionConfig, cfg.env, cfg.runners, cfg.hosting, cfg.settings = c, env, runners, hosting, settings
	return cfg
}

// New assembles one host for the entire lifetime of the resident process.
func New(version, path string, cfg Config) *Host {
	rh := &Host{
		version: version, path: path, dataDir: cfg.data, logger: cfg.logger,
		reg: cfg.directory, nodeLineage: cfg.nodeLineage, programs: cfg.programs, reports: cfg.reports, runners: cfg.runners,
		dtimes: cfg.daemon, leaseDisconnectGrace: cfg.leaseGrace,
	}

	rh.bridges.MustRegister(bridgehub.NewEntry(bridgehub.LocalKey(cursor.ECursorACPRuntimeID), cursor.ECursorACPRuntimeID, &cursorACPBridgeState{}, rh.setCursorACPBridge, rh.stopCursorACPBridge))
	rh.companions = companions.Register(&rh.bridges, rh.reg, cfg.companionConfig, rh, cfg.env, cfg.hosting, cfg.settings)
	for _, entry := range []bridgehub.Entry{
		bridgehub.NewEntry(bridgehub.LocalKey(proto.EnginePaseo), proto.EnginePaseo, &paseoBridge{mon: cfg.monitor}, rh.setPaseoBridge, rh.stopPaseoBridge),
		bridgehub.NewEntry(bridgehub.LocalKey(proto.EngineOrca), proto.EngineOrca, &orcaBridgeState{tabsPoll: cfg.tabsPoll}, rh.setOrcaBridge, rh.stopOrcaBridge),
		bridgehub.NewEntry(bridgehub.LocalKey(proto.EngineCindy), proto.EngineCindy, &cindyBridgeState{}, rh.setCindyBridge, rh.stopCindyBridge),
		bridgehub.NewEntry(bridgehub.LocalKey(proto.EngineT3Code), proto.EngineT3Code, &t3codeBridgeState{}, rh.setT3CodeBridge, rh.stopT3CodeBridge),
	} {
		rh.bridges.MustRegister(entry)
	}
	return rh
}

func (rh *Host) Directory() *runtimeowner.Directory { return rh.reg }
func (rh *Host) Path() string                       { return rh.path }
func (rh *Host) DataDir() string                    { return rh.dataDir }
func (rh *Host) Logger() *log.Logger                { return rh.logger }

func (rh *Host) ConfigureLocal(auto bool, release func() bool) {
	rh.autoCompanions = auto
	rh.slotRelease = release
}
func (rh *Host) AutoCompanions() bool { return rh.autoCompanions }
func (rh *Host) EnableBridge(name string, on bool) {
	rh.bridges.MustResolve(bridgehub.LocalKey(name)).Enable(on)
}
func (rh *Host) ConfigureEngines(enabled func(string) bool) {
	rh.bridges.Range(func(e *bridgehub.Entry) bool {
		if _, engine := e.State().(supervisedEngine); engine {
			e.Enable(enabled(e.Driver()))
		}
		return true
	})
}
func (rh *Host) DaemonCount() int {
	rh.dmu.Lock()
	defer rh.dmu.Unlock()
	return len(rh.daemons)
}

// RequestSocketCheck queues an early health check with the endpoint owner.
func (rh *Host) RequestSocketCheck() {
	select {
	case rh.socketCheck <- struct{}{}:
	default:
	}
}

// EnableAutoCompanions enables built-in companions when local services start.
func (rh *Host) EnableAutoCompanions() {
	rh.autoCompanions = true
}

func (rh *Host) Start(ctx context.Context, socketCheck chan<- struct{}) {
	rh.ctx, rh.socketCheck = ctx, socketCheck
	rh.listenPipe(ctx)
	rh.startDaemons(ctx)
}

// Listen tracks the socket owner's accept loop and every stream it starts.
// The owner stops accepting before the host tears down its bridges.
func (rh *Host) Listen(listen func(func(net.Conn))) <-chan struct{} {
	done := make(chan struct{})
	rh.bgWG.Go(func() {
		defer close(done)
		listen(func(c net.Conn) { rh.Accept(rh.ctx, c) })
	})
	return done
}

func (rh *Host) StartAutoCompanions() {
	if !rh.autoCompanions {
		return
	}
	// Record any agy runner expected from a hot upgrade before accepting its hello.
	rh.companions.StartAuto()
	rh.bridges.MustResolve(bridgehub.LocalKey(cursor.ECursorACPRuntimeID)).Enable(true)
}

func (rh *Host) Stop() {
	rh.cancelPendingLeaseReleases()
	rh.stopBridges()
}

// stopBridges stops every companion and engine bridge supervised by rh and waits for each loop to exit.
func (rh *Host) stopBridges() {
	rh.bridges.Range(func(e *bridgehub.Entry) bool {
		e.Stop("runtime host shutting down")
		return true
	})
}

// DialPath is where a runtime the node starts connects: the named pipe on Windows, whose Node.js cannot reach a Unix
// socket (runtimepipe_windows.go), else the socket.
func (rh *Host) DialPath() string {
	if rh.pipe != "" {
		return rh.pipe
	}
	return rh.path
}

func (rh *Host) usesPipeDiscovery() bool {
	return rh != nil && rh.pipe != "" && rh.pipePublished && rh.dataDir != "" && localpath.SameDir(filepath.Dir(rh.path), rh.dataDir)
}

// SetDriverRegistry shares the process capability registry with relay drivers.
func (rh *Host) SetDriverRegistry(r *agentexec.Registry) {
	rh.remoteBridge = remotedriver.NewBridge(r)
}

func (rh *Host) mcpConfig() string {
	return filepath.Join(rh.dataDir, "mcp.json")
}

func (cfg Config) WithPaseoMonitor(m *light.PaseoMonitor) Config { cfg.monitor = m; return cfg }

// WithDaemonTiming sets the file refresh interval and connection retry and ping budgets.
func (cfg Config) WithDaemonTiming(reload, minBackoff, maxBackoff, ping, pingWait time.Duration) Config {
	cfg.daemon = daemonTimings{reload: reload, backoffMin: minBackoff, backoffMax: maxBackoff, ping: ping, pingWait: pingWait}
	return cfg
}
func (cfg Config) WithLeaseGrace(grace time.Duration) Config { cfg.leaseGrace = grace; return cfg }

func (cfg Config) WithOrcaTabsPoll(period time.Duration) Config { cfg.tabsPoll = period; return cfg }
