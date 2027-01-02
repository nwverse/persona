package devices

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// ModelRelayTarget is the manager-resolved authoritative upstream for a remote node's model.relay.dial call.
// The node passes only the logical provider/alias name; the manager resolves upstreamURL, proxy, and noProxy from
// its own stored configuration so the node can never specify an arbitrary host, IP, port, or URL (zero SSRF).
type ModelRelayTarget struct {
	upstreamURL string
	proxy       string
	noProxy     string
}

// NewModelRelayTarget constructs a resolved ModelRelayTarget for Options.ModelRelayResolve.
func NewModelRelayTarget(upstreamURL, proxy, noProxy string) ModelRelayTarget {
	return ModelRelayTarget{upstreamURL: upstreamURL, proxy: proxy, noProxy: noProxy}
}

// UpstreamURL returns the resolved upstream gateway Base URL.
func (t ModelRelayTarget) UpstreamURL() string { return t.upstreamURL }

// Proxy returns the resolved provider proxy URL (if any).
func (t ModelRelayTarget) Proxy() string { return t.proxy }

// NoProxy returns the resolved provider NO_PROXY list (if any).
func (t ModelRelayTarget) NoProxy() string { return t.noProxy }

// errReservedModelRelayMethod is returned when a generic relay (Devices.Call / Devices.CallNode) tries to invoke a
// model.relay.* method directly on a node.
var errReservedModelRelayMethod = &rpc.Error{
	Code:    "forbidden",
	Message: "model.relay.* methods are reserved for the manager's model relay",
}

var errModelRelayCrossOriginRedirect = errors.New("model relay: cross-origin redirect blocked")

// Bounded request-body buffering defaults on the manager (#53158). Buffering finishes reading slow cross-region
// uploads over streams.Mux before ReverseProxy dials upstream, preventing upstream http.Server.ReadTimeout from
// firing mid-upload while keeping memory strictly bounded.
const (
	defaultModelRelayMaxBufferPerReq  int64 = 32 << 20  // 32 MiB per buffered request body
	defaultModelRelayMaxBufferGlobal  int64 = 256 << 20 // 256 MiB total concurrent buffered request bodies
	defaultModelRelayMaxDecompressCap int64 = 128 << 20 // 128 MiB hard cap against gzip decompression bombs
	modelRelayBufferReadChunk               = 32 << 10
	// defaultModelRelayShutdownDrain bounds how long Devices.Run waits for in-flight model relay streams to finish
	// cleanly on manager shutdown before modelRelayCutAll aborts remaining streams. Sized to stay comfortably inside
	// the hub's shutdownWorkersTimeout (6s) and DefaultShutdownTimeout (8s) while leaving room for saveWarm,
	// links.closeAll, and saveReplay.
	defaultModelRelayShutdownDrain = 3 * time.Second
)

type modelRelayPeerKey struct{}

// modelRelayHost manages hub-relayed model gateway streams (#52666) terminated on the manager.
//
// Protocol choice: HTTP-over-stream. Each remote HTTP/1.1 connection is carried over one model-* streams.Mux byte
// stream between the node's loopback proxy and an in-memory single-connection net.Listener feeding a per-stream
// Go httputil.ReverseProxy on the manager. This lets the manager reuse Go's standard HTTP/1.1 parser, chunked
// transfer, FlushInterval: -1 zero-buffered SSE streaming, TLS upstream handling, netproxy.ChannelTransport
// (honoring the provider's Proxy/NoProxy on the hub machine), path-traversal sanitization, cross-origin redirect
// blocking, and request-context cancellation when the stream closes.
type modelRelayHost struct {
	mu           sync.Mutex
	active       map[modelRelayKey]*modelRelaySession
	pendingTails map[*modelRelaySession]struct{} // released sessions whose terminal mux frame is not yet queued
	perMachine   map[*Machine]int
	transports   map[modelRelayProxyKey]*http.Transport
	idle         chan struct{} // created when len(active) transitions 0->1; closed and cleared on 1->0
	dialedTotal  atomic.Int64
	refusedTotal atomic.Int64
	activeCount  atomic.Int64
	serveCount   atomic.Int64

	// Bounded request-body buffering budget and limits (zero uses defaults; tests may override before dialing).
	bufferedBytes    atomic.Int64
	maxBufferPerReq  int64
	maxBufferGlobal  int64
	maxDecompressCap int64
}

func (h *modelRelayHost) perReqBufferLimit() int64 {
	if h != nil && h.maxBufferPerReq > 0 {
		return h.maxBufferPerReq
	}
	return defaultModelRelayMaxBufferPerReq
}

func (h *modelRelayHost) globalBufferLimit() int64 {
	if h != nil && h.maxBufferGlobal > 0 {
		return h.maxBufferGlobal
	}
	return defaultModelRelayMaxBufferGlobal
}

func (h *modelRelayHost) decompressLimit() int64 {
	if h != nil && h.maxDecompressCap > 0 {
		return h.maxDecompressCap
	}
	return defaultModelRelayMaxDecompressCap
}

func (h *modelRelayHost) tryAcquireBuffer(n int64) bool {
	if n <= 0 {
		return true
	}
	if h == nil {
		return n <= defaultModelRelayMaxBufferGlobal
	}
	limit := h.globalBufferLimit()
	for {
		cur := h.bufferedBytes.Load()
		if cur+n > limit {
			return false
		}
		if h.bufferedBytes.CompareAndSwap(cur, cur+n) {
			return true
		}
	}
}

func (h *modelRelayHost) releaseBuffer(n int64) {
	if h == nil || n <= 0 {
		return
	}
	h.bufferedBytes.Add(-n)
}

type modelRelayKey struct {
	machine *Machine
	id      string
}

type modelRelayProxyKey struct {
	proxy   string
	noProxy string
}

