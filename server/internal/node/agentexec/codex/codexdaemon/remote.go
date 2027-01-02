package codexdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexcache"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
)

type remotePlan struct {
	item, turn, text string
	phoneTurn        bool
	exitEpoch        uint64
	cancel           context.CancelFunc
}

func (p *remotePlan) stop() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

type codexPlanDecisionKey struct{}

type codexPlanDecision struct {
	owner     *Remote
	plan      *remotePlan
	afterMode string
}

type Thread struct {
	queueEpoch                                                    *byte
	queueClosed                                                   bool
	id, publicID, title, cwd, path, status, turn, parent, partial string
	liveItemID, liveTurnID, liveKind, livePhase                   string
	liveStreaming                                                 bool
	startedTools                                                  map[string]bool
	priorTools                                                    map[string]bool
	completedLiveItems                                            map[string]bool
	// ended is the last turn turn/completed ended: a snapshot read before it (join, activeTurn, the metadata read)
	// does not bring it back, and its completion arriving again is not another end (#5598).
	ended string
	// model and effort are what the app-server says the thread is configured with (codex_effort.go); "" unknown / unset.
	model, effort       string
	permissions         codex.ThreadPermissions
	serviceTier         string
	serviceTierRevision uint64
	// failure / failureKind: the latest turn failed, as turn/completed said it (status failed, its error, #2185);
	// cleared when a turn starts. Session.TurnError / TurnErrorKind, before the rollout has it.
	failure, failureKind string
	interrupted          bool
	// personaTurn / startingPersonaTurn / externalTurn distinguish turns Persona started (turn/start) from turns
	// started outside Persona (e.g. a desktop app or direct terminal client on the same app-server, #12604).
	personaTurn         string
	startingPersonaTurn bool
	externalTurn        bool
	joined              bool
	archivedAt          time.Time
	archived            bool // app-server notified thread/archived; cleared on thread/unarchived or new turn
	// provisional marks an in-flight coldResume pre-registration: incoming requests and notifications for the thread
	// are accepted, while codexOwner does not advertise ownership until thread/resume succeeds.
	provisional bool
	// ready is closed when an in-flight provisional coldResume finishes (success or rollback), so early approval
	// responses wait for ownership confirmation before forwarding their reply.
	ready chan struct{}
	// pinnedSeq is the refreshSeq when coldResume registered or completed this thread; refreshes started with an
	// older snapshot sequence must preserve it instead of dropping it as unloaded.
	pinnedSeq uint64
	buffer    *strings.Builder
	lastDelta time.Time
	created   time.Time // local thread/start completed while a loaded-list snapshot was in flight
	revision  uint64
	files     map[string][]string
	plan      *remotePlan
	checklist Checklist
}

type remoteAsk struct {
	cancel              context.CancelFunc
	thread, interaction string
	phoneTurn           bool
	exitEpoch           uint64
}

type Remote struct {
	queues                codexcache.WireCache[*Remote]
	pool                  *Registry
	spec                  proto.CodexServer
	generation            string
	wire                  Wire
	turns                 TurnDriver // sends to this connection's threads and stops their turns; set with the connection
	socket                *websocket.Conn
	ctx                   context.Context
	cancel                context.CancelFunc
	done                  chan struct{}
	once                  sync.Once
	delivery              sync.Mutex
	mu                    sync.Mutex
	threads               map[string]Thread
	asks                  map[string]*remoteAsk
	joins                 keyqueue.Queue
	settings              keyqueue.Queue
	unmanaged             bool
	settingsUnsupported   bool
	sampleUnsupported     bool // app-server returned method_not_found / unsupported for thread/sample (#49310)
	finished              map[string]bool
	ready                 bool
	userAgent, platformOs json.RawMessage
	// models: the efforts each model takes, from model/list (codex_effort.go); nil until read.
	models map[string]agentexec.CodexModelEfforts
	// slow: loaded threads whose last thread/read timed out; read again only after codexRetryWait (backoff.go).
	slow map[string]codexSlowRetry
	// seen: what the refreshes learned about each loaded thread, listed or not; an id is forgotten once it is no
	// longer loaded, so this follows the loaded list.
	seen map[string]codexSeen
	// readWait, refreshWait: one thread/read's timeout and a whole refresh's; 0 is codexReadWait, codexRefreshWait.
	readWait, refreshWait time.Duration
	// refreshSeq orders refresh snapshots against coldResume updates so a refresh started before thread/resume
	// never drops a newly cold-activated thread.
	refreshSeq uint64
	// A loaded-list snapshot can outlive the startup that created its thread.
	// Keep discarded starts out of the registry until the server drops them.
	discardedStarts map[string]time.Time
	// Shared paginated thread/loaded/list cache, release state, and bounded worker pools (#13578).
	loadedCache LoadedCache
	release     RemoteReleaseState
	joinPool    WorkerPool
	releasePool WorkerPool
	refreshWG   sync.WaitGroup
}

