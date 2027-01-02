package nodebrowser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/browserhost"
)

type cdpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpRPCError) Error() string {
	return fmt.Sprintf("cdp %d: %s", e.Code, e.Message)
}

type cdpReply struct {
	result json.RawMessage
	err    error
}

type cdpEvent struct {
	SessionID string
	Method    string
	Params    json.RawMessage
}

// cdpClient is a pure-Go Chrome DevTools Protocol client. Explicit attach mode uses a WebSocket pinned to a validated
// loopback ws:// endpoint; managed mode uses a lightweight handle over the browser's shared --remote-debugging-pipe
// transport.
type cdpClient struct {
	conn       *websocket.Conn
	httpClient *httpClientCloser
	readCtx    context.Context
	readCancel context.CancelFunc
	writeMu    sync.Mutex
	nextID     atomic.Int64
	pipe       *managedCDPPipe

	mu        sync.Mutex
	pending   map[int64]chan cdpReply
	subs      map[int64]func(cdpEvent)
	nextSubID int64
	done      chan struct{}
	err       error
	closeOnce sync.Once

	// Managed Linux CDP only: the loopback policy proxy credential answered through Fetch.authRequired, the lease
	// release that starts the browser's idle shutdown timer, and the shared tab-ceiling gate for session tabs.
	proxyAuth *browserhost.ProxyAuth
	release   func()
	tabGate   func(ctx context.Context, fn func() error) error
}

type httpClientCloser struct {
	closeIdle func()
}

// managedCDPPipe is one NUL-delimited JSON Chrome DevTools Protocol transport shared by every logical cdpClient
// handle of a managed browser. Messages go to the browser's inherited fd 3 and answers/events arrive on fd 4.
type managedCDPPipe struct {
	r io.ReadCloser
	w io.WriteCloser

	readOnce  sync.Once
	writeOnce sync.Once
	writeMu   sync.Mutex
	writeDead interface{ SetWriteDeadline(time.Time) error }

	nextID atomic.Int64
	mu     sync.Mutex
	// pending maps request ids to callers, subs maps subscription ids to event callbacks, and sessionOwners maps
	// attached flattened CDP session ids to the logical handle that created them on this shared pipe.
	pending          map[int64]chan cdpReply
	pendingAttach    map[int64]string
	attachingTargets map[string]int
	subs             map[int64]func(cdpEvent)
	sessionOwners    map[string]*cdpClient
	nextSubID        int64
	done             chan struct{}
	err              error
	guard            chan struct{}
}

func newManagedCDPPipe(r io.ReadCloser, w io.WriteCloser) *managedCDPPipe {
	p := &managedCDPPipe{
		r:                r,
		w:                w,
		pending:          map[int64]chan cdpReply{},
		pendingAttach:    map[int64]string{},
		attachingTargets: map[string]int{},
		subs:             map[int64]func(cdpEvent){},
		sessionOwners:    map[string]*cdpClient{},
		done:             make(chan struct{}),
		guard:            make(chan struct{}, 1),
	}
	if d, ok := w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		p.writeDead = d
	}
	go p.readLoop()
	return p
}

