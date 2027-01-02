// Package acp provides a domain-neutral, standard-library-only Agent Client
// Protocol (ACP) JSON-RPC 2.0 v1 transport and client for Go runtime
// integrations.
//
// It decouples line-delimited ACP JSON-RPC framing from any specific CLI
// subprocess so callers can attach any io.Reader / io.Writer pair — local stdio
// pipes, remote byte streams, or WebSocket adapters — through Transport.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

const (
	// ProtocolVersion is the ACP protocol version enforced by Initialize.
	ProtocolVersion = 1

	// DefaultMaxLineBytes is the default maximum length of one JSON-RPC line
	// received from an ACP peer (16 MiB).
	DefaultMaxLineBytes = 16 << 20

	// defaultMaxNotifyQueueLen and defaultMaxNotifyQueueBytes bound the
	// pending notification queue so a slow OnNotification callback applies
	// backpressure to the read loop instead of buffering unboundedly.
	defaultMaxNotifyQueueLen   = 256
	defaultMaxNotifyQueueBytes = DefaultMaxLineBytes

	// JSON-RPC 2.0 standard error codes.
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// ACP v1 JSON-RPC method names.
const (
	MethodInitialize        = "initialize"
	MethodNewSession        = "session/new"
	MethodLoadSession       = "session/load"
	MethodPrompt            = "session/prompt"
	MethodCancel            = "session/cancel"
	MethodSessionUpdate     = "session/update"
	MethodRequestPermission = "session/request_permission"
)

// Sentinel errors returned by Client operations.
var (
	// ErrClosed is returned when a call is attempted on or interrupted by a closed client.
	ErrClosed = errors.New("acp: client closed")
	// ErrLineTooLong is returned when an incoming JSON-RPC line exceeds the configured limit.
	ErrLineTooLong = errors.New("acp: line exceeds maximum length")
	// ErrProtocolVersion is returned when Initialize receives an unsupported protocolVersion.
	ErrProtocolVersion = errors.New("acp: unsupported protocol version")
)

// Transport abstracts the bidirectional byte stream carrying line-delimited
// ACP JSON-RPC 2.0 frames (for example, subprocess stdio pipes or a remote
// stream/WebSocket adapter).
type Transport interface {
	Reader() io.Reader
	Writer() io.Writer
	Close() error
}

// StreamTransport adapts an io.Reader, an io.WriteCloser, and an optional
// closer callback into a Transport.
type StreamTransport struct {
	r      io.Reader
	w      io.WriteCloser
	closer func() error

	closeOnce sync.Once
	closeErr  error
}

// NewStreamTransport constructs a Transport from r, w, and an optional closer
// callback. On Close, w (if non-nil) and closer (if non-nil) are each invoked
// at most once and any errors are joined.
func NewStreamTransport(r io.Reader, w io.WriteCloser, closer func() error) *StreamTransport {
	return &StreamTransport{
		r:      r,
		w:      w,
		closer: closer,
	}
}

// Reader returns the underlying byte reader.
func (t *StreamTransport) Reader() io.Reader {
	if t == nil {
		return nil
	}
	return t.r
}

// Writer returns the underlying byte writer.
func (t *StreamTransport) Writer() io.Writer {
	if t == nil {
		return nil
	}
	return t.w
}

// Close closes the underlying writer and optional closer callback once.
func (t *StreamTransport) Close() error {
	if t == nil {
		return nil
	}
	t.closeOnce.Do(func() {
		var errs []error
		if t.w != nil {
			if err := t.w.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if t.closer != nil {
			if err := t.closer(); err != nil {
				errs = append(errs, err)
			}
		}
		t.closeErr = errors.Join(errs...)
	})
	return t.closeErr
}

// RPCError represents a JSON-RPC 2.0 error object returned by or sent to an ACP peer.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements the error interface.
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// rpcMessage is the JSON-RPC 2.0 line envelope.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// NotificationHandler receives incoming JSON-RPC notifications (messages with a
// method and no id), such as session/update streaming events.
type NotificationHandler func(method string, params json.RawMessage)

// RequestHandler handles incoming bidirectional JSON-RPC requests from the peer
// (messages with both a method and an id), such as session/request_permission
// tool-approval requests. Returning a non-nil *RPCError sends a JSON-RPC error
// response; otherwise result is marshaled into the JSON-RPC result field.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

// Options configures a Client.
type Options struct {
	// MaxLineBytes bounds a single incoming JSON-RPC line. Zero or negative
	// values default to DefaultMaxLineBytes (16 MiB).
	MaxLineBytes int
	// OnNotification handles peer → client JSON-RPC notifications in arrival
	// order on a dedicated goroutine with bounded queuing (applying read-loop
	// backpressure when full), so callbacks may safely call Client.Close
	// without deadlocking the read loop.
	OnNotification NotificationHandler
	// OnRequest handles peer → client bidirectional JSON-RPC requests. Each
	// incoming request starts after any earlier notifications have completed
	// and runs in its own goroutine so waiting on user approval never blocks
	// reading subsequent notifications or responses.
	OnRequest RequestHandler
	// OnClose is invoked once after the read loop exits and any queued
	// notifications have completed, with the terminal error (io.EOF on clean
	// peer close, ErrClosed on local Close, or the read/line error). Because it
	// runs after Done is closed, OnClose may safely call Client.Close.
	OnClose func(err error)
}

type notifyItem struct {
	method  string
	params  json.RawMessage
	barrier chan struct{}
}

// Client is a concurrency-safe, line-delimited JSON-RPC 2.0 client for ACP v1.
type Client struct {
	transport    Transport
	maxLineBytes int
	onNotify     NotificationHandler
	onRequest    RequestHandler
	onClose      func(err error)

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	nextID  atomic.Int64

	transportCloseOnce sync.Once
	transportCloseErr  error

	mu         sync.Mutex
	pending    map[int64]chan rpcMessage
	closed     bool
	closeErr   error
	closing    chan struct{}
	done       chan struct{}
	handlersWG sync.WaitGroup

	hasCallbacks bool
	notifyMu     sync.Mutex
	notifyCond   *sync.Cond
	notifyQueue  []notifyItem
	notifyBytes  int
	notifyBusy   bool
	notifyClosed bool
	notifyDrop   bool
}

// NewClient attaches a Client to transport and starts its background read loop.
// Call Close when done to release transport and goroutine resources.
func NewClient(transport Transport, opts Options) (*Client, error) {
	if transport == nil {
		return nil, errors.New("acp: transport is required")
	}
	if transport.Reader() == nil || transport.Writer() == nil {
		return nil, errors.New("acp: transport reader and writer are required")
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{
		transport:    transport,
		maxLineBytes: maxLine,
		onNotify:     opts.OnNotification,
		onRequest:    opts.OnRequest,
		onClose:      opts.OnClose,
		ctx:          ctx,
		cancel:       cancel,
		pending:      make(map[int64]chan rpcMessage),
		closing:      make(chan struct{}),
		done:         make(chan struct{}),
		hasCallbacks: opts.OnNotification != nil || opts.OnClose != nil,
	}
	if c.hasCallbacks {
		c.notifyCond = sync.NewCond(&c.notifyMu)
		go c.callbackLoop()
	}
	go c.readLoop()
	return c, nil
}

// Done returns a channel that is closed after the client's read loop exits and
// all in-flight Call waiters have been unblocked.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Err returns the terminal close error once Done is closed, or nil while open.
func (c *Client) Err() error {
	if c == nil {
		return ErrClosed
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

// Close closes the underlying transport, cancels in-flight bidirectional request
// handlers, unblocks pending Call waiters, and waits for the read loop and
// request handler goroutines to exit. Close is safe to call multiple times and
// from inside OnNotification or OnClose callbacks.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	if c.markClosed(ErrClosed) {
		c.dropPendingNotifications()
	}
	c.cancel()
	c.transportCloseOnce.Do(func() {
		c.transportCloseErr = c.transport.Close()
	})
	<-c.done
	c.handlersWG.Wait()
	return c.transportCloseErr
}

func (c *Client) markClosed(err error) bool {
	if err == nil {
		err = ErrClosed
	}
	c.mu.Lock()
	first := !c.closed
	if first {
		c.closed = true
		c.closeErr = err
		close(c.closing)
		for id, ch := range c.pending {
			delete(c.pending, id)
			close(ch)
		}
	}
	c.mu.Unlock()
	return first
}

func (c *Client) isClosed() bool {
	select {
	case <-c.closing:
		return true
	default:
		return false
	}
}

func (c *Client) readLoop() {
	br := bufio.NewReaderSize(c.transport.Reader(), min(64<<10, max(4096, c.maxLineBytes)))
	var termErr error
	for {
		if c.isClosed() {
			termErr = ErrClosed
			break
		}
		line, err := readLineLimited(br, c.maxLineBytes)
		if err != nil {
			termErr = err
			break
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(trimmed, &msg); err != nil {
			continue
		}
		c.dispatch(msg)
	}

	c.markClosed(termErr)
	c.cancel()
	c.finishCallbacks()
	close(c.done)
}

func readLineLimited(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, fmt.Errorf("%w (%d bytes)", ErrLineTooLong, limit)
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(buf) > 0 {
			return buf, nil
		}
		return nil, err
	}
}

func (c *Client) dispatch(msg rpcMessage) {
	hasID := len(msg.ID) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"
	switch {
	case msg.Method != "" && hasID:
		c.waitNotificationsDrained()
		c.startRequest(msg)
	case msg.Method != "":
		if c.onNotify != nil {
			params := msg.Params
			if len(params) == 0 {
				params = json.RawMessage(`{}`)
			}
			c.enqueueNotification(msg.Method, params)
		}
	case hasID:
		var id int64
		if json.Unmarshal(msg.ID, &id) != nil {
			return
		}
		c.waitNotificationsDrained()
		c.mu.Lock()
		ch, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		if ok {
			ch <- msg
		}
	}
}

func notifyItemBytes(method string, params json.RawMessage) int {
	return len(method) + len(params)
}

func (c *Client) notifyQueueFull(itemBytes int) bool {
	if len(c.notifyQueue) == 0 {
		return false
	}
	return len(c.notifyQueue) >= defaultMaxNotifyQueueLen || c.notifyBytes+itemBytes > defaultMaxNotifyQueueBytes
}

func (c *Client) enqueueNotification(method string, params json.RawMessage) {
	itemBytes := notifyItemBytes(method, params)
	c.notifyMu.Lock()
	for !c.notifyClosed && !c.notifyDrop && c.notifyQueueFull(itemBytes) {
		c.notifyCond.Wait()
	}
	if !c.notifyClosed && !c.notifyDrop {
		c.notifyQueue = append(c.notifyQueue, notifyItem{method: method, params: params})
		c.notifyBytes += itemBytes
		c.notifyCond.Broadcast()
	}
	c.notifyMu.Unlock()
}

func (c *Client) dropPendingNotifications() {
	if !c.hasCallbacks {
		return
	}
	c.notifyMu.Lock()
	c.notifyDrop = true
	for _, item := range c.notifyQueue {
		if item.barrier != nil {
			close(item.barrier)
		}
	}
	c.notifyQueue = nil
	c.notifyBytes = 0
	c.notifyCond.Broadcast()
	c.notifyMu.Unlock()
}

func (c *Client) waitNotificationsDrained() {
	if c.onNotify == nil {
		return
	}
	c.notifyMu.Lock()
	if (len(c.notifyQueue) == 0 && !c.notifyBusy) || c.notifyDrop || c.notifyClosed {
		c.notifyMu.Unlock()
		return
	}
	barrier := make(chan struct{})
	c.notifyQueue = append(c.notifyQueue, notifyItem{barrier: barrier})
	c.notifyCond.Broadcast()
	c.notifyMu.Unlock()

	select {
	case <-barrier:
	case <-c.closing:
	}
}

func (c *Client) finishCallbacks() {
	if !c.hasCallbacks {
		return
	}
	c.notifyMu.Lock()
	c.notifyClosed = true
	c.notifyCond.Broadcast()
	c.notifyMu.Unlock()
}

func (c *Client) callbackLoop() {
	c.notifyMu.Lock()
	for {
		c.notifyBusy = false
		for len(c.notifyQueue) == 0 && !c.notifyClosed {
			c.notifyCond.Wait()
		}
		if len(c.notifyQueue) == 0 && c.notifyClosed {
			c.notifyMu.Unlock()
			break
		}
		item := c.notifyQueue[0]
		c.notifyQueue[0] = notifyItem{}
		c.notifyQueue = c.notifyQueue[1:]
		if len(c.notifyQueue) == 0 {
			c.notifyQueue = nil
		}
		if item.barrier == nil {
			c.notifyBytes -= notifyItemBytes(item.method, item.params)
		}
		c.notifyCond.Broadcast()
		drop := c.notifyDrop
		if item.barrier == nil && !drop && c.onNotify != nil {
			c.notifyBusy = true
		}
		c.notifyMu.Unlock()

		if item.barrier != nil {
			close(item.barrier)
		} else if !drop && c.onNotify != nil {
			c.onNotify(item.method, item.params)
		}

		c.notifyMu.Lock()
	}

	if c.onClose != nil {
		<-c.done
		c.onClose(c.Err())
	}
}

func (c *Client) startRequest(msg rpcMessage) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.handlersWG.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.handlersWG.Done()
		c.handleRequest(msg)
	}()
}

func (c *Client) handleRequest(msg rpcMessage) {
	resp := rpcMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
	}
	if c.onRequest == nil {
		resp.Error = &RPCError{
			Code:    CodeMethodNotFound,
			Message: "method not found: " + msg.Method,
		}
		_ = c.writeMessage(resp)
		return
	}
	params := msg.Params
	if len(params) == 0 {
		params = json.RawMessage(`{}`)
	}
	res, rpcErr := c.onRequest(c.ctx, msg.Method, params)
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		raw, err := json.Marshal(res)
		if err != nil {
			resp.Error = &RPCError{Code: CodeInternalError, Message: err.Error()}
		} else {
			resp.Result = raw
		}
	}
	_ = c.writeMessage(resp)
}