type modelRelaySession struct {
	host     *modelRelayHost
	machine  *Machine
	streamID string
	provider string
	mux      *streams.Mux
	cancel   context.CancelFunc
	closed   atomic.Bool
	// terminalQueued is closed once streams.Mux has enqueued the terminal outbound frame (EventEOF or EventClose)
	// onto machine.bulkNotes, or when the session is released without an active mux reader (e.g. dial barrier).
	// Waiting on terminalQueued before machine.waitBulkNotes guarantees the terminal frame is already in bulkNotes
	// before flushing, so trailing response/EOF bytes cannot be truncated by links.closeAll.
	terminalQueued chan struct{}
	terminalOnce   sync.Once
	// shutdown begins graceful http.Server.Shutdown during manager drain so idle keep-alive streams close
	// immediately while an in-flight HTTP/SSE request completes naturally and then closes with Connection: close.
	mu          sync.Mutex
	shutdown    func(context.Context) error
	shutdownCtx context.Context
}

func (s *modelRelaySession) markTerminalQueued() {
	if s == nil {
		return
	}
	s.terminalOnce.Do(func() {
		if s.host != nil {
			s.host.mu.Lock()
			if s.terminalQueued != nil {
				close(s.terminalQueued)
			}
			delete(s.host.pendingTails, s)
			s.host.mu.Unlock()
			return
		}
		if s.terminalQueued != nil {
			close(s.terminalQueued)
		}
	})
}

func (s *modelRelaySession) waitTerminalQueued(ctx context.Context) bool {
	if s == nil || s.terminalQueued == nil {
		return true
	}
	select {
	case <-s.terminalQueued:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *modelRelaySession) setShutdown(fn func(context.Context) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.shutdown = fn
	ctx := s.shutdownCtx
	s.mu.Unlock()
	if ctx != nil && fn != nil {
		go func() { _ = fn(ctx) }()
	}
}

func (s *modelRelaySession) beginShutdown(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.shutdownCtx != nil {
		s.mu.Unlock()
		return
	}
	s.shutdownCtx = ctx
	fn := s.shutdown
	s.mu.Unlock()
	if fn != nil {
		_ = fn(ctx)
	}
}

func (h *modelRelayHost) initLocked() {
	if h.active == nil {
		h.active = map[modelRelayKey]*modelRelaySession{}
		h.pendingTails = map[*modelRelaySession]struct{}{}
		h.perMachine = map[*Machine]int{}
		h.transports = map[modelRelayProxyKey]*http.Transport{}
	}
}

func (h *modelRelayHost) transportFor(proxy, noProxy string) (*http.Transport, error) {
	key := modelRelayProxyKey{proxy: strings.TrimSpace(proxy), noProxy: strings.TrimSpace(noProxy)}
	h.mu.Lock()
	h.initLocked()
	if tr := h.transports[key]; tr != nil {
		h.mu.Unlock()
		return tr, nil
	}
	h.mu.Unlock()

	tr, err := netproxy.ChannelTransport(key.proxy, key.noProxy)
	if err != nil {
		return nil, err
	}
	// Preserve long-lived streaming SSE responses: no ResponseHeaderTimeout cap that would prematurely cut
	// thinking models before first token, and keep idle keep-alive connections pooled per proxy config.
	tr.MaxIdleConns = 64
	tr.MaxIdleConnsPerHost = 16
	tr.IdleConnTimeout = 90 * time.Second

	h.mu.Lock()
	h.initLocked()
	if existing := h.transports[key]; existing != nil {
		h.mu.Unlock()
		tr.CloseIdleConnections()
		return existing, nil
	}
	if len(h.transports) >= 32 {
		// Bounded cache: evict one idle entry rather than growing unboundedly on repeated proxy edits.
		for k, old := range h.transports {
			delete(h.transports, k)
			go old.CloseIdleConnections()
			break
		}
	}
	h.transports[key] = tr
	h.mu.Unlock()
	return tr, nil
}

func (h *modelRelayHost) reserve(m *Machine, streamID, provider string, mux *streams.Mux, cancel context.CancelFunc) (*modelRelaySession, nodeproto.ModelRelayCode, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.initLocked()
	key := modelRelayKey{machine: m, id: streamID}
	if h.active[key] != nil {
		return nil, nodeproto.ModelRelayCodeBadRequest, "Model relay stream id is already in use."
	}
	if len(h.active) >= nodeproto.ModelRelayMaxStreams {
		return nil, nodeproto.ModelRelayCodeLimit, "This manager already has the maximum number of active model relay streams."
	}
	if h.perMachine[m] >= nodeproto.ModelRelayMaxStreamsPerComputer {
		return nil, nodeproto.ModelRelayCodeLimit, m.name() + " already has the maximum number of active model relay streams."
	}
	sess := &modelRelaySession{
		host:           h,
		machine:        m,
		streamID:       streamID,
		provider:       provider,
		mux:            mux,
		cancel:         cancel,
		terminalQueued: make(chan struct{}),
	}
	if len(h.active) == 0 {
		h.idle = make(chan struct{})
	}
	h.active[key] = sess
	h.perMachine[m]++
	h.activeCount.Store(int64(len(h.active)))
	return sess, "", ""
}

func (h *modelRelayHost) release(sess *modelRelaySession) {
	if sess == nil {
		return
	}
	h.mu.Lock()
	key := modelRelayKey{machine: sess.machine, id: sess.streamID}
	if h.active[key] == sess {
		delete(h.active, key)
		if n := h.perMachine[sess.machine] - 1; n <= 0 {
			delete(h.perMachine, sess.machine)
		} else {
			h.perMachine[sess.machine] = n
		}
		h.activeCount.Store(int64(len(h.active)))
		if sess.terminalQueued != nil {
			select {
			case <-sess.terminalQueued:
			default:
				h.pendingTails[sess] = struct{}{}
			}
		}
		if len(h.active) == 0 && h.idle != nil {
			close(h.idle)
			h.idle = nil
		}
	}
	h.mu.Unlock()
}

// drain waits until all currently active model relay streams finish (len(active) == 0) or ctx ends.
// Returns immediately with zero delay when no streams are active.
func (h *modelRelayHost) drain(ctx context.Context) error {
	for {
		h.mu.Lock()
		if len(h.active) == 0 {
			h.mu.Unlock()
			return nil
		}
		idle := h.idle
		h.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *Devices) modelRelayShutdownDrainBudget() time.Duration {
	if d.opts.ModelRelayShutdownDrain < 0 {
		return 0
	}
	if d.opts.ModelRelayShutdownDrain > 0 {
		return d.opts.ModelRelayShutdownDrain
	}
	return defaultModelRelayShutdownDrain
}

// modelRelayDrain gracefully drains active model relay streams within ctx during manager shutdown (after d.stopping
// is set so new dials are already rejected) before modelRelayCutAll forcibly cuts remaining streams.
//
// Each active stream's per-stream http.Server is asked to Shutdown(ctx) concurrently so idle HTTP/1.1 keep-alive
// connections close immediately and in-flight HTTP/SSE responses finish cleanly with Connection: close rather than
// lingering on an idle keep-alive socket until the drain budget expires.
//
// Terminal frame delivery is synchronized per machine independently of global drain, covering both sessions active
// at the drain snapshot and sessions released just before the snapshot whose mux read pump has not yet enqueued its
// terminal frame (pendingTails), as well as any machine that already has queued bulk stream notes in flight:
// as soon as every session on a machine has enqueued its terminal mux frame (stream.eof or stream.close), that
// machine flushes its bulk note queue so completed responses are written to the node even if another stream on
// another machine hits the drain deadline. On drain deadline expiry, any machine that had at least one completed
// session also receives a bounded flush of already-enqueued bulk notes before links.closeAll tears down the transport.
func (d *Devices) modelRelayDrain(ctx context.Context) {
	active, pendingTails := d.modelRelay.snapshotDrain()
	byMachine := make(map[*Machine][]*modelRelaySession, len(active)+len(pendingTails))
	for _, sess := range active {
		if sess.machine != nil {
			byMachine[sess.machine] = append(byMachine[sess.machine], sess)
		}
		go sess.beginShutdown(ctx)
	}
	for _, sess := range pendingTails {
		if sess.machine != nil {
			byMachine[sess.machine] = append(byMachine[sess.machine], sess)
		}
	}
	// Also flush any machine that already has queued bulk notes from a relay stream whose terminal frame was
	// enqueued right before shutdown began (on a slow node link, writeNotes may still be draining bulkNotes).
	// Machines with an empty bulkNotes queue are skipped so idle shutdown has zero extra work or delay.
	d.mu.Lock()
	for _, m := range d.entries {
		if _, exists := byMachine[m]; !exists && m.hasBulkNotes() {
			byMachine[m] = nil
		}
	}
	d.mu.Unlock()
	if len(byMachine) == 0 && len(active) == 0 {
		return
	}

	const postDeadlineFlushCap = 100 * time.Millisecond
	flushMachine := func(m *Machine) {
		wait := time.Second
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl); rem > 0 {
				wait = min(wait, rem)
			} else {
				wait = postDeadlineFlushCap
			}
		}
		if wait > 0 {
			m.waitBulkNotes(wait)
		}
	}

	var flushWG sync.WaitGroup
	for m, ms := range byMachine {
		flushWG.Add(1)
		go func(m *Machine, ms []*modelRelaySession) {
			defer flushWG.Done()
			allTerminal := true
			for _, sess := range ms {
				if !sess.waitTerminalQueued(ctx) {
					allTerminal = false
					break
				}
			}
			if allTerminal {
				flushMachine(m)
				return
			}
			// Partial completion on this machine: if at least one session enqueued its terminal frame before ctx
			// expired, flush already-queued bulk notes briefly so that completed stream's tail is not lost.
			anyCompleted := false
			for _, sess := range ms {
				select {
				case <-sess.terminalQueued:
					anyCompleted = true
				default:
				}
			}
			if anyCompleted {
				m.waitBulkNotes(postDeadlineFlushCap)
			}
		}(m, ms)
	}

	_ = d.modelRelay.drain(ctx)
	flushWG.Wait()
}

