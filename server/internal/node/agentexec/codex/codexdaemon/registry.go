package codexdaemon

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexcache"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	diagNone                 = ""
	codexDiagSocketGone      = "socket_gone"
	codexDiagEndpointInvalid = "endpoint_invalid"
	codexDiagUnreachable     = "unreachable"
	codexDiagHomeMismatch    = "home_mismatch"
	codexDiagHandshakeFailed = "handshake_failed"
)

type Registry struct {
	goals                   goalBook
	home, dir, bin, version string
	root                    string
	allowTempCodexHomes     bool
	scope                   TranscriptScope
	people                  Identity
	inputs                  Inputs
	media                   codexdesktop.Attachments
	delivery                Delivery
	prompts                 Questions
	approvals               ApprovalScreens
	updates                 SessionUpdates
	models                  ModelSelections
	history                 History
	desktop                 Desktop
	app                     *codexdesktop.Driver
	suggestions             Suggestions
	peer                    *rpc.Peer
	publisher               interface{ Notify(string, any) error }
	panes                   *panes.PaneBook
	state                   *record.Store
	exec                    *sessionexec.Directory
	settings                modelpool.CodexLedger
	joins                   JoinBook
	wireFactory             WireFactory
	logger                  *log.Logger
	table                   ProcessTable
	native                  *codexcache.NativeCache
	restart                 func(context.Context, string) error
	activity                ActivityFacts
	discovery               DiscoveryFacts
	homes                   HomeIndex
	hooks                   Hooks
	claims                  Claims

	mu              sync.Mutex
	index           *codexhome.HomeIndex
	assistantMisses *codexhome.AssistantMisses

	lastRows           map[string]proto.Session // immutable last observations, reused when their home is inaccessible
	lastPaneRows       map[string]proto.Session // enriched last live pane rows, reused during grace-period rollout refreshes
	listedHomes        map[string]int           // threads per home when a list last read it (codexhome.ListCoverage)
	listSeq, savedSeq  uint64
	config             proto.CodexConfig
	blockedDirs        []string        // from the hub: patterns of CODEX_HOME directories kept out (codexdirs.go)
	configuredHomes    map[string]bool // explicit hub, default, legacy, CODEX_HOME and configured-server homes
	autoHomes          map[string]bool // homes first added by live-process discovery, eligible for stale retirement
	foundHomes         []string        // non-default homes observed in live codex processes, including blocked ones
	liveHomeProcs      map[string]int  // canonical home → running codex process count from latest scan
	claudeIDs          map[string]bool
	writerScan         uint64
	writers            codexhome.WriterSnapshot
	liveRollouts       map[string]string // rollout id → what holds it open (codexHolder)
	liveEndpoints      map[string]string // rollout id → resolved shared endpoint when held by a --listen app-server
	liveCanQuit        map[string]bool   // rollout id → standalone CLI in a safe-quit terminal
	stdioHomes         map[string]bool   // canonical home → a stdio app-server currently runs there
	desktopHomes       map[string]bool   // canonical Codex home → desktop App process running
	remoteDiags        map[string]string // resolved endpoint → last connection failure kind
	byPane             map[string]string
	byPanePID          map[string]int
	byPanePIDStart     map[string]string
	threads            map[string]Source
	appThreadsGen      map[string]appdb.Cursor // home → last codexAppDB snapshot registered into threads
	rolloutSnaps       map[string]Rollouts     // home → last rolloutSnapshot registered into threads
	archiveWatch       *codexask.ArchiveWatch
	archivedQuestions  []proto.CodexSessionID
	archivedThrough    map[proto.CodexSessionID]time.Time
	desktopAsks        map[string]Source
	unknownDesktopAsks map[string]bool
	remotes            map[string]*Remote
	retryBook          *RetryBook           // server id -> attempts that did not connect (backoff.go)
	rejectLog          *RejectLog           // endpoint -> refused handshakes not yet logged (codex_windows_send.go)
	exits              *ExitBook            // pane-exited daemon threads awaiting background unsubscribe
	daemonRestarts     map[string]time.Time // canonical home -> last idle restart attempt, under mu
	reportMu           sync.Mutex           // serializes codex.inventory reports to hub
	// kept: answers of owners that Codex has not confirmed yet (codex_remote_asks_shim.go); a resident's outlast this Node.
	kept *codexask.KeptAnswers
	// handed: the hub handed this connection the inventory it keeps for the computer (node.configure's codex, every
	// connection: devices.connected). Until then the registry is a new Node's, without the threads the user joined, the
	// homes and the app-servers the hub kept, and the hub would store it over what it kept: reports wait for it
	// (rememberCodex), and held says one did.
	handed, held  bool
	kick          chan struct{}
	reconnect     chan struct{} // idle daemon recovery wakes the connection loop, independent of publication
	lastHomePrune time.Time
	// prunedHomes retains retired non-legacy homes so stop checks can still verify
	// read-only disk rollout absence, writer locks, and runtime raw thread mappings.
	prunedHomes     map[string]time.Time
	onExternalHomes func([]string)
	// claimed: server id -> the runtime that claims the instance, which the node keeps no connection to
	// (codex_instance_claims.go); kept per Node, so a new hub connection logs each claim once more. attach serializes
	// checking the claims with attaching, so an instance a runtime claims meanwhile is not dialled after the claim
	// took it.
	claimed map[string]string
	attach  sync.Mutex
}