func readManagedCDPMessage(br *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		part, err := br.ReadSlice(0)
		out = append(out, part...)
		if len(out) > cdpWSReadLimit {
			return nil, errors.New("managed CDP pipe message too big")
		}
		if err == nil {
			return out[:len(out)-1], nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

func (p *managedCDPPipe) readLoop() {
	br := bufio.NewReaderSize(p.r, 1<<20)
	var readErr error
	for {
		var line []byte
		line, readErr = readManagedCDPMessage(br)
		if readErr != nil {
			break
		}
		var msg struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *cdpRPCError    `json:"error"`
			SessionID string          `json:"sessionId"`
		}
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		if msg.Method != "" {
			ev := cdpEvent{SessionID: msg.SessionID, Method: msg.Method, Params: msg.Params}
			p.mu.Lock()
			subs := make([]func(cdpEvent), 0, len(p.subs))
			for _, fn := range p.subs {
				subs = append(subs, fn)
			}
			p.mu.Unlock()
			for _, fn := range subs {
				fn(ev)
			}
			continue
		}
		p.mu.Lock()
		ch := p.pending[msg.ID]
		p.forgetLocked(msg.ID)
		p.mu.Unlock()
		if ch != nil {
			rep := cdpReply{result: msg.Result}
			if msg.Error != nil {
				rep.err = msg.Error
			}
			ch <- rep
		}
	}
	if readErr == io.EOF {
		readErr = errors.New("managed CDP pipe closed")
	}
	p.mu.Lock()
	p.err = readErr
	for id, ch := range p.pending {
		ch <- cdpReply{err: readErr}
		p.forgetLocked(id)
	}
	close(p.done)
	p.mu.Unlock()
}

func (p *managedCDPPipe) isDone() bool {
	if p == nil {
		return true
	}
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *managedCDPPipe) call(ctx context.Context, sessionID, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := p.nextID.Add(1)
	req := struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		Params    any    `json:"params,omitempty"`
		SessionID string `json:"sessionId,omitempty"`
	}{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	payload = append(payload, 0)
	attachTarget := ""
	if method == "Target.attachToTarget" {
		if m, ok := params.(map[string]any); ok {
			attachTarget, _ = m["targetId"].(string)
		}
	}
	ch := make(chan cdpReply, 1)
	p.mu.Lock()
	select {
	case <-p.done:
		err := p.err
		p.mu.Unlock()
		return err
	default:
	}
	p.pending[id] = ch
	if attachTarget != "" {
		p.pendingAttach[id] = attachTarget
		p.attachingTargets[attachTarget]++
	}
	p.mu.Unlock()

	p.writeMu.Lock()
	if p.writeDead != nil {
		_ = p.writeDead.SetWriteDeadline(time.Now().Add(5 * time.Second))
	}
	_, writeErr := p.w.Write(payload)
	if p.writeDead != nil {
		_ = p.writeDead.SetWriteDeadline(time.Time{})
	}
	p.writeMu.Unlock()
	if writeErr != nil {
		p.forget(id)
		// A timed-out or partial write can leave an unterminated frame on the shared pipe. Tear the transport down
		// so the exit watcher discards the browser and the next lease starts a fresh one instead of concatenating
		// requests onto a desynchronized stream.
		p.Close()
		return writeErr
	}
	select {
	case rep := <-ch:
		if rep.err != nil {
			return rep.err
		}
		if out != nil && len(rep.result) > 0 {
			return json.Unmarshal(rep.result, out)
		}
		return nil
	case <-ctx.Done():
		p.forget(id)
		return ctx.Err()
	}
}

func (p *managedCDPPipe) forgetLocked(id int64) {
	delete(p.pending, id)
	if targetID := p.pendingAttach[id]; targetID != "" {
		delete(p.pendingAttach, id)
		if n := p.attachingTargets[targetID]; n <= 1 {
			delete(p.attachingTargets, targetID)
		} else {
			p.attachingTargets[targetID] = n - 1
		}
	}
}

func (p *managedCDPPipe) forget(id int64) {
	p.mu.Lock()
	p.forgetLocked(id)
	p.mu.Unlock()
}

func (p *managedCDPPipe) attachInFlight(targetID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attachingTargets[targetID] > 0
}

func (p *managedCDPPipe) subscribe(fn func(cdpEvent)) (int64, func()) {
	p.mu.Lock()
	p.nextSubID++
	id := p.nextSubID
	p.subs[id] = fn
	p.mu.Unlock()
	var once sync.Once
	return id, func() {
		once.Do(func() {
			p.mu.Lock()
			delete(p.subs, id)
			p.mu.Unlock()
		})
	}
}

func (p *managedCDPPipe) claimSession(sessionID string, owner *cdpClient) {
	if sessionID == "" || owner == nil {
		return
	}
	p.mu.Lock()
	p.sessionOwners[sessionID] = owner
	p.mu.Unlock()
}

func (p *managedCDPPipe) ownsSession(sessionID string, owner *cdpClient) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionOwners[sessionID] == owner
}

func (p *managedCDPPipe) sessionOwner(sessionID string) *cdpClient {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionOwners[sessionID]
}

// takeSessions removes and returns every flattened CDP session owned by owner, sorted for deterministic
// Target.detachFromTarget ordering when a logical handle closes.
func (p *managedCDPPipe) takeSessions(owner *cdpClient) []string {
	p.mu.Lock()
	sids := make([]string, 0, len(p.sessionOwners))
	for sid, o := range p.sessionOwners {
		if o == owner {
			sids = append(sids, sid)
			delete(p.sessionOwners, sid)
		}
	}
	p.mu.Unlock()
	slices.Sort(sids)
	return sids
}