func (h *modelRelayHost) lookup(m *Machine, streamID string) *modelRelaySession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.active[modelRelayKey{machine: m, id: streamID}]
}

func (h *modelRelayHost) snapshotFor(m *Machine) []*modelRelaySession {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*modelRelaySession
	for _, s := range h.active {
		if m == nil || s.machine == m {
			out = append(out, s)
		}
	}
	return out
}

func (h *modelRelayHost) snapshotDrain() (active, pendingTails []*modelRelaySession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.active) > 0 {
		active = make([]*modelRelaySession, 0, len(h.active))
		for _, s := range h.active {
			active = append(active, s)
		}
	}
	if len(h.pendingTails) > 0 {
		pendingTails = make([]*modelRelaySession, 0, len(h.pendingTails))
		for s := range h.pendingTails {
			pendingTails = append(pendingTails, s)
		}
	}
	return active, pendingTails
}

func (h *modelRelayHost) closeSession(sess *modelRelaySession, reason string) {
	if sess == nil || !sess.closed.CompareAndSwap(false, true) {
		return
	}
	h.release(sess)
	if sess.cancel != nil {
		sess.cancel()
	}
	if sess.mux != nil {
		if reason != "" {
			sess.mux.Abort(sess.streamID, errors.New(reason))
		}
		sess.mux.CloseAll()
	}
	sess.markTerminalQueued()
}

func (d *Devices) modelRelayCutMachine(m *Machine, reason string) {
	for _, sess := range d.modelRelay.snapshotFor(m) {
		d.modelRelay.closeSession(sess, reason)
	}
}

func (d *Devices) modelRelayCutAll(reason string) {
	for _, sess := range d.modelRelay.snapshotFor(nil) {
		d.modelRelay.closeSession(sess, reason)
	}
	d.modelRelay.mu.Lock()
	trs := make([]*http.Transport, 0, len(d.modelRelay.transports))
	for k, tr := range d.modelRelay.transports {
		delete(d.modelRelay.transports, k)
		trs = append(trs, tr)
	}
	d.modelRelay.mu.Unlock()
	for _, tr := range trs {
		tr.CloseIdleConnections()
	}
}

