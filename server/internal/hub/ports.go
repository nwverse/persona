package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/streams"
)

// Forwarding a machine's port to the apps (docs/operations/ports.md "Forwarding"): the app listens on the phone's loopback and opens
// one WebSocket here for each TCP connection the in-app browser makes; the hub carries its bytes as a stream on the
// connection it already has to the node (streams.Mux), and the node connects to the port on its own addresses. Bytes
// pass untouched, so the page, its WebSocket (HMR), redirects and cookies work as they do on the machine itself.
//
// Only ports one of the machine's agents listens on (Session.Ports) or that the user opened in the app (POST …/open,
// remembered for portOpenedFor) can be connected to, with a full device token: this is not a way into anything
// else on the network, nor a way to reach other ports on the machine.

const (
	portOpenedFor = 24 * time.Hour
	// maxPortStreams per machine: a page opens a handful of connections; far more is something else.
	maxPortStreams = 64
)

type portOpens struct {
	mu sync.Mutex
	m  map[string]time.Time // "mid:port" -> when the user opened it
}

func (o *portOpens) note(mid string, port int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]time.Time{}
	}
	for k, at := range o.m {
		if time.Since(at) > portOpenedFor {
			delete(o.m, k)
		}
	}
	o.m[mid+":"+strconv.Itoa(port)] = time.Now()
}

func (o *portOpens) has(mid string, port int) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.m[mid+":"+strconv.Itoa(port)]
	return ok && time.Since(at) < portOpenedFor
}

// streamIDs names the hub's streams to nodes (forwarded ports "p", previews "v"). A node's Mux belongs to its
// connection with the manager and outlives a hub restart, and it refuses for a while an id it heard closed before
// it opened (streams.Mux.Open): so the ids carry a token of this hub process and are never used twice.
type streamIDs struct {
	token string
	seq   atomic.Int64
}

func newStreamIDs() *streamIDs { return &streamIDs{token: randomHex(6)} }

// next is a new id starting with kind.
func (s *streamIDs) next(kind string) string {
	return kind + s.token + "-" + strconv.FormatInt(s.seq.Add(1), 10)
}

var hubStreamIDs = newStreamIDs()

// portRoutes mounts the port and live-screen routes in httpauth at the same register point in
// registerAPIRoutes as before; the root keeps the machine registry, allowance and stream bridge.
func (h *Hub) portRoutes(api *http.ServeMux) {
	httpauth.RegisterMachinePortRoutes(api, h.machinePortDeps())
}

// probe asks the node whether port listens and its page's title. Nothing is opened. The HTTP
// validation and error mapping live in httpauth; this is the node call.
func (m *Machine) probe(ctx context.Context, port int) (httpauth.PortProbe, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res httpauth.PortProbe
	err := m.call(ctx, "port.probe", httpauth.PortProbeParams{Port: port}, &res)
	return res, err
}

// screenPort is macOS's Screen Sharing (VNC): the live screen of a Mac the plugin cua is on for
// (docs/extensions/computer-use.md "Live view").
const screenPort = 5900

// screenPortOf is the port of m's live screen: its Linux or Windows desktop's VNC port as its node reported it
// (configurable there, 5900 by default), else macOS's Screen Sharing's.
func (h *Hub) screenPortOf(m *Machine) int {
	if d := h.desktopOf(m); d != nil && d.VNC && d.Port > 0 && d.Port <= 65535 {
		return d.Port
	}
	return screenPort
}

// portAllowed: an agent on the machine listens on port, or the user opened it, or it is the screen of a Mac the
// plugin cua or ego is on for (ego's first-run setup is done over it, #1507). An agent is any row of the manager's
// list, an archived one too: told apart from the list (Machine.archived, #6836) it allows what it allowed in it.
func (h *Hub) portAllowed(m *Machine, port int) bool {
	if port == h.screenPortOf(m) && h.screenAllowed(m) { // the manager's report: cua or ego is on, or its Linux or Windows VNC answers
		return true
	}
	list, archived := m.keptWhole()
	return listensOn(list, port) || listensOn(archived, port) || h.ports.has(m.cfg.ID, port)
}

// listensOn reports whether a session of list listens on port.
func listensOn(list []proto.Session, port int) bool {
	for i := range list { // by index: a range value copies every (large) session it passes
		for _, p := range list[i].Ports {
			if p.Port == port {
				return true
			}
		}
	}
	return false
}

// connectPort is the white-box seam ports_test.go calls through withMachine.
func (h *Hub) connectPort(w http.ResponseWriter, r *http.Request, m *Machine) {
	httpauth.MachinePortConnect(w, r, h.machinePortDeps(), h.machinePort(m))
}

