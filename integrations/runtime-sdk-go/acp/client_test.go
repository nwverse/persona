package acp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/runtime-sdk-go/acp"
)

// pipePair wires a Client and an in-process fake ACP peer over two io.Pipes.
type pipePair struct {
	transport *acp.StreamTransport
	peerIn    *io.PipeReader
	peerOut   *io.PipeWriter

	closeCount atomic.Int32
}

func newPipePair(t *testing.T) *pipePair {
	t.Helper()
	clientToPeerR, clientToPeerW := io.Pipe()
	peerToClientR, peerToClientW := io.Pipe()
	pp := &pipePair{
		peerIn:  clientToPeerR,
		peerOut: peerToClientW,
	}
	pp.transport = acp.NewStreamTransport(peerToClientR, clientToPeerW, func() error {
		pp.closeCount.Add(1)
		_ = peerToClientR.Close()
		return nil
	})
	t.Cleanup(func() {
		_ = pp.transport.Close()
		_ = peerToClientW.Close()
		_ = clientToPeerR.Close()
	})
	return pp
}

type peerEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acp.RPCError   `json:"error,omitempty"`
}

func writePeerLine(t *testing.T, w io.Writer, mu *sync.Mutex, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal peer line: %v", err)
	}
	b = append(b, '\n')
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	if _, err := w.Write(b); err != nil {
		t.Fatalf("write peer line: %v", err)
	}
}