// mayNameModelStream is the fast-path prefilter mirroring mayNameNetStream so non-model stream frames skip JSON decoding.
func mayNameModelStream(params []byte) bool {
	for part := range bytes.SplitAfterSeq(params, []byte("-")) {
		if bytes.HasSuffix(part, []byte(nodeproto.ModelStreamPrefix)) {
			return true
		}
	}
	return bytes.IndexByte(params, '\\') >= 0
}

// onModelStreamEvent intercepts stream.* events whose id starts with nodeproto.ModelStreamPrefix on the node's read
// loop and dispatches them directly to the manager-terminated streams.Mux without ever forwarding them to the hub.
func (m *Machine) onModelStreamEvent(event string, params json.RawMessage) bool {
	if !strings.HasPrefix(event, "stream.") || !mayNameModelStream(params) {
		return false
	}
	var head struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(params, &head) != nil || !strings.HasPrefix(head.ID, nodeproto.ModelStreamPrefix) {
		return false
	}
	sess := m.d.modelRelay.lookup(m, head.ID)
	if sess == nil {
		if event == streams.EventData || event == streams.EventEOF {
			b, _ := json.Marshal(struct {
				ID    string `json:"id"`
				Abort bool   `json:"abort"`
				Error string `json:"error,omitempty"`
			}{ID: head.ID, Abort: true, Error: "no such model relay stream"})
			m.queueNote(streams.EventClose, b)
		}
		return true
	}
	sess.mux.Event(event, params)
	return true
}