func (c *Client) writeMessage(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.transport.Writer().Write(raw)
	return err
}

// Call sends a JSON-RPC 2.0 request and waits for the correlated response or
// context cancellation. If result is non-nil and the peer returns a non-empty
// result payload, it is JSON-unmarshaled into result.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	if c == nil {
		return ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if method == "" {
		return errors.New("acp: method is required")
	}

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("acp: marshal %s params: %w", method, err)
		}
		rawParams = b
	}

	id := c.nextID.Add(1)
	ch := make(chan rpcMessage, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	c.pending[id] = ch
	c.mu.Unlock()

	idBytes, _ := json.Marshal(id)
	req := rpcMessage{
		JSONRPC: "2.0",
		ID:      idBytes,
		Method:  method,
		Params:  rawParams,
	}
	if err := c.writeMessage(req); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("acp: write %s: %w", method, err)
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			return fmt.Errorf("%w: %v", ErrClosed, c.Err())
		}
		if msg.Error != nil {
			return msg.Error
		}
		if result != nil && len(msg.Result) > 0 && string(bytes.TrimSpace(msg.Result)) != "null" {
			if err := json.Unmarshal(msg.Result, result); err != nil {
				return fmt.Errorf("acp: unmarshal %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Notify sends a one-way JSON-RPC 2.0 notification (no id, no response).
func (c *Client) Notify(method string, params any) error {
	if c == nil {
		return ErrClosed
	}
	if method == "" {
		return errors.New("acp: method is required")
	}
	c.mu.Lock()
	closed := c.closed
	closeErr := c.closeErr
	c.mu.Unlock()
	if closed {
		return fmt.Errorf("%w: %v", ErrClosed, closeErr)
	}
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("acp: marshal %s params: %w", method, err)
		}
		rawParams = b
	}
	return c.writeMessage(rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
}

// Initialize performs the ACP v1 initialize handshake and validates that the
// peer answers with ProtocolVersion (1). If params.ProtocolVersion is zero, it
// defaults to ProtocolVersion.
func (c *Client) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	if params.ProtocolVersion == 0 {
		params.ProtocolVersion = ProtocolVersion
	} else if params.ProtocolVersion != ProtocolVersion {
		return InitializeResult{}, fmt.Errorf("%w: requested %d, want %d", ErrProtocolVersion, params.ProtocolVersion, ProtocolVersion)
	}
	var res InitializeResult
	if err := c.Call(ctx, MethodInitialize, params, &res); err != nil {
		return InitializeResult{}, err
	}
	if res.ProtocolVersion != ProtocolVersion {
		return InitializeResult{}, fmt.Errorf("%w: peer returned %d, want %d", ErrProtocolVersion, res.ProtocolVersion, ProtocolVersion)
	}
	return res, nil
}

// NewSession calls ACP session/new to create a new agent session.
func (c *Client) NewSession(ctx context.Context, params NewSessionParams) (NewSessionResult, error) {
	var res NewSessionResult
	if err := c.Call(ctx, MethodNewSession, params, &res); err != nil {
		return NewSessionResult{}, err
	}
	return res, nil
}

// Prompt calls ACP session/prompt to run a prompt turn on an existing session.
func (c *Client) Prompt(ctx context.Context, params PromptParams) (PromptResult, error) {
	var res PromptResult
	if err := c.Call(ctx, MethodPrompt, params, &res); err != nil {
		return PromptResult{}, err
	}
	return res, nil
}

// Cancel calls ACP session/cancel to request cancellation of an active turn.
// Cancel sends a JSON-RPC notification per the ACP v1 specification, checking
// ctx before writing.
func (c *Client) Cancel(ctx context.Context, params CancelParams) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return c.Notify(MethodCancel, params)
}