func TestInitializeNewSessionPromptAndNotifications(t *testing.T) {
	pp := newPipePair(t)

	var (
		notifyMu sync.Mutex
		updates  []acp.SessionUpdateParams
	)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			if method != acp.MethodSessionUpdate {
				return
			}
			var u acp.SessionUpdateParams
			if err := json.Unmarshal(params, &u); err == nil {
				notifyMu.Lock()
				updates = append(updates, u)
				notifyMu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		sc := bufio.NewScanner(pp.peerIn)
		var writeMu sync.Mutex
		for sc.Scan() {
			var req peerEnvelope
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			switch req.Method {
			case acp.MethodInitialize:
				var p acp.InitializeParams
				if err := json.Unmarshal(req.Params, &p); err != nil {
					t.Errorf("unmarshal initialize: %v", err)
					return
				}
				if p.ProtocolVersion != acp.ProtocolVersion {
					t.Errorf("protocolVersion = %d, want %d", p.ProtocolVersion, acp.ProtocolVersion)
				}
				res, _ := json.Marshal(acp.InitializeResult{
					ProtocolVersion: acp.ProtocolVersion,
					AgentInfo:       acp.AgentInfo{Name: "test-agent", Version: "1.0.0"},
				})
				writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result:  res,
				})
			case acp.MethodNewSession:
				var p acp.NewSessionParams
				if err := json.Unmarshal(req.Params, &p); err != nil {
					t.Errorf("unmarshal session/new: %v", err)
					return
				}
				if p.CWD != "/workspace/demo" {
					t.Errorf("cwd = %q, want /workspace/demo", p.CWD)
				}
				res, _ := json.Marshal(acp.NewSessionResult{
					SessionID: "sess-1",
					Modes:     &acp.ModesState{CurrentModeID: "default"},
				})
				writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result:  res,
				})
			case acp.MethodPrompt:
				// Emit two streaming notifications before finishing the prompt.
				for _, chunk := range []string{"Hello, ", "world!"} {
					content, _ := json.Marshal(acp.ContentBlock{Type: "text", Text: chunk})
					note, _ := json.Marshal(acp.SessionUpdateParams{
						SessionID: "sess-1",
						Update: acp.SessionUpdate{
							SessionUpdate: "agent_message_chunk",
							Content:       content,
						},
					})
					writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
						JSONRPC: "2.0",
						Method:  acp.MethodSessionUpdate,
						Params:  note,
					})
				}
				res, _ := json.Marshal(acp.PromptResult{
					StopReason: "end_turn",
					Usage:      &acp.PromptUsage{InputTokens: 10, OutputTokens: 4},
				})
				writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result:  res,
				})
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := client.Initialize(ctx, acp.InitializeParams{
		ClientInfo: &acp.ClientInfo{Name: "persona-test", Version: "0.1.0"},
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if initRes.ProtocolVersion != 1 || initRes.AgentInfo.Name != "test-agent" {
		t.Fatalf("unexpected InitializeResult: %+v", initRes)
	}

	sessRes, err := client.NewSession(ctx, acp.NewSessionParams{CWD: "/workspace/demo"})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if sessRes.SessionID != "sess-1" || sessRes.Modes == nil || sessRes.Modes.CurrentModeID != "default" {
		t.Fatalf("unexpected NewSessionResult: %+v", sessRes)
	}

	promptRes, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: "sess-1",
		Prompt:    []acp.ContentBlock{{Type: "text", Text: "say hello"}},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if promptRes.StopReason != "end_turn" || promptRes.Usage == nil || promptRes.Usage.OutputTokens != 4 {
		t.Fatalf("unexpected PromptResult: %+v", promptRes)
	}

	notifyMu.Lock()
	gotUpdates := append([]acp.SessionUpdateParams(nil), updates...)
	notifyMu.Unlock()
	if len(gotUpdates) != 2 {
		t.Fatalf("got %d updates, want 2", len(gotUpdates))
	}
	var assembled strings.Builder
	for _, u := range gotUpdates {
		var blk acp.ContentBlock
		if err := json.Unmarshal(u.Update.Content, &blk); err != nil {
			t.Fatalf("unmarshal content block: %v", err)
		}
		assembled.WriteString(blk.Text)
	}
	if assembled.String() != "Hello, world!" {
		t.Fatalf("streamed text = %q, want %q", assembled.String(), "Hello, world!")
	}

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if pp.closeCount.Load() != 1 {
		t.Fatalf("closer called %d times, want 1", pp.closeCount.Load())
	}
	<-peerDone
}

func TestInitializeRejectsUnsupportedProtocolVersion(t *testing.T) {
	pp := newPipePair(t)
	client, err := acp.NewClient(pp.transport, acp.Options{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Client-side guard when caller passes an unsupported version.
	if _, err := client.Initialize(context.Background(), acp.InitializeParams{ProtocolVersion: 2}); !errors.Is(err, acp.ErrProtocolVersion) {
		t.Fatalf("Initialize(v2) err = %v, want ErrProtocolVersion", err)
	}

	// Server-side mismatch: peer replies protocolVersion = 99.
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if sc.Scan() {
			var req peerEnvelope
			_ = json.Unmarshal(sc.Bytes(), &req)
			res, _ := json.Marshal(acp.InitializeResult{ProtocolVersion: 99})
			writePeerLine(t, pp.peerOut, nil, peerEnvelope{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  res,
			})
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Initialize(ctx, acp.InitializeParams{}); !errors.Is(err, acp.ErrProtocolVersion) {
		t.Fatalf("Initialize(peer v99) err = %v, want ErrProtocolVersion", err)
	}
}

func TestBidirectionalToolPermissionRequest(t *testing.T) {
	pp := newPipePair(t)

	var seenPermission atomic.Bool
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, *acp.RPCError) {
			if method != acp.MethodRequestPermission {
				return nil, &acp.RPCError{Code: acp.CodeMethodNotFound, Message: "unknown: " + method}
			}
			var p acp.RequestPermissionParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: err.Error()}
			}
			seenPermission.Store(true)
			if p.ToolCall.ToolCallID != "tc-1" || len(p.Options) == 0 {
				return nil, &acp.RPCError{Code: acp.CodeInvalidParams, Message: "missing toolCall or options"}
			}
			return acp.RequestPermissionResult{
				Outcome: acp.PermissionOutcome{
					Outcome:  "selected",
					OptionID: p.Options[0].OptionID,
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Peer receives session/prompt, pauses to send a bidirectional
	// session/request_permission back to the client, reads the client's
	// response, and then completes session/prompt.
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		var promptID json.RawMessage
		for sc.Scan() {
			var msg peerEnvelope
			if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
				continue
			}
			if msg.Method == acp.MethodPrompt {
				promptID = append(json.RawMessage(nil), msg.ID...)
				permParams, _ := json.Marshal(acp.RequestPermissionParams{
					SessionID: "sess-perm",
					ToolCall: acp.PermissionToolCall{
						ToolCallID: "tc-1",
						Title:      "Run shell command",
						Kind:       "execute",
					},
					Options: []acp.PermissionOption{
						{OptionID: "allow-once", Name: "Allow once", Kind: "allow_once"},
						{OptionID: "reject-once", Name: "Deny", Kind: "reject_once"},
					},
				})
				writePeerLine(t, pp.peerOut, nil, peerEnvelope{
					JSONRPC: "2.0",
					ID:      json.RawMessage(`"perm-req-1"`),
					Method:  acp.MethodRequestPermission,
					Params:  permParams,
				})
				continue
			}
			if string(msg.ID) == `"perm-req-1"` {
				var permRes acp.RequestPermissionResult
				if err := json.Unmarshal(msg.Result, &permRes); err != nil {
					t.Errorf("unmarshal permission result: %v", err)
					return
				}
				if permRes.Outcome.Outcome != "selected" || permRes.Outcome.OptionID != "allow-once" {
					t.Errorf("unexpected permission outcome: %+v", permRes)
					return
				}
				res, _ := json.Marshal(acp.PromptResult{StopReason: "end_turn"})
				writePeerLine(t, pp.peerOut, nil, peerEnvelope{
					JSONRPC: "2.0",
					ID:      promptID,
					Result:  res,
				})
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: "sess-perm",
		Prompt:    []acp.ContentBlock{{Type: "text", Text: "run ls"}},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if res.StopReason != "end_turn" || !seenPermission.Load() {
		t.Fatalf("res=%+v seenPermission=%v", res, seenPermission.Load())
	}
}

func TestCancelAndContextCancellation(t *testing.T) {
	pp := newPipePair(t)
	client, err := acp.NewClient(pp.transport, acp.Options{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	gotCancel := make(chan acp.CancelParams, 1)
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		for sc.Scan() {
			var msg peerEnvelope
			if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
				continue
			}
			if msg.Method == acp.MethodCancel {
				var cp acp.CancelParams
				if json.Unmarshal(msg.Params, &cp) == nil {
					gotCancel <- cp
				}
			}
			// Intentionally do not answer session/prompt so the caller's context cancels.
		}
	}()

	callCtx, callCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer callCancel()
	_, err = client.Prompt(callCtx, acp.PromptParams{
		SessionID: "sess-cancel",
		Prompt:    []acp.ContentBlock{{Type: "text", Text: "hang"}},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Prompt err = %v, want context.DeadlineExceeded", err)
	}

	if err := client.Cancel(context.Background(), acp.CancelParams{SessionID: "sess-cancel"}); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case cp := <-gotCancel:
		if cp.SessionID != "sess-cancel" {
			t.Fatalf("cancel sessionId = %q, want sess-cancel", cp.SessionID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for session/cancel notification")
	}
}

func TestMaxLineBytesProtection(t *testing.T) {
	pp := newPipePair(t)
	closedCh := make(chan error, 1)
	client, err := acp.NewClient(pp.transport, acp.Options{
		MaxLineBytes: 128,
		OnClose: func(err error) {
			closedCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Drain peerIn so Call write never blocks.
	go func() { _, _ = io.Copy(io.Discard, pp.peerIn) }()

	// Send a line larger than 128 bytes from the peer.
	go func() {
		oversized := fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"pad":"%s"}}`, strings.Repeat("a", 512))
		_, _ = pp.peerOut.Write([]byte(oversized + "\n"))
	}()

	select {
	case err := <-closedCh:
		if !errors.Is(err, acp.ErrLineTooLong) {
			t.Fatalf("OnClose err = %v, want ErrLineTooLong", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for oversized line rejection")
	}

	<-client.Done()
	if !errors.Is(client.Err(), acp.ErrLineTooLong) {
		t.Fatalf("client.Err() = %v, want ErrLineTooLong", client.Err())
	}
	// Subsequent calls must fail immediately with ErrClosed.
	if err := client.Call(context.Background(), "ping", nil, nil); !errors.Is(err, acp.ErrClosed) {
		t.Fatalf("Call after oversized close = %v, want ErrClosed", err)
	}
}

func TestPeerDisconnectUnblocksPendingCalls(t *testing.T) {
	pp := newPipePair(t)
	closedCh := make(chan error, 1)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnClose: func(err error) {
			closedCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Peer reads one request, then closes its stdout without responding.
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if sc.Scan() {
			_ = pp.peerOut.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = client.Call(ctx, "custom/slow", map[string]any{"k": "v"}, nil)
	if !errors.Is(err, acp.ErrClosed) {
		t.Fatalf("Call on peer disconnect = %v, want ErrClosed", err)
	}

	select {
	case closeErr := <-closedCh:
		if !errors.Is(closeErr, io.EOF) {
			t.Fatalf("OnClose err = %v, want io.EOF", closeErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}
}

func TestConcurrentCallsAndRPCErrorCorrelation(t *testing.T) {
	pp := newPipePair(t)
	client, err := acp.NewClient(pp.transport, acp.Options{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Peer echoes requests out-of-order and returns a JSON-RPC error for "fail".
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		var writeMu sync.Mutex
		var wg sync.WaitGroup
		for sc.Scan() {
			line := append([]byte(nil), sc.Bytes()...)
			wg.Add(1)
			go func() {
				defer wg.Done()
				var req peerEnvelope
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}
				var p struct {
					N int `json:"n"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if req.Method == "custom/fail" {
					writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
						JSONRPC: "2.0",
						ID:      req.ID,
						Error:   &acp.RPCError{Code: -32000, Message: "auth required"},
					})
					return
				}
				res, _ := json.Marshal(map[string]int{"echo": p.N})
				writePeerLine(t, pp.peerOut, &writeMu, peerEnvelope{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result:  res,
				})
			}()
		}
		wg.Wait()
	}()

	const workers = 24
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, workers+1)
	for i := range workers {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			var out struct {
				Echo int `json:"echo"`
			}
			if err := client.Call(ctx, "custom/echo", map[string]int{"n": n}, &out); err != nil {
				errCh <- fmt.Errorf("call %d: %w", n, err)
				return
			}
			if out.Echo != n {
				errCh <- fmt.Errorf("call %d: echo=%d", n, out.Echo)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := client.Call(ctx, "custom/fail", nil, nil)
		var re *acp.RPCError
		if !errors.As(err, &re) || re.Code != -32000 || re.Message != "auth required" {
			errCh <- fmt.Errorf("fail call: got %v", err)
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestNoRequestHandlerReturnsMethodNotFound(t *testing.T) {
	pp := newPipePair(t)
	client, err := acp.NewClient(pp.transport, acp.Options{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	gotResp := make(chan peerEnvelope, 1)
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if sc.Scan() {
			var resp peerEnvelope
			if err := json.Unmarshal(sc.Bytes(), &resp); err == nil {
				gotResp <- resp
			}
		}
	}()

	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`7`),
		Method:  "custom/unknown",
		Params:  json.RawMessage(`{}`),
	})

	select {
	case resp := <-gotResp:
		if string(bytes.TrimSpace(resp.ID)) != "7" || resp.Error == nil || resp.Error.Code != acp.CodeMethodNotFound {
			t.Fatalf("unexpected response: %+v", resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for method-not-found response")
	}
}