type portDialCaller func(context.Context, string, any, any) error

func (call portDialCaller) Call(ctx context.Context, method string, params, out any) error {
	return call(ctx, method, params, out)
}

// dialPortStream dials an already registered stream and starts pumping a TCP endpoint if supplied.
// A WebSocket caller supplies nil, passes any negotiated StreamVersion on dial, and starts its own pump after upgrading.
func (m *Machine) dialPortStream(ctx context.Context, mux *streams.Mux, dial devicewire.PortDial, tcp streams.HalfCloseConn) (devicewire.PortDialReply, error) {
	if tcp != nil {
		dial.StreamVersion = devicewire.PortStreamHalfCloseV1
	}
	res, err := buswire.Call(ctx, portDialCaller(m.call), devicewire.PortDialMethod, dial)
	if err != nil {
		if tcp != nil {
			_ = tcp.Close()
		}
		mux.Abort(dial.ID, err)
		return res, err
	}
	if tcp != nil {
		if res.StreamVersion == devicewire.PortStreamHalfCloseV1 {
			mux.StartHalfClose(dial.ID, tcp, false)
		} else {
			mux.Start(dial.ID, tcp)
		}
	}
	return res, nil
}

// screenLinkSubprotocol is the WebSocket subprotocol a phone offers to carry the live screen as a screen session
// (#6398; the node's internal/modules/screen-share/screenlink, whose Subprotocol it equals). The hub only passes it on: it never reads the
// session's framing.
const (
	screenLinkSubprotocol    = "persona-screen-link.1"
	portHalfCloseSubprotocol = "persona-port-halfclose.1"
	portHalfCloseEOFMessage  = `{"t":"eof"}`
	portControlMaxBytes      = 256
	// gracefulCloseWait bounds how long Close waits for the single post-EOF reader to observe
	// the peer's normal close frame after both EOFs have been sent before forcing teardown.
	gracefulCloseWait = 250 * time.Millisecond
)

func offersSubprotocol(r *http.Request, target string) bool {
	for _, v := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), target) {
				return true
			}
		}
	}
	return false
}

// offersScreenLink reports whether the request offered the screen-link subprotocol, and the hub is not configured
// (hub.json screen_link_off) to pass it on. Any other client (the web's noVNC, an app before it) asks for nothing and
// gets the raw stream, as before.
func (h *Hub) offersScreenLink(r *http.Request) bool {
	if h.cfg.ScreenLinkOff {
		return false
	}
	return offersSubprotocol(r, screenLinkSubprotocol)
}

// offersPortHalfClose reports whether the request offered directional TCP write-EOF over WebSocket (#9418).
func (h *Hub) offersPortHalfClose(r *http.Request) bool {
	return offersSubprotocol(r, portHalfCloseSubprotocol)
}

// bridgeStream upgrades the request to a binary WebSocket and pumps it against stream `id` on `mux` until it ends.
// The stream must already be Open on the mux and dialed on the node. Shared by the port relay and the live-screen
// video relay (#3954). noVNC may ask for the "binary" subprotocol (its frames are binary either way). link: the node
// answered with a screen session (#6398), so the phone's screenLinkSubprotocol is selected and it reads the session's
// framing; halfClose: the client offered portHalfCloseSubprotocol and the node negotiated stream version 1 (#9418), so
// binary frames carry stream bytes and text `{"t":"eof"}` carries directional write-EOF; otherwise only "binary" can
// be selected and the stream uses legacy full close.
func (h *Hub) bridgeStream(w http.ResponseWriter, r *http.Request, mux *streams.Mux, id string, link, halfClose bool) {
	protocols := []string{"binary"}
	switch {
	case link:
		protocols = []string{screenLinkSubprotocol}
	case halfClose:
		protocols = []string{portHalfCloseSubprotocol}
	}
	c, transportReadErr, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: protocols})
	if err != nil {
		mux.Abort(id, err)
		return
	}
	c.SetReadLimit(1 << 20)
	// The handler holds the request (its context is the connection's) until the stream ends.
	ctx, done := context.WithCancel(r.Context())
	defer done()
	if halfClose && strings.EqualFold(c.Subprotocol(), portHalfCloseSubprotocol) {
		conn := newWSHalfCloseConn(ctx, c, done, func(err error) { mux.Abort(id, err) }, transportReadErr)
		defer conn.wait()
		defer conn.Close()
		mux.StartHalfClose(id, conn, false)
	} else {
		conn := &endConn{Conn: websocket.NetConn(ctx, c, websocket.MessageBinary), end: done}
		defer conn.Close()
		mux.Start(id, conn)
	}
	<-ctx.Done()
	if err := r.Context().Err(); err != nil {
		_ = c.CloseNow()
		// A stream waiting for acknowledgements cannot notice the closed connection itself.
		mux.Abort(id, err)
	}
}