// onModelRelayDial handles a node's model.relay.dial RPC: validates parameters, checks machine trust/revocation,
// resolves the authoritative upstream via Options.ModelRelayResolve using the connection's machine ID, and binds an
// in-memory HTTP/1.1 reverse proxy to the streams.Mux byte stream.
func (m *Machine) onModelRelayDial(ctx context.Context, params json.RawMessage) (any, error) {
	d := m.d
	refuse := func(code nodeproto.ModelRelayCode, msg string) (any, error) {
		d.modelRelay.refusedTotal.Add(1)
		return nil, &rpc.Error{Code: string(code), Message: msg}
	}

	var req nodeproto.ModelRelayDial
	if err := json.Unmarshal(params, &req); err != nil {
		return refuse(nodeproto.ModelRelayCodeBadRequest, "The model relay request is malformed.")
	}
	streamID := string(req.ID)
	if !strings.HasPrefix(streamID, nodeproto.ModelStreamInitiatorPrefix) || len(streamID) <= len(nodeproto.ModelStreamInitiatorPrefix) || len(streamID) > 128 {
		return refuse(nodeproto.ModelRelayCodeBadRequest, "The model relay stream id must start with "+nodeproto.ModelStreamInitiatorPrefix+".")
	}
	if req.StreamVersion != nodeproto.ModelStreamVersion {
		return refuse(nodeproto.ModelRelayCodeBadRequest, fmt.Sprintf("Unsupported model relay stream version %d.", req.StreamVersion))
	}
	provider := strings.TrimSpace(req.Provider)
	if provider == "" || len(provider) > 128 || strings.ContainsAny(provider, "/\\:@ \t\r\n") {
		return refuse(nodeproto.ModelRelayCodeBadRequest, "Invalid managed provider identifier.")
	}

	// Capture the current connection peer (preferring the exact peer that delivered this RPC when attached) so we can
	// verify after reserve() that neither a disconnect/reconnect nor a revocation/shutdown raced with provider resolution.
	reqPeer, _ := ctx.Value(modelRelayPeerKey{}).(*rpc.Peer)
	if reqPeer == nil {
		m.mu.Lock()
		reqPeer = m.peer
		m.mu.Unlock()
	}

	if d.stopping.Load() || m.stopped() {
		return refuse(nodeproto.ModelRelayCodeUnavailable, "This manager is shutting down.")
	}
	if reqPeer != nil {
		select {
		case <-reqPeer.Done():
			return refuse(nodeproto.ModelRelayCodeUnavailable, "The node connection closed before model relay started.")
		default:
		}
	}

	fromResolved := d.machineByID(m.cfg.ID)
	if fromResolved == nil {
		fromResolved = m
	}
	if d.isMachineRevoked(fromResolved) || d.isMachineRevoked(m) {
		return refuse(nodeproto.ModelRelayCodeForbidden, "This computer's credential has been revoked.")
	}
	pending, err := d.PendingMachineIDs(ctx)
	if err != nil {
		return refuse(nodeproto.ModelRelayCodePending, "The hub has not confirmed which computers are pending; model relay is refused until it does.")
	}
	if d.netIsPending(fromResolved, pending) || d.netIsPending(m, pending) {
		return refuse(nodeproto.ModelRelayCodePending, fmt.Sprintf("%s is waiting to be confirmed and cannot use model relay.", fromResolved.name()))
	}

	if d.opts.ModelRelayResolve == nil {
		return refuse(nodeproto.ModelRelayCodeUnavailable, "Model relay is not available on this manager.")
	}
	target, err := d.opts.ModelRelayResolve(ctx, fromResolved.cfg.ID, provider)
	if err != nil {
		d.modelRelay.refusedTotal.Add(1)
		return nil, err
	}
	targetURL, err := url.Parse(strings.TrimSpace(target.upstreamURL))
	if err != nil || (targetURL.Scheme != "http" && targetURL.Scheme != "https") || targetURL.Host == "" || targetURL.User != nil || targetURL.Opaque != "" {
		return refuse(nodeproto.ModelRelayCodeFailed, "Resolved model relay upstream URL is invalid.")
	}

	var rt http.RoundTripper
	if d.opts.ModelRelayTransport != nil {
		rt, err = d.opts.ModelRelayTransport(target)
	} else {
		rt, err = d.modelRelay.transportFor(target.proxy, target.noProxy)
	}
	if err != nil {
		return refuse(nodeproto.ModelRelayCodeFailed, "Failed to prepare upstream transport for model relay.")
	}

	// Each stream gets a tiny dedicated streams.Mux bound to m.queueNote so stream.ack stays on the control lane while
	// stream.data/eof/close stay ordered on the bulk lane, matching net_bridge.go without blocking the RPC read loop.
	var sessPtr atomic.Pointer[modelRelaySession]
	mux := streams.New(func(event string, payload any) error {
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return merr
		}
		m.queueNote(event, raw)
		if event == streams.EventEOF || event == streams.EventClose {
			if s := sessPtr.Load(); s != nil {
				s.markTerminalQueued()
			}
		}
		return nil
	})
	mux.SetOnRetire(func(string) {
		// Invoked strictly after streams.Mux.retire has sent any final stream.close (including one deferred behind
		// an in-flight credit ACK) or determined that no outbound close frame remains (e.g. peer-initiated close).
		if s := sessPtr.Load(); s != nil {
			s.markTerminalQueued()
		}
	})
	if err := mux.Open(streamID); err != nil {
		return refuse(nodeproto.ModelRelayCodeFailed, err.Error())
	}

	streamCtx, streamCancel := context.WithCancel(context.Background())
	sess, limCode, limMsg := d.modelRelay.reserve(m, streamID, provider, mux, streamCancel)
	if limCode != "" {
		streamCancel()
		mux.CloseAll()
		return refuse(limCode, limMsg)
	}
	sessPtr.Store(sess)

	// Register-then-check barrier (mirroring conn.go trackConn): if the machine disconnected, switched peers, was revoked,
	// or the manager started stopping while ModelRelayResolve/transport setup ran, modelRelayCutMachine/CutAll may have
	// snapshotted active sessions before reserve() inserted sess. Rechecking after reserve closes that race window cleanly.
	m.mu.Lock()
	curPeer := m.peer
	m.mu.Unlock()
	peerClosed := false
	if reqPeer != nil {
		select {
		case <-reqPeer.Done():
			peerClosed = true
		default:
		}
	}
	if d.stopping.Load() || m.stopped() || d.isMachineRevoked(fromResolved) || d.isMachineRevoked(m) || peerClosed || (reqPeer != nil && curPeer != reqPeer) || (reqPeer == nil && curPeer != nil) {
		d.modelRelay.closeSession(sess, "machine cut during model relay dial")
		if d.isMachineRevoked(fromResolved) || d.isMachineRevoked(m) {
			return refuse(nodeproto.ModelRelayCodeForbidden, "This computer's credential has been revoked.")
		}
		return refuse(nodeproto.ModelRelayCodeUnavailable, "The node connection closed before model relay started.")
	}

	// Build a full-duplex in-memory half-close pipe pair: one side pumped by streams.Mux, the other served by Go's
	// standard http.Server + httputil.ReverseProxy.
	muxSide, httpSide := newHalfClosePipe()
	d.modelRelay.dialedTotal.Add(1)

	var srv *http.Server
	var ln *singleConnListener
	var closing atomic.Bool
	closeRelay := func() {
		// Use atomic CAS instead of sync.Once so re-entrant calls from srv.Close() -> trackedHTTP.Close()
		// return immediately without deadlocking.
		if !closing.CompareAndSwap(false, true) {
			return
		}
		d.modelRelay.release(sess)
		streamCancel()
		if ln != nil {
			_ = ln.Close()
		}
		if srv != nil {
			_ = srv.Close()
		}
	}

	acceptedEncoding := nodeproto.ModelRelayBodyEncodingNone
	for _, offered := range req.RequestBodyEncodings {
		switch offered.Normalize() {
		case nodeproto.ModelRelayBodyEncodingGzip:
			acceptedEncoding = nodeproto.ModelRelayBodyEncodingGzip
		case nodeproto.ModelRelayBodyEncodingNone, nodeproto.ModelRelayBodyEncodingUnknown:
			// Ignore absent or future unknown encodings; never accept an unrecognized encoding.
		}
		if acceptedEncoding != nodeproto.ModelRelayBodyEncodingNone {
			break
		}
	}

	trackedHTTP := &modelRelayTrackedNetConn{
		Conn:    httpSide,
		onClose: closeRelay,
	}
	ln = newSingleConnListener(trackedHTTP)
	rp := newModelRelayReverseProxy(targetURL, rt, &d.modelRelay)
	srv = &http.Server{
		Handler:           rp,
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return streamCtx },
	}
	sess.setShutdown(func(sctx context.Context) error {
		// Wait until singleConnListener has handed the single stream conn to srv.Serve before calling
		// srv.Shutdown so an in-flight dial is not closed before Accept runs.
		select {
		case <-ln.accepted:
		case <-streamCtx.Done():
			return nil
		case <-sctx.Done():
			return sctx.Err()
		}
		return srv.Shutdown(sctx)
	})

	// Ensure external session cuts (disconnect, revoke, manager shutdown) that cancel streamCtx also unblock
	// singleConnListener.Accept and close srv so the Serve goroutine always exits promptly.
	// Also watch reqPeer.Done() so a peer close cannot leave a session open even if detach() has not yet run.
	stopWatch := context.AfterFunc(streamCtx, closeRelay)
	if reqPeer != nil {
		peerDone := reqPeer.Done()
		go func() {
			select {
			case <-peerDone:
				closeRelay()
			case <-streamCtx.Done():
			}
		}()
	}

	trackedMuxSide := &modelRelayTrackedConn{
		HalfCloseConn: muxSide,
		onClose: func() {
			// Do not signal terminalQueued here: streams.Mux.finish closes the conn before retire() sends any final
			// stream.close (and an in-flight credit ACK can defer retire further). mux.SetOnRetire signals the
			// fallback strictly after retire finishes.
			closeRelay()
		},
	}
	mux.StartHalfClose(streamID, trackedMuxSide, true)

	d.modelRelay.serveCount.Add(1)
	go func() {
		defer func() {
			stopWatch()
			closeRelay()
			_ = httpSide.Close()
			d.modelRelay.serveCount.Add(-1)
		}()
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			// Graceful Shutdown(sctx) closed the listener so Serve returned http.ErrServerClosed while the single
			// in-flight HTTP/SSE connection is still finishing. Wait for the connection to close cleanly (or for
			// streamCtx cancellation on drain timeout / disconnect) instead of running closeRelay() early and cutting
			// the active response mid-stream.
			<-streamCtx.Done()
		}
	}()

	return nodeproto.ModelRelayDialReply{
		StreamVersion:        nodeproto.ModelStreamVersion,
		AcceptedBodyEncoding: acceptedEncoding,
	}, nil
}