// codexSeen is what refreshes keep about a loaded thread besides its listing (#12517).
type codexSeen struct {
	// ephemeral: its read said ephemeral, one of the app-server's own background jobs (a title, a sub-Agent helper).
	// A thread is ephemeral or not from its creation, so it is not read again while it stays loaded.
	ephemeral bool
	// read: when a refresh last had its thread/read end on its own, answered, failed or timed out (readOrder).
	read time.Time
	// cut: when a refresh last sent its thread/read and ran out of its own time before the read ended. That is not a
	// read: counted as one, the same threads would be cut on every refresh that falls short the same way (readOrder).
	cut time.Time
}

// A refresh reads the loaded threads a few at a time, each read with its own timeout inside the refresh's: one slow
// thread neither uses up the others' time nor fails them with it.
const (
	codexRefreshWait = 20 * time.Second
	codexReadWait    = 5 * time.Second
	codexReadWorkers = 4
)

func (n *Registry) ensureRemote(ctx context.Context, spec proto.CodexServer) {
	r := n
	r.mu.Lock()
	old := r.remotes[spec.ID]
	if old != nil && old.spec == spec {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	now, print := time.Now(), EndpointPrint(spec.Endpoint) // a few lstats, outside the lock
	r.mu.Lock()
	old = r.remotes[spec.ID]
	if old != nil && old.spec == spec || old == nil && !r.retryBook.Due(spec.ID, spec, now, print) { // backoff.go
		r.mu.Unlock()
		return
	}
	// The hub may have replaced this discovery since the attach snapshot.
	if codexhome.DiscoveredControlServer(spec) && !slices.Contains(r.config.Servers, spec) {
		r.mu.Unlock()
		return
	}
	r.retryBook.Begin(spec.ID, spec, now, print)
	cctx, cancel := context.WithCancel(ctx)
	c := &Remote{pool: n, spec: spec, generation: newUUID(), ctx: cctx, cancel: cancel, done: make(chan struct{}), threads: map[string]Thread{}, asks: map[string]*remoteAsk{}, finished: map[string]bool{}}
	c.turns = NewTurnDriver(c)
	if old != nil {
		old.queues.Retire()
	}
	r.remotes[spec.ID] = c
	r.mu.Unlock()
	if old != nil {
		old.close()
	}
	go c.run()
}

func (c *Remote) run() {
	reached := false // the handshake went through: the endpoint's backoff ends (backoff.go)
	defer func() {
		c.close()
		c.pool.mu.Lock()
		if c.pool.remotes[c.spec.ID] == c {
			delete(c.pool.remotes, c.spec.ID)
			c.pool.retryBook.End(c.spec.ID, c.spec, reached)
		}
		c.pool.mu.Unlock()
	}()
	target, client, err := ValidateEndpoint(c.spec.Endpoint)
	if err != nil {
		diag := codexDiagEndpointInvalid
		if ControlSocketGone(c.spec.Endpoint, c.spec.Home) {
			diag = codexDiagSocketGone
		}
		c.pool.setRemoteDiag(c.spec.Endpoint, diag)
		return
	}
	socket, status, returned, err := Dial(c.ctx, target, client)
	if err != nil {
		if status != 0 {
			c.pool.mu.Lock()
			lines := c.pool.noteRejected(c.spec.Endpoint, status, returned)
			c.pool.mu.Unlock()
			for _, l := range lines {
				fmt.Fprintf(os.Stderr, "node: %s\n", l)
			}
		}
		diag := codexDiagUnreachable
		if ControlSocketGone(c.spec.Endpoint, c.spec.Home) {
			diag = codexDiagSocketGone
		}
		c.pool.setRemoteDiag(c.spec.Endpoint, diag)
		return
	}
	socket.SetReadLimit(64 << 20)
	c.mu.Lock()
	c.socket = socket // before any other wait, so a concurrent close() closes it
	c.mu.Unlock()
	c.pool.mu.Lock()
	c.pool.noteReached(c.spec.Endpoint) // the handshake was accepted: later refusals start a new count
	c.pool.mu.Unlock()
	wire := c.pool.wireFactory.Open(c.done, func(b []byte) error {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		return socket.Write(ctx, websocket.MessageText, b)
	}, c.message)
	c.mu.Lock()
	c.wire = wire
	c.mu.Unlock()
	go func() {
		for {
			_, b, err := socket.Read(c.ctx)
			if err != nil {
				c.close()
				return
			}
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) == nil {
				wire.Receive(m)
			}
		}
	}()
	userAgent, platformOs, homeMismatch, err := Handshake(c.ctx, wire.Call, wire.Send, c.pool.version, c.spec.Home, c.pool.home, canonicalCodexHome)
	if err != nil {
		c.pool.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	if homeMismatch {
		c.pool.setRemoteDiag(c.spec.Endpoint, codexDiagHomeMismatch)
		return
	}
	if err = c.refresh(); err != nil {
		c.pool.setRemoteDiag(c.spec.Endpoint, codexDiagHandshakeFailed)
		return
	}
	c.mu.Lock()
	c.userAgent, c.platformOs = userAgent, platformOs
	c.ready = true
	c.mu.Unlock()
	c.pool.setRemoteDiag(c.spec.Endpoint, diagNone)
	reached = true
	c.pool.Notify()
	c.pool.releaseCodexThreads(c.ctx)
	go c.loadModels()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if rejoin := RejoinIDs(c.pool.Inventory().Joined, c.spec.ID, c.pool.exits.IsExited); len(rejoin) > 0 {
			c.enqueueBackgroundJoins(rejoin)
		}
		select {
		case <-c.ctx.Done():
			return
		case <-tick.C:
			if c.refresh() != nil {
				return
			}
			c.pool.releaseCodexThreads(c.ctx)
		}
	}
}