func (p *managedCDPPipe) acquireGuard(ctx context.Context) (func(), error) {
	select {
	case p.guard <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-p.guard }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
		return nil, errors.New("managed CDP pipe closed")
	}
}

// CloseWrite closes the parent's write end so the browser sees EOF on its CDP input and exits gracefully.
func (p *managedCDPPipe) CloseWrite() error {
	if p == nil {
		return nil
	}
	var err error
	p.writeOnce.Do(func() {
		if p.w != nil {
			err = p.w.Close()
		}
	})
	return err
}

// Close closes both parent pipe ends. It is shared-transport teardown for browser stop/exit or a failed shared
// write, never for a single logical client handle.
func (p *managedCDPPipe) Close() {
	if p == nil {
		return
	}
	_ = p.CloseWrite()
	p.readOnce.Do(func() {
		if p.r != nil {
			_ = p.r.Close()
		}
	})
}

func dialCDP(ctx context.Context, rawWSURL string, expectedPort int) (*cdpClient, error) {
	u, err := validateLoopbackWSURL(rawWSURL, expectedPort)
	if err != nil {
		return nil, err
	}
	hc := newLoopbackHTTPClient(0)
	conn, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: hc,
	})
	if err != nil {
		hc.CloseIdleConnections()
		return nil, fmt.Errorf("dial loopback CDP websocket: %w", err)
	}
	conn.SetReadLimit(cdpWSReadLimit)
	readCtx, readCancel := context.WithCancel(context.Background())
	c := &cdpClient{
		conn:       conn,
		httpClient: &httpClientCloser{closeIdle: hc.CloseIdleConnections},
		readCtx:    readCtx,
		readCancel: readCancel,
		pending:    map[int64]chan cdpReply{},
		subs:       map[int64]func(cdpEvent){},
		done:       make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func cdpConnect(ctx context.Context) (*cdpClient, cdpVersionInfo, error) {
	ep, configured, err := loadCDPEndpoint()
	if !configured {
		return nil, cdpVersionInfo{}, errors.New("Linux browser CDP is not configured: set PERSONA_BROWSER_CDP_PORT or PERSONA_BROWSER_CDP_URL to a loopback Chromium endpoint, or opt in to managed mode with PERSONA_BROWSER_MANAGED=1")
	}
	if err != nil {
		return nil, cdpVersionInfo{}, err
	}
	if ep.managed {
		lease, err := acquireManagedCDP(ctx, false)
		if err != nil {
			return nil, cdpVersionInfo{}, err
		}
		b := lease.b
		if b.pipe == nil {
			lease.Release()
			return nil, cdpVersionInfo{}, errors.New("managed Chromium CDP pipe is unavailable")
		}
		auth := b.proxy.Auth()
		client := &cdpClient{
			pipe:      b.pipe,
			subs:      map[int64]func(cdpEvent){},
			proxyAuth: &auth,
			release:   lease.Release,
		}
		client.tabGate = func(callCtx context.Context, fn func() error) error {
			return b.withTabSlot(callCtx, client, fn)
		}
		return client, b.version, nil
	}
	cfg := ep.cfg
	info, err := discoverCDP(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			invalidateCDPCache()
		}
		return nil, cdpVersionInfo{}, fmt.Errorf("reach loopback CDP at %s: %w", cfg.BaseURL, err)
	}
	client, err := dialCDP(ctx, info.WebSocketDebuggerURL, cfg.Port)
	if err != nil {
		if ctx.Err() == nil {
			invalidateCDPCache()
		}
		return nil, cdpVersionInfo{}, err
	}
	return client, info, nil
}

func (c *cdpClient) subscribe(fn func(cdpEvent)) func() {
	if c.pipe != nil {
		id, unsub := c.pipe.subscribe(fn)
		c.mu.Lock()
		if c.subs == nil {
			c.subs = map[int64]func(cdpEvent){}
		}
		c.subs[id] = fn
		c.mu.Unlock()
		return func() {
			c.mu.Lock()
			delete(c.subs, id)
			c.mu.Unlock()
			unsub()
		}
	}
	c.mu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.subs[id] = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.subs, id)
		c.mu.Unlock()
	}
}

func (c *cdpClient) claimManagedSession(sessionID string) {
	if c != nil && c.pipe != nil {
		c.pipe.claimSession(sessionID, c)
	}
}