// newModelRelayReverseProxy creates a controlled ReverseProxy anchored strictly to targetURL:
// - bounded request-body buffering (and transparent hop-by-hop gzip decompression) before dialing upstream (#53158);
// - FlushInterval: -1 ensures immediate SSE chunk flushing with zero buffering;
// - path traversal ("..", encoded dot-dot/slash/backslash) is rejected before forwarding;
// - cross-origin 3xx redirects are blocked so an upstream cannot bounce the manager to an arbitrary host/loopback;
// - incoming Host is rewritten to targetURL.Host and query parameters are merged cleanly.
func newModelRelayReverseProxy(targetURL *url.URL, rt http.RoundTripper, host *modelRelayHost) http.Handler {
	targetCopy := *targetURL
	upstreamOrigin := modelRelayOrigin(&targetCopy)
	rawBase := targetCopy.EscapedPath()
	escapedBasePath := strings.TrimRight(rawBase, "/")
	trimmedSlashes := len(rawBase) - len(escapedBasePath)
	basePath := targetCopy.Path
	if trimmedSlashes > 0 && trimmedSlashes <= len(basePath) {
		basePath = basePath[:len(basePath)-trimmedSlashes]
	}

	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     rt,
		Rewrite: func(pr *httputil.ProxyRequest) {
			cleanRest, rawRest, _ := sanitizeModelRelayPath(pr.In.URL.Path, pr.In.URL.RawPath, pr.In.RequestURI)
			outPath := basePath + cleanRest
			if outPath == "" {
				outPath = "/"
			}
			pr.Out.URL.Scheme = targetCopy.Scheme
			pr.Out.URL.Host = targetCopy.Host
			pr.Out.URL.Path = outPath
			if rawRest != "" {
				pr.Out.URL.RawPath = escapedBasePath + rawRest
			} else if escapedBasePath != basePath {
				outRaw := escapedBasePath + (&url.URL{Path: cleanRest}).EscapedPath()
				if outRaw == "" {
					outRaw = "/"
				}
				pr.Out.URL.RawPath = outRaw
			} else {
				pr.Out.URL.RawPath = ""
			}
			pr.Out.URL.RawQuery = mergeModelRelayQuery(targetCopy.RawQuery, pr.In.URL.RawQuery)
			pr.Out.Host = targetCopy.Host
			// Defense in depth: never leak the internal hop-by-hop encoding header to upstream gateways.
			pr.Out.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
					rewritten, ok := rewriteModelRelayLocation(resp.Request.URL, loc, upstreamOrigin, basePath)
					if !ok {
						return errModelRelayCrossOriginRedirect
					}
					resp.Header.Set("Location", rewritten)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, errModelRelayCrossOriginRedirect) {
				http.Error(w, "cross-origin redirect blocked", http.StatusBadGateway)
				return
			}
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := sanitizeModelRelayPath(r.URL.Path, r.URL.RawPath, r.RequestURI); !ok {
			http.Error(w, "invalid request path", http.StatusBadRequest)
			return
		}
		release, status, errMsg, ok := prepareModelRelayRequestBody(r, host)
		if release != nil {
			defer release()
		}
		if !ok {
			if status > 0 {
				http.Error(w, errMsg, status)
			}
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// prepareModelRelayRequestBody strips the internal hop-by-hop encoding header, transparently decompresses negotiated
// hop-by-hop gzip bodies (with a decompression bomb limit), and buffers bounded request bodies completely before
// ReverseProxy contacts upstream (#53158).
//
// When a request body exceeds the per-request or global memory budget, it falls back seamlessly to streaming via
// io.MultiReader(bufferedPrefix, remainingStream) without truncating valid large uploads. When the remote stream
// aborts or disconnects mid-body, it returns ok=false with status=0 so ReverseProxy never dials upstream.
func prepareModelRelayRequestBody(r *http.Request, host *modelRelayHost) (release func(), status int, errMsg string, ok bool) {
	hopEnc, hopEncOK := nodeproto.ParseModelRelayBodyEncoding(r.Header.Get(nodeproto.ModelRelayBodyEncodingHeader))
	// Always strip the internal hop-by-hop marker regardless of request method, upgrade, or fallback path.
	r.Header.Del(nodeproto.ModelRelayBodyEncodingHeader)

	if !hopEncOK || hopEnc == nodeproto.ModelRelayBodyEncodingUnknown {
		return nil, http.StatusBadRequest, "unsupported model relay body encoding", false
	}

	// Never buffer or transform Upgrade/WebSocket connections or bodyless requests.
	if isModelRelayUpgradeRequest(r) {
		if hopEnc != nodeproto.ModelRelayBodyEncodingNone {
			return nil, http.StatusBadRequest, "unsupported model relay body encoding on upgrade", false
		}
		return nil, 0, "", true
	}
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return nil, 0, "", true
	}

	origBody := r.Body
	var src io.Reader = origBody
	var gz *gzip.Reader
	var decompLimit int64
	switch hopEnc {
	case nodeproto.ModelRelayBodyEncodingNone:
	case nodeproto.ModelRelayBodyEncodingGzip:
		var err error
		gz, err = gzip.NewReader(origBody)
		if err != nil {
			if r.Context().Err() != nil || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				// Client/stream aborted while sending the gzip header: do not dial upstream.
				return nil, 0, "", false
			}
			return nil, http.StatusBadRequest, "invalid model relay compressed request body", false
		}
		decompLimit = host.decompressLimit()
		src = &modelRelayLimitedReader{r: gz, max: decompLimit}
	default:
		return nil, http.StatusBadRequest, "unsupported model relay body encoding", false
	}

	perReqCap := host.perReqBufferLimit()
	if hopEnc == nodeproto.ModelRelayBodyEncodingGzip && decompLimit > 0 && perReqCap > decompLimit {
		perReqCap = decompLimit
	}

	var buf bytes.Buffer
	var held int64
	makeRelease := func(n int64) func() {
		if n <= 0 {
			return nil
		}
		return sync.OnceFunc(func() {
			host.releaseBuffer(n)
		})
	}
	closeDecomp := func() {
		if gz != nil {
			_ = gz.Close()
		}
	}

	// Fast-path fallback: if uncompressed ContentLength is explicitly known to exceed perReqCap, stream directly.
	if hopEnc == nodeproto.ModelRelayBodyEncodingNone && r.ContentLength > perReqCap {
		return nil, 0, "", true
	}

	tmp := make([]byte, modelRelayBufferReadChunk)
	for {
		n, rerr := src.Read(tmp)
		if n > 0 {
			chunk := int64(n)
			overPerReq := int64(buf.Len())+chunk > perReqCap
			if overPerReq || !host.tryAcquireBuffer(chunk) {
				// Exceeded per-request or global buffer cap: fall back to streaming (prefix + remainder)
				// while holding the prefix bytes accounted in the global budget until ServeHTTP returns.
				prefix := make([]byte, buf.Len()+n)
				copy(prefix, buf.Bytes())
				copy(prefix[buf.Len():], tmp[:n])
				buf.Reset()
				if overPerReq && host.tryAcquireBuffer(chunk) {
					held += chunk
				}
				releaseFn := makeRelease(held)
				rem := io.MultiReader(bytes.NewReader(prefix), src)
				r.Body = &modelRelayFallbackBody{
					Reader:  rem,
					gz:      gz,
					orig:    origBody,
					onClose: releaseFn,
				}
				if hopEnc != nodeproto.ModelRelayBodyEncodingNone {
					// Decompressed length is unknown in streaming fallback: switch to chunked transfer.
					r.ContentLength = -1
					r.TransferEncoding = nil
					r.Header.Del("Content-Length")
				}
				return releaseFn, 0, "", true
			}
			held += chunk
			_, _ = buf.Write(tmp[:n])
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			host.releaseBuffer(held)
			closeDecomp()
			if errors.Is(rerr, errModelRelayDecompressLimitExceeded) {
				return nil, http.StatusRequestEntityTooLarge, "decompressed model relay request body too large", false
			}
			if hopEnc == nodeproto.ModelRelayBodyEncodingGzip && r.Context().Err() == nil && isGzipFormatError(rerr) {
				return nil, http.StatusBadRequest, "invalid model relay compressed request body", false
			}
			// Stream aborted / client disconnected / pipe closed mid-upload: abort without dialing upstream.
			return nil, 0, "", false
		}
	}

	// Verify gzip trailer checksum (gzip.Reader verifies CRC/ISIZE on EOF) and close reader cleanly.
	if gz != nil {
		if err := gz.Close(); err != nil {
			host.releaseBuffer(held)
			return nil, http.StatusBadRequest, "invalid model relay compressed request body", false
		}
	}
	// If the stream context was canceled right as EOF arrived (e.g., abrupt disconnect), abort before dialing upstream.
	if r.Context().Err() != nil {
		host.releaseBuffer(held)
		return nil, 0, "", false
	}

	bodyBytes := buf.Bytes()
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	r.ContentLength = int64(len(bodyBytes))
	r.TransferEncoding = nil
	r.Header.Set("Content-Length", strconv.Itoa(len(bodyBytes)))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bodyBytes)), nil
	}
	return makeRelease(held), 0, "", true
}