func (c *Remote) close() {
	c.once.Do(func() {
		c.delivery.Lock()
		defer c.delivery.Unlock()
		c.cancel()
		c.mu.Lock()
		c.queues.Retire()
		c.ready = false
		c.release.ClearLoaded()
		socket := c.socket
		wire := c.wire
		for _, a := range c.asks {
			a.cancel()
		}
		ids := make([]string, 0, len(c.threads))
		for _, t := range c.threads {
			ids = append(ids, t.publicID)
		}
		c.mu.Unlock()
		c.pool.approvals.Forget(c, "")
		if wire != nil {
			wire.Lost()
		}
		close(c.done)
		if socket != nil {
			socket.CloseNow()
		}
		for _, id := range ids {
			c.pool.updates.Delta(id, "", "")
		}
		c.pool.Notify()
	})
}

func (c *Remote) loaded(ctx context.Context) ([]string, error) {
	ids, err := ListLoadedThreads(ctx, c.wire.Call)
	if err != nil {
		return nil, err
	}
	c.loadedCache.Note(ids, time.Now())
	return ids, nil
}

// Wire is one framed connection. Lifecycle and thread decisions stay with Remote.
type Wire interface {
	GoalWire
	SampleWire
	Send(any) error
	Receive(agentexec.CodexMessage)
	Reply(json.RawMessage, any) error
	Lost()
}

type WireFactory interface {
	Rejection(error) (string, bool)
	Open(<-chan struct{}, func([]byte) error, func(agentexec.CodexMessage)) Wire
}

// Spec and Generation identify this connection even after its replacement.
func (c *Remote) Spec() proto.CodexServer { return c.spec }
func (c *Remote) Generation() string      { return c.generation }
func (c *Remote) Connected() bool         { c.mu.Lock(); defer c.mu.Unlock(); return c.wire != nil }
func (c *Remote) QueueSnapshot(thread string) ([]string, []string, string, error) {
	texts, ids, revision, _, err := c.pool.delivery.WireQueue(c.ctx, "", thread, c.wire.Call)
	return texts, ids, revision, err
}
func (c *Remote) InterruptThread(ctx context.Context, thread string) error {
	_, err := c.turns.Interrupt(ctx, agentexec.SessionBinding(thread), agentexec.InterruptRequest{})
	return err
}
func (t Thread) ID() string            { return t.id }
func (t Thread) PublicID() string      { return t.publicID }
func (t Thread) Title() string         { return t.title }
func (t Thread) Cwd() string           { return t.cwd }
func (t Thread) Path() string          { return t.path }
func (t Thread) Status() string        { return t.status }
func (t Thread) Turn() string          { return t.turn }
func (t Thread) Parent() string        { return t.parent }
func (t Thread) Ended() string         { return t.ended }
func (t Thread) Model() string         { return t.model }
func (t Thread) Effort() string        { return t.effort }
func (t Thread) Failure() string       { return t.failure }
func (t Thread) FailureKind() string   { return t.failureKind }
func (t Thread) Archived() bool        { return t.archived }
func (t Thread) ArchivedAt() time.Time { return t.archivedAt }
func (t Thread) ExternalTurn() bool    { return t.externalTurn }
func (t Thread) Joined() bool          { return t.joined }
func (t Thread) Interrupted() bool     { return t.interrupted }
func (t Thread) Created() time.Time    { return t.created }
func (t Thread) LastDelta() time.Time  { return t.lastDelta }
func (t Thread) Checklist() Checklist  { return t.checklist }

func (t Thread) Provisional() bool { return t.provisional }