type readTrackingConn struct {
	net.Conn
	readErr atomic.Pointer[error]
}

func (c *readTrackingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		e := err
		c.readErr.CompareAndSwap(nil, &e)
	}
	return n, err
}

func (c *readTrackingConn) err() error {
	if p := c.readErr.Load(); p != nil {
		return *p
	}
	return nil
}

type readTrackingResponseWriter struct {
	http.ResponseWriter
	conn *readTrackingConn
}

func (w *readTrackingResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *readTrackingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	nc, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	tc := &readTrackingConn{Conn: nc}
	w.conn = tc
	return tc, brw, nil
}

// acceptPortWebSocket upgrades the request and wraps the hijacked net.Conn so wsHalfCloseConn can
// detect a truncated FIN=0 control fragment whose continuation hit transport EOF (which
// coder/websocket's msgReader.Read otherwise folds into io.EOF).
func acceptPortWebSocket(w http.ResponseWriter, r *http.Request, opts *websocket.AcceptOptions) (*websocket.Conn, func() error, error) {
	rw := &readTrackingResponseWriter{ResponseWriter: w}
	c, err := websocket.Accept(rw, r, opts)
	if err != nil {
		return nil, nil, err
	}
	return c, func() error {
		if rw.conn == nil {
			return nil
		}
		return rw.conn.err()
	}, nil
}

type wsWriteState uint8

const (
	wsWriteOpen wsWriteState = iota
	wsWriteClosing
	wsWriteSent
	wsWriteFailed
)

// wsHalfCloseConn adapts a WebSocket carrying binary stream bytes and text {"t":"eof"} control messages
// to streams.HalfCloseConn so directional write-side TCP half-close passes end to end (#9418).
//
// Reader ownership is strictly single-owner for the entire connection lifetime: Read owns c.Reader until
// it receives the peer's valid {"t":"eof"} control frame, then hands sole reader ownership to watchAfterEOF.
// Close never calls c.Close() (whose waitCloseHandshake would compete for c.readMu and discard trailing
// violation frames); instead it waits boundedly for watchAfterEOF to process a peer normal Close frame
// (which coder/websocket replies to automatically) and executes cancel() + CloseNow() BEFORE waiting on
// watchDone on timeout or parent cancellation so even a blocked Close reply write is broken immediately.
type wsHalfCloseConn struct {
	c                *websocket.Conn
	parent           context.Context
	ctx              context.Context
	cancel           context.CancelFunc
	end              func()
	onAbort          func(error)
	transportReadErr func() error

	reader  io.Reader
	writeMu sync.Mutex

	mu         sync.Mutex
	readEOF    bool
	writeState wsWriteState
	writeErr   error
	violated   bool
	closed     bool
	watchDone  chan struct{}
	once       sync.Once
	watchWG    sync.WaitGroup
}

func newWSHalfCloseConn(parent context.Context, c *websocket.Conn, end func(), onAbort func(error), transportReadErr ...func() error) *wsHalfCloseConn {
	ioCtx, cancel := context.WithCancel(parent)
	var readErr func() error
	if len(transportReadErr) > 0 {
		readErr = transportReadErr[0]
	}
	return &wsHalfCloseConn{c: c, parent: parent, ctx: ioCtx, cancel: cancel, end: end, onAbort: onAbort, transportReadErr: readErr}
}

func (w *wsHalfCloseConn) transportErr() error {
	if w.transportReadErr == nil {
		return nil
	}
	return w.transportReadErr()
}