var errModelRelayDecompressLimitExceeded = errors.New("model relay: decompressed request body limit exceeded")

type modelRelayLimitedReader struct {
	r    io.Reader
	max  int64
	read int64
}

func (l *modelRelayLimitedReader) Read(p []byte) (int, error) {
	if l.max <= 0 {
		return l.r.Read(p)
	}
	rem := l.max - l.read
	if rem <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, errModelRelayDecompressLimitExceeded
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	return n, err
}

type modelRelayFallbackBody struct {
	io.Reader
	gz      *gzip.Reader
	orig    io.ReadCloser
	onClose func()
	once    sync.Once
}

func (b *modelRelayFallbackBody) Close() error {
	var err error
	b.once.Do(func() {
		if b.gz != nil {
			_ = b.gz.Close()
		}
		if b.orig != nil {
			err = b.orig.Close()
		}
		if b.onClose != nil {
			b.onClose()
		}
	})
	return err
}

func isModelRelayUpgradeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Upgrade")) != "" {
		return true
	}
	for _, v := range r.Header.Values("Connection") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
				return true
			}
		}
	}
	return false
}

func isGzipFormatError(err error) bool {
	return errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum)
}

func modelRelayOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	}
	return scheme + "://" + host
}

// rewriteModelRelayLocation verifies that a 3xx redirect Location stays within upstreamOrigin and basePath, and rewrites
// it into a root-relative path inside the relay namespace so the node's loopback proxy can prefix `/mr/<token>` without
// leaking the upstream's origin or letting a remote client escape the provider's basePath.
func rewriteModelRelayLocation(reqURL *url.URL, loc, upstreamOrigin, basePath string) (string, bool) {
	if reqURL == nil {
		return "", false
	}
	resolved, err := reqURL.Parse(loc)
	if err != nil || modelRelayOrigin(resolved) != upstreamOrigin || resolved.User != nil || resolved.Opaque != "" {
		return "", false
	}
	targetPath := resolved.Path
	if targetPath == "" {
		targetPath = "/"
	}
	if hasUnsafeDecodedModelPath(targetPath) {
		return "", false
	}
	if resolved.RawPath != "" && hasUnsafeRawModelPath(resolved.RawPath) {
		return "", false
	}
	cleanTarget := path.Clean(targetPath)
	if strings.HasSuffix(targetPath, "/") && !strings.HasSuffix(cleanTarget, "/") {
		cleanTarget += "/"
	}
	relPath := cleanTarget
	if basePath != "" && basePath != "/" {
		normBase := strings.TrimRight(path.Clean(basePath), "/")
		switch {
		case cleanTarget == normBase || cleanTarget == normBase+"/":
			relPath = "/"
		case strings.HasPrefix(cleanTarget, normBase+"/"):
			relPath = strings.TrimPrefix(cleanTarget, normBase)
		default:
			return "", false
		}
	}
	if relPath == "" {
		relPath = "/"
	}
	out := &url.URL{
		Path:     relPath,
		RawQuery: resolved.RawQuery,
		Fragment: resolved.Fragment,
	}
	return out.String(), true
}