func (c *cdpClient) ownsManagedSession(sessionID string) bool {
	if c == nil {
		return false
	}
	if c.pipe == nil {
		return true
	}
	return c.pipe.ownsSession(sessionID, c)
}

func (c *cdpClient) attachInFlight(targetID string) bool {
	if c == nil || c.pipe == nil || targetID == "" {
		return false
	}
	return c.pipe.attachInFlight(targetID)
}

func (c *cdpClient) sessionClaimed(sessionID string) bool {
	if c == nil || c.pipe == nil || sessionID == "" {
		return false
	}
	return c.pipe.sessionOwner(sessionID) != nil
}

func (c *cdpClient) acquireSiteGuard(ctx context.Context) (func(), error) {
	if c == nil || c.pipe == nil {
		return func() {}, nil
	}
	return c.pipe.acquireGuard(ctx)
}

func (c *cdpClient) readLoop() {
	var readErr error
	for {
		_, data, err := c.conn.Read(c.readCtx)
		if err != nil {
			readErr = err
			break
		}
		var msg struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     *cdpRPCError    `json:"error"`
			SessionID string          `json:"sessionId"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Method != "" {
			ev := cdpEvent{SessionID: msg.SessionID, Method: msg.Method, Params: msg.Params}
			c.mu.Lock()
			subs := make([]func(cdpEvent), 0, len(c.subs))
			for _, fn := range c.subs {
				subs = append(subs, fn)
			}
			c.mu.Unlock()
			for _, fn := range subs {
				fn(ev)
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			rep := cdpReply{result: msg.Result}
			if msg.Error != nil {
				rep.err = msg.Error
			}
			ch <- rep
		}
	}
	c.mu.Lock()
	if readErr == nil {
		readErr = errors.New("CDP websocket closed")
	}
	c.err = readErr
	for id, ch := range c.pending {
		ch <- cdpReply{err: readErr}
		delete(c.pending, id)
	}
	close(c.done)
	c.mu.Unlock()
}

func (c *cdpClient) call(ctx context.Context, sessionID, method string, params any, out any) error {
	if c.pipe != nil {
		return c.pipe.call(ctx, sessionID, method, params, out)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := c.nextID.Add(1)
	req := struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		Params    any    `json:"params,omitempty"`
		SessionID string `json:"sessionId,omitempty"`
	}{
		ID:        id,
		Method:    method,
		Params:    params,
		SessionID: sessionID,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ch := make(chan cdpReply, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		err := c.err
		c.mu.Unlock()
		return err
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	// Use an independent short write timeout bound to the connection lifetime (not the caller's cancellable ctx)
	// because coder/websocket terminates the underlying connection if a Write context is canceled mid-call, which
	// would break deferred cleanup RPCs such as Target.closeTarget after a script timeout.
	c.writeMu.Lock()
	wctx, wcancel := context.WithTimeout(c.readCtx, 5*time.Second)
	writeErr := c.conn.Write(wctx, websocket.MessageText, payload)
	wcancel()
	c.writeMu.Unlock()
	if writeErr != nil {
		c.forget(id)
		return writeErr
	}
	select {
	case rep := <-ch:
		if rep.err != nil {
			return rep.err
		}
		if out != nil && len(rep.result) > 0 {
			return json.Unmarshal(rep.result, out)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *cdpClient) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *cdpClient) close() {
	c.closeOnce.Do(func() {
		if c.pipe != nil {
			c.mu.Lock()
			ids := make([]int64, 0, len(c.subs))
			for id := range c.subs {
				ids = append(ids, id)
			}
			c.subs = nil
			c.mu.Unlock()
			for _, id := range ids {
				c.pipe.mu.Lock()
				delete(c.pipe.subs, id)
				c.pipe.mu.Unlock()
			}
			sessions := c.pipe.takeSessions(c)
			if len(sessions) > 0 {
				dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				for _, sid := range sessions {
					_ = c.pipe.call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid}, nil)
				}
				cancel()
			}
			if c.release != nil {
				c.release()
				c.release = nil
			}
			return
		}
		c.readCancel()
		_ = c.conn.CloseNow()
		<-c.done
		if c.httpClient != nil {
			c.httpClient.closeIdle()
		}
		if c.release != nil {
			c.release()
			c.release = nil
		}
	})
}