func (w *wsHalfCloseConn) Read(p []byte) (int, error) {
	for {
		if w.reader != nil {
			n, err := w.reader.Read(p)
			if errors.Is(err, io.EOF) {
				w.reader = nil
				err = nil
			}
			if n > 0 || err != nil {
				return n, err
			}
		}
		typ, r, err := w.c.Reader(w.ctx)
		if err != nil {
			// Only an explicit {"t":"eof"} control frame maps to graceful io.EOF; any socket close or
			// transport error before that must abort the stream rather than look like a clean half-close.
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		switch typ {
		case websocket.MessageBinary:
			w.reader = r
		case websocket.MessageText:
			if err := readPortControlEOF(r); err != nil {
				// Abort immediately on protocol violation without blocking to drain an oversized frame or handshake.
				w.mu.Lock()
				w.violated = true
				w.mu.Unlock()
				w.cancel()
				_ = w.c.CloseNow()
				return 0, err
			}
			if terr := w.transportErr(); terr != nil {
				// A FIN=0 control fragment containing {"t":"eof"} whose missing continuation hit underlying
				// transport EOF must never be accepted as a graceful directional EOF.
				w.mu.Lock()
				w.violated = true
				w.mu.Unlock()
				w.cancel()
				_ = w.c.CloseNow()
				return 0, fmt.Errorf("truncated port control frame: %w", io.ErrUnexpectedEOF)
			}
			w.mu.Lock()
			w.readEOF = true
			var watchDone chan struct{}
			if !w.closed {
				watchDone = make(chan struct{})
				w.watchDone = watchDone
				w.watchWG.Add(1)
			}
			w.mu.Unlock()
			if watchDone != nil {
				go w.watchAfterEOF(watchDone)
			}
			return 0, io.EOF
		default:
			err := fmt.Errorf("unexpected websocket message type: %v", typ)
			w.mu.Lock()
			w.violated = true
			w.mu.Unlock()
			w.cancel()
			_ = w.c.CloseNow()
			return 0, err
		}
	}
}

func (w *wsHalfCloseConn) isBenignPostEOFErr(err error, localClosed bool, st wsWriteState) bool {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway, websocket.StatusNoStatusRcvd:
		return localClosed || st == wsWriteSent || st == wsWriteClosing
	}
	// Exempt only errors caused by our own Close()/cancel() teardown, never peer protocol errors.
	if localClosed && (errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) || w.ctx.Err() != nil) {
		return true
	}
	return false
}

func (w *wsHalfCloseConn) watchAfterEOF(watchDone chan struct{}) {
	var abortErr error
	defer func() {
		close(watchDone)
		w.watchWG.Done()
		if abortErr != nil && w.onAbort != nil {
			go w.onAbort(abortErr)
		}
	}()
	// Sole post-EOF reader: observes peer close frames cleanly (coder/websocket replies to opClose
	// automatically) and aborts immediately on any protocol violation (duplicate EOF, post-EOF data,
	// protocol errors, or premature close) without competing with Close() or blocking in CloseRead.
	typ, _, err := w.c.Reader(w.ctx)
	if err == nil {
		w.mu.Lock()
		w.violated = true
		w.mu.Unlock()
		abortErr = fmt.Errorf("unexpected websocket frame (%v) after eof", typ)
		w.cancel()
		_ = w.c.CloseNow()
		return
	}
	w.mu.Lock()
	closed, st := w.closed, w.writeState
	w.mu.Unlock()
	if w.isBenignPostEOFErr(err, closed, st) {
		return
	}
	w.mu.Lock()
	w.violated = true
	w.mu.Unlock()
	w.cancel()
	_ = w.c.CloseNow()
	abortErr = err
}

func (w *wsHalfCloseConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	st, writeErr, closed := w.writeState, w.writeErr, w.closed
	w.mu.Unlock()
	if st == wsWriteFailed {
		return 0, writeErr
	}
	if st != wsWriteOpen || closed {
		return 0, net.ErrClosed
	}
	if err := w.c.Write(w.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *wsHalfCloseConn) CloseWrite() error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	switch w.writeState {
	case wsWriteSent:
		w.mu.Unlock()
		return nil
	case wsWriteFailed:
		err := w.writeErr
		w.mu.Unlock()
		return err
	case wsWriteClosing:
		w.mu.Unlock()
		return errors.New("port half-close write already in progress")
	}
	if w.closed {
		w.mu.Unlock()
		return net.ErrClosed
	}
	w.writeState = wsWriteClosing
	w.mu.Unlock()

	if err := w.c.Write(w.ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
		w.mu.Lock()
		w.writeState = wsWriteFailed
		w.writeErr = err
		w.mu.Unlock()
		w.cancel()
		_ = w.c.CloseNow()
		return err
	}
	w.mu.Lock()
	w.writeState = wsWriteSent
	w.mu.Unlock()
	return nil
}