// Source is an immutable observation of a thread and its rollout in one Codex home.
type Source struct{ home, thread, path string }

func NewSource(home, thread, path string) Source { return Source{home, thread, path} }
func (s Source) Home() string                    { return s.home }
func (s Source) Thread() string                  { return s.thread }
func (s Source) Path() string                    { return s.path }
func (s Source) WithPath(path string) Source     { s.path = path; return s }

func NewRegistry() *Registry {
	return &Registry{
		assistantMisses: codexhome.NewAssistantMisses(),
		index:           codexhome.NewHomeIndex(0, 0, 0),
		threads:         map[string]Source{},
		configuredHomes: map[string]bool{},
		autoHomes:       map[string]bool{},
		remoteDiags:     map[string]string{},
		remotes:         map[string]*Remote{},
		retryBook:       NewRetryBook(),
		rejectLog:       NewRejectLog(),
		exits:           NewExitBook(),
		kept:            &codexask.KeptAnswers{},
		archiveWatch:    &codexask.ArchiveWatch{},
		kick:            make(chan struct{}, 1),
		reconnect:       make(chan struct{}, 1),
	}
}

func (r *Registry) setRemoteDiag(endpoint string, diag string) {
	if r == nil || endpoint == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.remoteDiags == nil {
		r.remoteDiags = map[string]string{}
	}
	codexhome.SetDiag(r.remoteDiags, endpoint, diag, diagNone)
}

// codexSharedReadOnlyReason explains why a rollout held by a shared --listen app-server could not be joined live.
func (n *Registry) SharedReadOnlyReason(home, endpoint string) string {
	if endpoint == codexhome.ControlEndpoint(home) && SocketGone(home, nil) != nil {
		return i18n.T(i18n.Default, "codex-history.shared_socket_gone")
	}
	diag := diagNone
	var matched *Remote
	if n != nil {
		n.mu.Lock()
		diag = n.remoteDiags[endpoint]
		for _, c := range n.remotes {
			if c.spec.Endpoint == endpoint {
				matched = c
				break
			}
		}
		n.mu.Unlock()
	}
	ready := false
	if matched != nil {
		matched.mu.Lock()
		ready = matched.ready
		matched.mu.Unlock()
	}
	switch diag {
	case codexDiagSocketGone:
		return i18n.T(i18n.Default, "codex-history.shared_socket_gone")
	case codexDiagHomeMismatch:
		return i18n.T(i18n.Default, "codex-history.shared_home_mismatch")
	case codexDiagEndpointInvalid:
		return i18n.T(i18n.Default, "codex-history.shared_endpoint_invalid")
	case codexDiagUnreachable, codexDiagHandshakeFailed:
		return i18n.T(i18n.Default, "codex-history.shared_unreachable")
	}
	if ready {
		return i18n.T(i18n.Default, "codex-history.shared_not_loaded")
	}
	if _, _, err := ValidateEndpoint(endpoint); err != nil {
		return i18n.T(i18n.Default, "codex-history.shared_endpoint_invalid")
	}
	return i18n.T(i18n.Default, "codex-history.shared_unreachable")
}