func mergeModelRelayQuery(baseQuery, reqQuery string) string {
	switch {
	case baseQuery == "":
		return reqQuery
	case reqQuery == "":
		return baseQuery
	default:
		return baseQuery + "&" + reqQuery
	}
}

func sanitizeModelRelayPath(reqPath, rawPath, reqURI string) (cleanRest, keepRawRest string, ok bool) {
	if reqPath == "" {
		reqPath = "/"
	}
	if !strings.HasPrefix(reqPath, "/") || hasUnsafeDecodedModelPath(reqPath) {
		return "", "", false
	}
	if rawPath != "" {
		if !strings.HasPrefix(rawPath, "/") || hasUnsafeRawModelPath(rawPath) {
			return "", "", false
		}
	}
	if reqURI != "" {
		uriPath := reqURI
		if q := strings.IndexByte(uriPath, '?'); q >= 0 {
			uriPath = uriPath[:q]
		}
		if !strings.HasPrefix(uriPath, "/") || hasUnsafeRawModelPath(uriPath) {
			return "", "", false
		}
	}
	cleaned := path.Clean(reqPath)
	if cleaned == "/" {
		if rawPath != "" && rawPath != "/" {
			return "/", rawPath, true
		}
		return "", "", true
	}
	if strings.HasSuffix(reqPath, "/") && !strings.HasSuffix(cleaned, "/") {
		cleaned += "/"
	}
	if rawPath != "" {
		return cleaned, rawPath, true
	}
	return cleaned, "", true
}

func hasUnsafeDecodedModelPath(p string) bool {
	if strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func hasUnsafeRawModelPath(raw string) bool {
	if strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, 0) {
		return true
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return true
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
		if decoded, err := url.PathUnescape(seg); err == nil && (decoded == ".." || strings.ContainsAny(decoded, `/\`)) {
			return true
		}
	}
	return false
}

// modelRelayTrackedConn runs onClose once when streams.Mux finishes closing the pipe endpoint.
type modelRelayTrackedConn struct {
	streams.HalfCloseConn
	onClose func()
	once    sync.Once
}

func (c *modelRelayTrackedConn) Close() error {
	err := c.HalfCloseConn.Close()
	c.once.Do(c.onClose)
	return err
}

// modelRelayTrackedNetConn runs onClose once when http.Server finishes serving and closes the pipe connection.
type modelRelayTrackedNetConn struct {
	net.Conn
	onClose func()
	once    sync.Once
}

func (c *modelRelayTrackedNetConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.onClose)
	return err
}

// halfClosePipeConn implements net.Conn and streams.HalfCloseConn using two io.Pipes so each direction supports
// independent EOF (CloseWrite) while preserving backpressure and clean cancellation.
type halfClosePipeConn struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	local  net.Addr
	remote net.Addr
	mu     sync.Mutex
	closed bool
}

type modelRelayPipeAddr struct{ label string }

func (a modelRelayPipeAddr) Network() string { return "hub-model-stream" }
func (a modelRelayPipeAddr) String() string  { return a.label }

func newHalfClosePipe() (*halfClosePipeConn, *halfClosePipeConn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	a := &halfClosePipeConn{r: r1, w: w2, local: modelRelayPipeAddr{label: "mux"}, remote: modelRelayPipeAddr{label: "http"}}
	b := &halfClosePipeConn{r: r2, w: w1, local: modelRelayPipeAddr{label: "http"}, remote: modelRelayPipeAddr{label: "mux"}}
	return a, b
}

func (c *halfClosePipeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *halfClosePipeConn) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *halfClosePipeConn) CloseWrite() error           { return c.w.Close() }

func (c *halfClosePipeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	errW := c.w.Close()
	errR := c.r.Close()
	if errW != nil {
		return errW
	}
	return errR
}

func (c *halfClosePipeConn) LocalAddr() net.Addr              { return c.local }
func (c *halfClosePipeConn) RemoteAddr() net.Addr             { return c.remote }
func (c *halfClosePipeConn) SetDeadline(time.Time) error      { return nil }
func (c *halfClosePipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *halfClosePipeConn) SetWriteDeadline(time.Time) error { return nil }

// singleConnListener hands one net.Conn to http.Server.Serve and returns net.ErrClosed on subsequent Accept calls so
// the server finishes once that single stream connection completes.
type singleConnListener struct {
	mu       sync.Mutex
	conn     net.Conn
	closed   bool
	done     chan struct{}
	accepted chan struct{}
}

func newSingleConnListener(c net.Conn) *singleConnListener {
	return &singleConnListener{conn: c, done: make(chan struct{}), accepted: make(chan struct{})}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	c := l.conn
	l.conn = nil
	closed := l.closed
	l.mu.Unlock()
	if c != nil {
		close(l.accepted)
		return c, nil
	}
	if closed {
		return nil, net.ErrClosed
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.closed = true
		close(l.done)
	}
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return modelRelayPipeAddr{label: "hub-model-stream"} }