func (w *wsHalfCloseConn) Close() error {
	var err error
	w.once.Do(func() {
		w.mu.Lock()
		graceful := w.readEOF && w.writeState == wsWriteSent && !w.violated
		watchDone := w.watchDone
		w.closed = true
		w.mu.Unlock()
		if graceful && watchDone != nil {
			timer := time.NewTimer(gracefulCloseWait)
			select {
			case <-watchDone:
				timer.Stop()
			case <-w.parent.Done():
				timer.Stop()
				// Cancel and CloseNow() BEFORE waiting on watchDone so even a Close reply write
				// blocked inside coder/websocket's context.Background() writeClose is broken immediately.
				w.cancel()
				err = w.c.CloseNow()
				<-watchDone
			case <-timer.C:
				w.cancel()
				err = w.c.CloseNow()
				<-watchDone
			}
		}
		w.cancel()
		if err2 := w.c.CloseNow(); err == nil {
			err = err2
		}
		if watchDone != nil {
			<-watchDone
		}
		w.end()
	})
	return err
}

func (w *wsHalfCloseConn) wait() {
	w.watchWG.Wait()
}

func readPortControlEOF(r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, portControlMaxBytes+1))
	if err != nil {
		return err
	}
	return parsePortControlEOF(b)
}

// parsePortControlEOF validates the strict single-member JSON object {"t":"eof"} within portControlMaxBytes
// UTF-8 bytes (spec/fixtures/port-halfclose/control_frames.json): exact case-sensitive key "t", literal string
// value "eof", no extra fields, no duplicate keys, and no trailing tokens.
func parsePortControlEOF(b []byte) error {
	if len(b) > portControlMaxBytes {
		return errors.New("port control message too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errors.New("unexpected port control message")
	}
	if !dec.More() {
		return errors.New("unexpected port control message")
	}
	keyTok, err := dec.Token()
	if err != nil {
		return errors.New("unexpected port control message")
	}
	key, ok := keyTok.(string)
	if !ok || key != "t" {
		return errors.New("unexpected port control message")
	}
	valTok, err := dec.Token()
	if err != nil {
		return errors.New("unexpected port control message")
	}
	val, ok := valTok.(string)
	if !ok || val != "eof" {
		return errors.New("unexpected port control message")
	}
	if dec.More() {
		return errors.New("unexpected port control message")
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return errors.New("unexpected port control message")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected port control message")
	}
	return nil
}

// endConn calls end when it is closed (the stream finished with it).
type endConn struct {
	net.Conn
	end  func()
	once sync.Once
}

func (c *endConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.end)
	return err
}

// portStreams is the stream Mux of the machine's connection now; nil while it is offline.
func (m *Machine) portStreams() *streams.Mux {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.online {
		return nil
	}
	return m.streams
}

// machinePortDeps adapts the port and live-screen routes in httpauth to the root's machine registry,
// relay tracking, stream ids and node/stream bridges.
func (h *Hub) machinePortDeps() httpauth.MachinePortDeps {
	return httpauth.MachinePortDeps{
		WithMachine: func(fn func(http.ResponseWriter, *http.Request, httpauth.MachinePort)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				fn(w, r, h.machinePort(m))
			})
		},
		FullDevice: func(r *http.Request) bool {
			return principalOf(r.Context()).Role == roleFull
		},
		CallErr:             callErr,
		TrackRelayed:        h.trackRelayed,
		StreamID:            hubStreamIDs.next,
		MaxStreams:          maxPortStreams,
		ScreenPort:          screenPort,
		ScreenKeepAwake:     func() bool { return h.extReport().ScreenKeepAwake },
		OffersScreenLink:    h.offersScreenLink,
		OffersPortHalfClose: h.offersPortHalfClose,
		Bridge:              h.bridgeStream,
	}
}

// machinePort boxes one resolved machine for the route handlers in httpauth.
func (h *Hub) machinePort(m *Machine) httpauth.MachinePort {
	return httpauth.MachinePort{
		Streams: func() (*streams.Mux, error) {
			if mux := m.portStreams(); mux != nil {
				return mux, nil
			}
			return nil, fmt.Errorf("%s: %w", m.name(), errOffline)
		},
		Probe:         m.probe,
		NoteOpened:    func(port int) { h.ports.note(m.cfg.ID, port) },
		Allowed:       func(port int) bool { return h.portAllowed(m, port) },
		ScreenAllowed: func() bool { return h.screenAllowed(m) },
		ScreenX264: func() bool {
			c, _, _ := h.extrasOf(m)
			return c != nil && c.ScreenX264
		},
		DialPort: func(ctx context.Context, mux *streams.Mux, dial devicewire.PortDial) (devicewire.PortDialReply, error) {
			return m.dialPortStream(ctx, mux, dial, nil)
		},
		DialScreen: func(ctx context.Context, params httpauth.ScreenDialParams) (int, error) {
			var res struct {
				Link int `json:"link"`
			}
			err := m.call(ctx, "screen.dial", params, &res)
			return res.Link, err
		},
	}
}