// noteRejected records that a handshake to endpoint was refused with status at at, and returns the lines to log:
// the first refusal of an (endpoint, status) at once; then one line on the first refusal at least
// RejectEvery after the previous line; on a status change, a flush of the old status's pending count
// (with its own last_at) and the new status's first line. Callers hold r.mu.
func (r *Registry) noteRejected(endpoint string, status int, at time.Time) []string {
	return r.rejectLog.NoteRejected(endpoint, status, at)
}

// noteReached forgets endpoint's refusals: its handshake went through. Callers hold r.mu.
func (r *Registry) noteReached(endpoint string) {
	r.rejectLog.NoteReached(endpoint)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (r *Registry) Connect(peer *rpc.Peer, state *record.Store, exec *sessionexec.Directory) {
	r.peer, r.state, r.exec = peer, state, exec
	if peer != nil {
		r.publisher = peer
	}
}
func (r *Registry) BindResident(kept *codexask.KeptAnswers, archives *codexask.ArchiveWatch) {
	r.kept, r.archiveWatch = kept, archives
}
func (r *Registry) ObserveExternalHomes(fn func([]string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.onExternalHomes = fn
	r.mu.Unlock()
}
func (r *Registry) KnownExternalHomes() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	legacy := r.config.LegacyHome
	seen := map[string]bool{}
	var out []string
	for _, h := range r.config.Homes {
		if h != "" && h != legacy && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	for h := range r.prunedHomes {
		if h != "" && h != legacy && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}
func (r *Registry) noteExternalHomes(homes []string) {
	if r == nil || len(homes) == 0 {
		return
	}
	r.mu.Lock()
	legacy, cb := r.config.LegacyHome, r.onExternalHomes
	r.mu.Unlock()
	if cb == nil {
		return
	}
	var ext []string
	for _, h := range homes {
		if h != "" && h != legacy {
			ext = append(ext, h)
		}
	}
	if len(ext) > 0 {
		cb(ext)
	}
}
func (r *Registry) Archives() *codexask.ArchiveWatch { return r.archiveWatch }
func (r *Registry) Exits() *ExitBook                 { return r.exits }
func (r *Registry) Index() *codexhome.HomeIndex      { return r.index }

func (r *Registry) Sources() map[string]Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.threads)
}
func (r *Registry) Remotes() []*Remote {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Collect(maps.Values(r.remotes))
}
func (r *Registry) LegacyHome() string { r.mu.Lock(); defer r.mu.Unlock(); return r.config.LegacyHome }
func (r *Registry) LiveRollout(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.liveRollouts[id]
}
func (r *Registry) joinNote(id string) string { return r.joins.Note(id) }

func (n *Registry) logf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}

func (r *Registry) Local(home, dir, bin, version, root string, logger *log.Logger) {
	r.home, r.dir, r.bin, r.version, r.root, r.logger = home, dir, bin, version, root, logger
}
func (r *Registry) Discovery(table ProcessTable, discovery DiscoveryFacts, activity ActivityFacts, homes HomeIndex, hooks Hooks, claims Claims, index *codexhome.HomeIndex) {
	r.index = index
	r.table, r.discovery, r.activity, r.homes, r.hooks, r.claims = table, discovery, activity, homes, hooks, claims
}
func (r *Registry) Sessions(people Identity, panes *panes.PaneBook, settings modelpool.CodexLedger, native *codexcache.NativeCache) {
	r.people, r.panes, r.settings, r.native = people, panes, settings, native
}
func (r *Registry) Messages(inputs Inputs, media codexdesktop.Attachments, prompts Questions, approvals ApprovalScreens, delivery Delivery) {
	r.inputs, r.media, r.prompts, r.approvals, r.delivery = inputs, media, prompts, approvals, delivery
}
func (r *Registry) Transcripts(scope TranscriptScope, history History, updates SessionUpdates, suggestions Suggestions) {
	r.scope, r.history, r.updates, r.suggestions = scope, history, updates, suggestions
}
func (r *Registry) Execution(wire WireFactory, app *codexdesktop.Driver, desktop Desktop, models ModelSelections) {
	r.wireFactory, r.app, r.desktop, r.models = wire, app, desktop, models
}

// AllowTemporaryHomes sets the local discovery policy before workers start.
func (r *Registry) AllowTemporaryHomes(allow bool) { r.allowTempCodexHomes = allow }
