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

func TestConfigValueJSONAndSessionPayloads(t *testing.T) {
	// Direct JSON round-trip and accessor coverage for string, boolean, and null values.
	strVal := acp.StringConfigValue("high")
	if !strVal.IsString() || strVal.IsBool() || strVal.IsZero() {
		t.Fatalf("unexpected flags for string value: %+v", strVal)
	}
	if s, ok := strVal.StringValue(); !ok || s != "high" || strVal.String() != "high" {
		t.Fatalf("StringValue = (%q, %v), String = %q", s, ok, strVal.String())
	}
	if _, ok := strVal.Bool(); ok {
		t.Fatal("string value unexpectedly reported Bool ok=true")
	}
	if raw, err := json.Marshal(strVal); err != nil || string(raw) != `"high"` {
		t.Fatalf("Marshal(strVal) = (%s, %v)", raw, err)
	}

	emptyStr := acp.StringConfigValue("")
	if !emptyStr.IsString() || emptyStr.IsZero() {
		t.Fatalf("empty string should remain set and typed as string")
	}
	if raw, err := json.Marshal(emptyStr); err != nil || string(raw) != `""` {
		t.Fatalf("Marshal(emptyStr) = (%s, %v)", raw, err)
	}

	for _, want := range []bool{true, false} {
		bv := acp.BoolConfigValue(want)
		if !bv.IsBool() || bv.IsString() || bv.IsZero() {
			t.Fatalf("unexpected flags for bool(%v): %+v", want, bv)
		}
		if got, ok := bv.Bool(); !ok || got != want {
			t.Fatalf("Bool() = (%v, %v), want (%v, true)", got, ok, want)
		}
		if _, ok := bv.StringValue(); ok {
			t.Fatal("bool value unexpectedly reported StringValue ok=true")
		}
		wantJSON := fmt.Sprintf("%t", want)
		if bv.String() != wantJSON {
			t.Fatalf("String() = %q, want %q", bv.String(), wantJSON)
		}
		if raw, err := json.Marshal(bv); err != nil || string(raw) != wantJSON {
			t.Fatalf("Marshal(bool(%v)) = (%s, %v), want %s", want, raw, err, wantJSON)
		}
	}

	var zeroVal acp.ConfigValue
	if !zeroVal.IsZero() || zeroVal.IsBool() || zeroVal.IsString() || zeroVal.String() != "" {
		t.Fatalf("unexpected zero value state: %+v", zeroVal)
	}
	if raw, err := json.Marshal(zeroVal); err != nil || string(raw) != "null" {
		t.Fatalf("Marshal(zeroVal) = (%s, %v), want null", raw, err)
	}

	// Re-unmarshaling into the same value must cleanly overwrite prior kind.
	var reused acp.ConfigValue
	if err := json.Unmarshal([]byte(`true`), &reused); err != nil {
		t.Fatalf("unmarshal true: %v", err)
	}
	if b, ok := reused.Bool(); !ok || !b {
		t.Fatalf("after true: Bool = (%v, %v)", b, ok)
	}
	if err := json.Unmarshal([]byte(`"medium"`), &reused); err != nil {
		t.Fatalf("unmarshal string: %v", err)
	}
	if s, ok := reused.StringValue(); !ok || s != "medium" || reused.IsBool() {
		t.Fatalf("after string: (%q, %v), isBool=%v", s, ok, reused.IsBool())
	}
	if err := json.Unmarshal([]byte(`null`), &reused); err != nil {
		t.Fatalf("unmarshal null: %v", err)
	}
	if !reused.IsZero() {
		t.Fatal("after null: expected IsZero() == true")
	}

	for _, bad := range []string{`123`, `{}`, `[]`} {
		var dst acp.ConfigValue
		if err := json.Unmarshal([]byte(bad), &dst); err == nil {
			t.Fatalf("Unmarshal(%s) succeeded unexpectedly", bad)
		}
	}

	// Verify existing ConfigOptionValue remains compatible for ConfigOption.Options.
	opt := acp.ConfigOption{
		ID:           "mode",
		Name:         "Mode",
		Type:         "select",
		CurrentValue: acp.StringConfigValue("fast"),
		Options: []acp.ConfigOptionValue{
			{Value: "fast", Name: "Fast"},
			{Value: "accurate", Name: "Accurate"},
		},
	}
	optJSON, err := json.Marshal(opt)
	if err != nil {
		t.Fatalf("Marshal ConfigOption: %v", err)
	}
	var optDecoded acp.ConfigOption
	if err := json.Unmarshal(optJSON, &optDecoded); err != nil {
		t.Fatalf("Unmarshal ConfigOption: %v", err)
	}
	if s, ok := optDecoded.CurrentValue.StringValue(); !ok || s != "fast" || len(optDecoded.Options) != 2 || optDecoded.Options[0].Value != "fast" {
		t.Fatalf("round-tripped ConfigOption = %+v", optDecoded)
	}

	// End-to-end session/new and config_option_update with boolean + select config options.
	pp := newPipePair(t)
	updateCh := make(chan acp.SessionUpdateParams, 1)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			if method != acp.MethodSessionUpdate {
				return
			}
			var u acp.SessionUpdateParams
			if err := json.Unmarshal(params, &u); err == nil && u.Update.SessionUpdate == "config_option_update" {
				updateCh <- u
			}
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if !sc.Scan() {
			return
		}
		var req peerEnvelope
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		newRes := json.RawMessage(`{
			"sessionId": "sess-cfg",
			"configOptions": [
				{
					"id": "thought_level",
					"name": "Thought level",
					"category": "thought_level",
					"type": "select",
					"currentValue": "high",
					"options": [
						{"value": "low", "name": "Low"},
						{"value": "high", "name": "High"}
					]
				},
				{
					"id": "fast_mode",
					"name": "Fast mode",
					"type": "boolean",
					"currentValue": false
				}
			]
		}`)
		writePeerLine(t, pp.peerOut, nil, peerEnvelope{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  newRes,
		})
		updatePayload := json.RawMessage(`{
			"sessionId": "sess-cfg",
			"update": {
				"sessionUpdate": "config_option_update",
				"configOptions": [
					{
						"id": "fast_mode",
						"name": "Fast mode",
						"type": "boolean",
						"currentValue": true
					}
				]
			}
		}`)
		writePeerLine(t, pp.peerOut, nil, peerEnvelope{
			JSONRPC: "2.0",
			Method:  acp.MethodSessionUpdate,
			Params:  updatePayload,
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sessRes, err := client.NewSession(ctx, acp.NewSessionParams{CWD: "/workspace"})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if len(sessRes.ConfigOptions) != 2 {
		t.Fatalf("len(ConfigOptions) = %d, want 2", len(sessRes.ConfigOptions))
	}
	if s, ok := sessRes.ConfigOptions[0].CurrentValue.StringValue(); !ok || s != "high" || len(sessRes.ConfigOptions[0].Options) != 2 {
		t.Fatalf("unexpected select option: %+v", sessRes.ConfigOptions[0])
	}
	if b, ok := sessRes.ConfigOptions[1].CurrentValue.Bool(); !ok || b {
		t.Fatalf("unexpected boolean option in session/new: %+v", sessRes.ConfigOptions[1])
	}

	select {
	case u := <-updateCh:
		if len(u.Update.ConfigOptions) != 1 {
			t.Fatalf("len(update ConfigOptions) = %d, want 1", len(u.Update.ConfigOptions))
		}
		if b, ok := u.Update.ConfigOptions[0].CurrentValue.Bool(); !ok || !b {
			t.Fatalf("unexpected boolean option in config_option_update: %+v", u.Update.ConfigOptions[0])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for config_option_update")
	}
}

func TestContentBlockResourceLinkName(t *testing.T) {
	link := acp.ContentBlock{
		Type:     "resource_link",
		URI:      "file:///workspace/README.md",
		Name:     "README.md",
		MimeType: "text/markdown",
	}
	raw, err := json.Marshal(link)
	if err != nil {
		t.Fatalf("Marshal resource_link: %v", err)
	}
	if !strings.Contains(string(raw), `"name":"README.md"`) {
		t.Fatalf("marshaled resource_link missing name: %s", raw)
	}
	var decoded acp.ContentBlock
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal resource_link: %v", err)
	}
	if decoded.Type != "resource_link" || decoded.URI != link.URI || decoded.Name != link.Name || decoded.MimeType != link.MimeType {
		t.Fatalf("decoded resource_link = %+v, want %+v", decoded, link)
	}

	textRaw, err := json.Marshal(acp.ContentBlock{Type: "text", Text: "hello"})
	if err != nil {
		t.Fatalf("Marshal text block: %v", err)
	}
	if strings.Contains(string(textRaw), `"name"`) {
		t.Fatalf("text block unexpectedly serialized empty name: %s", textRaw)
	}

	// Verify resource_link Name travels cleanly through Client.Prompt.
	pp := newPipePair(t)
	client, err := acp.NewClient(pp.transport, acp.Options{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	gotBlock := make(chan acp.ContentBlock, 1)
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if !sc.Scan() {
			return
		}
		var req peerEnvelope
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		var p acp.PromptParams
		if err := json.Unmarshal(req.Params, &p); err == nil && len(p.Prompt) == 1 {
			gotBlock <- p.Prompt[0]
		}
		res, _ := json.Marshal(acp.PromptResult{StopReason: "end_turn"})
		writePeerLine(t, pp.peerOut, nil, peerEnvelope{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: "sess-link",
		Prompt:    []acp.ContentBlock{link},
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	select {
	case got := <-gotBlock:
		if got.Type != "resource_link" || got.URI != link.URI || got.Name != link.Name || got.MimeType != link.MimeType {
			t.Fatalf("peer got block %+v, want %+v", got, link)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer prompt block")
	}
}

func TestCloseInsideOnNotificationDoesNotDeadlock(t *testing.T) {
	pp := newPipePair(t)

	var (
		client      *acp.Client
		notifyCount atomic.Int32
		onCloseCnt  atomic.Int32
	)
	closeReturned := make(chan error, 1)
	onCloseCh := make(chan error, 1)

	var err error
	client, err = acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			if notifyCount.Add(1) == 1 {
				closeReturned <- client.Close()
			}
		},
		OnClose: func(err error) {
			onCloseCnt.Add(1)
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Peer answers a prompt with two notifications followed immediately by the
	// response so readLoop also exercises its notification-drain wait while
	// OnNotification calls Close().
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if !sc.Scan() {
			return
		}
		var req peerEnvelope
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		for i := range 2 {
			note, _ := json.Marshal(map[string]int{"seq": i})
			b, _ := json.Marshal(peerEnvelope{
				JSONRPC: "2.0",
				Method:  acp.MethodSessionUpdate,
				Params:  note,
			})
			if _, err := pp.peerOut.Write(append(b, '\n')); err != nil {
				return
			}
		}
		res, _ := json.Marshal(acp.PromptResult{StopReason: "end_turn"})
		b, _ := json.Marshal(peerEnvelope{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
		_, _ = pp.peerOut.Write(append(b, '\n'))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, callErr := client.Prompt(ctx, acp.PromptParams{
		SessionID: "sess-deadlock-notify",
		Prompt:    []acp.ContentBlock{{Type: "text", Text: "trigger"}},
	})
	if !errors.Is(callErr, acp.ErrClosed) {
		t.Fatalf("Prompt err = %v, want ErrClosed", callErr)
	}

	select {
	case err := <-closeReturned:
		if err != nil {
			t.Fatalf("Close inside OnNotification returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock: Close inside OnNotification did not return")
	}

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, acp.ErrClosed) {
			t.Fatalf("OnClose err = %v, want ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose after Close inside OnNotification")
	}

	if notifyCount.Load() != 1 {
		t.Fatalf("OnNotification called %d times after Close, want 1", notifyCount.Load())
	}
	if onCloseCnt.Load() != 1 {
		t.Fatalf("OnClose called %d times, want 1", onCloseCnt.Load())
	}
	if pp.closeCount.Load() != 1 {
		t.Fatalf("transport closer called %d times, want 1", pp.closeCount.Load())
	}
}

func TestCloseInsideOnCloseDoesNotDeadlock(t *testing.T) {
	pp := newPipePair(t)

	var (
		client     *acp.Client
		onCloseCnt atomic.Int32
	)
	closeReturned := make(chan error, 1)
	doneAlreadyClosed := make(chan bool, 1)

	var err error
	client, err = acp.NewClient(pp.transport, acp.Options{
		OnClose: func(closeErr error) {
			onCloseCnt.Add(1)
			select {
			case <-client.Done():
				doneAlreadyClosed <- true
			default:
				doneAlreadyClosed <- false
			}
			closeReturned <- client.Close()
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Peer disconnects cleanly with EOF to trigger OnClose.
	_ = pp.peerOut.Close()

	select {
	case closed := <-doneAlreadyClosed:
		if !closed {
			t.Fatal("expected client.Done() to be closed before OnClose runs")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	select {
	case err := <-closeReturned:
		if err != nil {
			t.Fatalf("Close inside OnClose returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock: Close inside OnClose did not return")
	}

	if !errors.Is(client.Err(), io.EOF) {
		t.Fatalf("client.Err() = %v, want io.EOF", client.Err())
	}
	if onCloseCnt.Load() != 1 {
		t.Fatalf("OnClose called %d times, want 1", onCloseCnt.Load())
	}
	if pp.closeCount.Load() != 1 {
		t.Fatalf("transport closer called %d times, want 1", pp.closeCount.Load())
	}
}

func TestNotificationsOrderedBeforePromptAndOnClose(t *testing.T) {
	pp := newPipePair(t)

	const prePromptCount = 40
	const postPromptCount = 10

	var (
		mu         sync.Mutex
		seqs       []int
		onCloseLen int
	)
	onCloseCh := make(chan error, 1)

	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			var p struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(params, &p); err == nil {
				mu.Lock()
				seqs = append(seqs, p.Seq)
				mu.Unlock()
			}
		},
		OnClose: func(err error) {
			mu.Lock()
			onCloseLen = len(seqs)
			mu.Unlock()
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if !sc.Scan() {
			return
		}
		var req peerEnvelope
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		for i := range prePromptCount {
			note, _ := json.Marshal(map[string]int{"seq": i})
			writePeerLine(t, pp.peerOut, nil, peerEnvelope{
				JSONRPC: "2.0",
				Method:  acp.MethodSessionUpdate,
				Params:  note,
			})
		}
		res, _ := json.Marshal(acp.PromptResult{StopReason: "end_turn"})
		writePeerLine(t, pp.peerOut, nil, peerEnvelope{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
		for i := prePromptCount; i < prePromptCount+postPromptCount; i++ {
			note, _ := json.Marshal(map[string]int{"seq": i})
			writePeerLine(t, pp.peerOut, nil, peerEnvelope{
				JSONRPC: "2.0",
				Method:  acp.MethodSessionUpdate,
				Params:  note,
			})
		}
		_ = pp.peerOut.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Prompt(ctx, acp.PromptParams{
		SessionID: "sess-order",
		Prompt:    []acp.ContentBlock{{Type: "text", Text: "stream"}},
	}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	mu.Lock()
	gotAtPrompt := append([]int(nil), seqs...)
	mu.Unlock()
	if len(gotAtPrompt) < prePromptCount {
		t.Fatalf("received %d notifications before Prompt returned, want at least %d", len(gotAtPrompt), prePromptCount)
	}
	for i := range prePromptCount {
		if gotAtPrompt[i] != i {
			t.Fatalf("notification[%d] = %d, want %d", i, gotAtPrompt[i], i)
		}
	}

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("OnClose err = %v, want io.EOF", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	mu.Lock()
	total := append([]int(nil), seqs...)
	seenAtClose := onCloseLen
	mu.Unlock()
	wantTotal := prePromptCount + postPromptCount
	if seenAtClose != wantTotal || len(total) != wantTotal {
		t.Fatalf("seenAtClose=%d len(total)=%d, want %d", seenAtClose, len(total), wantTotal)
	}
	for i := range wantTotal {
		if total[i] != i {
			t.Fatalf("final notification[%d] = %d, want %d", i, total[i], i)
		}
	}
}

func TestPeerEOFThenCloseDrainsQueuedNotifications(t *testing.T) {
	pp := newPipePair(t)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	onCloseCh := make(chan error, 1)

	var (
		mu   sync.Mutex
		seqs []int
	)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			var p struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return
			}
			if p.Seq == 1 {
				close(firstStarted)
				<-releaseFirst
			}
			mu.Lock()
			seqs = append(seqs, p.Seq)
			mu.Unlock()
		},
		OnClose: func(err error) {
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// 1. Send notification 1 and pause inside its callback.
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"seq":1}`),
	})
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first notification to start")
	}

	// 2. Enqueue notification 2 while notification 1 is paused, then send peer EOF.
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"seq":2}`),
	})
	_ = pp.peerOut.Close()

	// 3. Wait for readLoop to finish on EOF, then call Close() to clean up.
	select {
	case <-client.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for client.Done() after peer EOF")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close after peer EOF: %v", err)
	}

	// 4. Unblock notification 1; queued notification 2 must still be delivered
	//    in order before OnClose(io.EOF) fires.
	close(releaseFirst)

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("OnClose err = %v, want io.EOF", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	mu.Lock()
	got := append([]int(nil), seqs...)
	mu.Unlock()
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("delivered notifications = %v, want [1 2]", got)
	}
}

func TestNotificationsOrderedBeforeIncomingRequest(t *testing.T) {
	pp := newPipePair(t)

	const preCount = 5
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	reqStarted := make(chan []int, 1)
	releaseReq := make(chan struct{})
	postReceived := make(chan int, 1)

	var (
		mu   sync.Mutex
		seqs []int
	)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			var p struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return
			}
			if p.Seq == 0 {
				close(firstStarted)
				<-releaseFirst
			}
			mu.Lock()
			seqs = append(seqs, p.Seq)
			mu.Unlock()
			if p.Seq == preCount {
				postReceived <- p.Seq
			}
		},
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, *acp.RPCError) {
			mu.Lock()
			snap := append([]int(nil), seqs...)
			mu.Unlock()
			reqStarted <- snap
			<-releaseReq
			return acp.RequestPermissionResult{
				Outcome: acp.PermissionOutcome{Outcome: "selected", OptionID: "allow"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	// Read peer response to the incoming request so client write never blocks.
	peerRespCh := make(chan peerEnvelope, 1)
	go func() {
		sc := bufio.NewScanner(pp.peerIn)
		if sc.Scan() {
			var env peerEnvelope
			if err := json.Unmarshal(sc.Bytes(), &env); err == nil {
				peerRespCh <- env
			}
		}
	}()

	// 1. Send notification 0 and pause inside its callback.
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"seq":0}`),
	})
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first notification")
	}

	// 2. Send remaining pre-request notifications followed immediately by an
	//    incoming permission request. Because io.Pipe is synchronous, returning
	//    from writePeerLine guarantees readLoop has read the request line.
	for i := 1; i < preCount; i++ {
		note, _ := json.Marshal(map[string]int{"seq": i})
		writePeerLine(t, pp.peerOut, nil, peerEnvelope{
			JSONRPC: "2.0",
			Method:  acp.MethodSessionUpdate,
			Params:  note,
		})
	}
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`101`),
		Method:  acp.MethodRequestPermission,
		Params:  json.RawMessage(`{"sessionId":"sess-1"}`),
	})

	// 3. OnRequest must not start while earlier notifications are still draining.
	select {
	case snap := <-reqStarted:
		t.Fatalf("OnRequest ran before prior notifications drained; saw seqs=%v", snap)
	case <-time.After(50 * time.Millisecond):
	}

	// 4. Unblock notification 0; OnRequest must observe all prior notifications.
	close(releaseFirst)
	select {
	case snap := <-reqStarted:
		if len(snap) != preCount {
			t.Fatalf("OnRequest observed %d notifications (%v), want %d", len(snap), snap, preCount)
		}
		for i := range preCount {
			if snap[i] != i {
				t.Fatalf("OnRequest observed notification[%d] = %d, want %d", i, snap[i], i)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnRequest")
	}

	// 5. While OnRequest is blocked awaiting approval, subsequent notifications
	//    must still be delivered concurrently.
	postNote, _ := json.Marshal(map[string]int{"seq": preCount})
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  postNote,
	})
	select {
	case seq := <-postReceived:
		if seq != preCount {
			t.Fatalf("post-request notification seq = %d, want %d", seq, preCount)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for notification while OnRequest was blocked")
	}

	close(releaseReq)
	select {
	case resp := <-peerRespCh:
		if string(resp.ID) != "101" || resp.Error != nil {
			t.Fatalf("unexpected permission response: %+v", resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer permission response")
	}
}

func TestCloseInsideOnNotificationWithQueuedIncomingRequestDoesNotDeadlock(t *testing.T) {
	pp := newPipePair(t)

	var (
		client      *acp.Client
		notifyCount atomic.Int32
		reqCount    atomic.Int32
	)
	firstStarted := make(chan struct{})
	allowClose := make(chan struct{})
	closeReturned := make(chan error, 1)
	onCloseCh := make(chan error, 1)

	var err error
	client, err = acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			if notifyCount.Add(1) == 1 {
				close(firstStarted)
				<-allowClose
				closeReturned <- client.Close()
			}
		},
		OnRequest: func(ctx context.Context, method string, params json.RawMessage) (any, *acp.RPCError) {
			reqCount.Add(1)
			return map[string]any{"ok": true}, nil
		},
		OnClose: func(err error) {
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"seq":0}`),
	})
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first notification")
	}

	// Send a second notification and an incoming request so readLoop blocks in
	// waitNotificationsDrained() before startRequest().
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"seq":1}`),
	})
	writePeerLine(t, pp.peerOut, nil, peerEnvelope{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`202`),
		Method:  acp.MethodRequestPermission,
		Params:  json.RawMessage(`{"sessionId":"sess-1"}`),
	})

	// Trigger Close() inside OnNotification while readLoop is waiting on the
	// incoming-request barrier.
	close(allowClose)

	select {
	case err := <-closeReturned:
		if err != nil {
			t.Fatalf("Close inside OnNotification returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock: Close inside OnNotification with queued incoming request did not return")
	}

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, acp.ErrClosed) {
			t.Fatalf("OnClose err = %v, want ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	if notifyCount.Load() != 1 {
		t.Fatalf("OnNotification called %d times, want 1", notifyCount.Load())
	}
	if reqCount.Load() != 0 {
		t.Fatalf("OnRequest called %d times after Close, want 0", reqCount.Load())
	}
}

func TestNotificationQueueBackpressureCountAndOrderedDrain(t *testing.T) {
	pp := newPipePair(t)

	const total = 600
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	onCloseCh := make(chan error, 1)

	var (
		mu   sync.Mutex
		seqs []int
	)
	client, err := acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			var p struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return
			}
			if p.Seq == 0 {
				close(firstStarted)
				<-releaseFirst
			}
			mu.Lock()
			seqs = append(seqs, p.Seq)
			mu.Unlock()
		},
		OnClose: func(err error) {
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	pad := strings.Repeat("a", 1024)
	sentCh := make(chan int, total)
	writerDone := make(chan error, 1)
	go func() {
		for i := range total {
			params, _ := json.Marshal(struct {
				Seq int    `json:"seq"`
				Pad string `json:"pad"`
			}{Seq: i, Pad: pad})
			line, _ := json.Marshal(peerEnvelope{
				JSONRPC: "2.0",
				Method:  acp.MethodSessionUpdate,
				Params:  params,
			})
			if _, err := pp.peerOut.Write(append(line, '\n')); err != nil {
				writerDone <- err
				return
			}
			sentCh <- i + 1
		}
		_ = pp.peerOut.Close()
		writerDone <- nil
	}()

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first notification")
	}

	// Wait until the peer writer stalls on read-loop backpressure.
	var stalledAt int
	stallTimer := time.NewTimer(150 * time.Millisecond)
	defer stallTimer.Stop()
	for {
		select {
		case n := <-sentCh:
			stalledAt = n
			if !stallTimer.Stop() {
				select {
				case <-stallTimer.C:
				default:
				}
			}
			stallTimer.Reset(150 * time.Millisecond)
		case <-stallTimer.C:
			goto stalled
		}
	}
stalled:
	if stalledAt < 256 || stalledAt >= total {
		t.Fatalf("expected peer writes to stall on notification queue backpressure; stalledAt=%d total=%d", stalledAt, total)
	}

	// Release OnNotification; all buffered and backpressured notifications must
	// drain in strict arrival order with zero loss.
	close(releaseFirst)

	select {
	case err := <-writerDone:
		if err != nil {
			t.Fatalf("peer writer failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for peer writer to finish after releasing backpressure")
	}

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("OnClose err = %v, want io.EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	mu.Lock()
	got := append([]int(nil), seqs...)
	mu.Unlock()
	if len(got) != total {
		t.Fatalf("delivered %d notifications, want %d", len(got), total)
	}
	for i := range total {
		if got[i] != i {
			t.Fatalf("notification[%d] = %d, want %d", i, got[i], i)
		}
	}
}

func TestNotificationQueueByteLimitBackpressureAndCloseNoDeadlock(t *testing.T) {
	pp := newPipePair(t)

	// Each payload is 512 KiB; 48 messages (~24 MiB) is well below the 256-item
	// count cap but well above the 16 MiB byte cap, while keeping each frame
	// fast to unmarshal under -race so the stall timer reliably detects queue
	// backpressure rather than per-frame JSON scanning latency.
	const total = 48
	var (
		client      *acp.Client
		notifyCount atomic.Int32
	)
	firstStarted := make(chan struct{})
	triggerClose := make(chan struct{})
	closeReturned := make(chan error, 1)
	onCloseCh := make(chan error, 1)

	var err error
	client, err = acp.NewClient(pp.transport, acp.Options{
		OnNotification: func(method string, params json.RawMessage) {
			if notifyCount.Add(1) == 1 {
				close(firstStarted)
				<-triggerClose
				closeReturned <- client.Close()
			}
		},
		OnClose: func(err error) {
			onCloseCh <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	bigLine, err := json.Marshal(peerEnvelope{
		JSONRPC: "2.0",
		Method:  acp.MethodSessionUpdate,
		Params:  json.RawMessage(`{"pad":"` + strings.Repeat("x", 512<<10) + `"}`),
	})
	if err != nil {
		t.Fatalf("marshal big notification: %v", err)
	}
	bigLine = append(bigLine, '\n')

	sentCh := make(chan int, total)
	writerExited := make(chan struct{})
	go func() {
		defer close(writerExited)
		for i := range total {
			if _, err := pp.peerOut.Write(bigLine); err != nil {
				return
			}
			sentCh <- i + 1
		}
	}()

	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first large notification")
	}

	var stalledAt int
	stallTimer := time.NewTimer(400 * time.Millisecond)
	defer stallTimer.Stop()
	for {
		select {
		case n := <-sentCh:
			stalledAt = n
			if !stallTimer.Stop() {
				select {
				case <-stallTimer.C:
				default:
				}
			}
			stallTimer.Reset(400 * time.Millisecond)
		case <-stallTimer.C:
			goto stalled
		}
	}
stalled:
	// Byte cap is 16 MiB (31 queued 512 KiB items + 1 active + 1 blocked in enqueueNotification).
	if stalledAt < 31 || stalledAt >= total {
		t.Fatalf("expected large notification writes to stall on byte limit; stalledAt=%d total=%d", stalledAt, total)
	}

	// Calling Close() from inside OnNotification while readLoop is blocked in
	// enqueueNotification() must unblock readLoop and return promptly.
	close(triggerClose)

	select {
	case err := <-closeReturned:
		if err != nil {
			t.Fatalf("Close inside OnNotification while queue full returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock: Close inside OnNotification while notifyQueue was full did not return")
	}

	select {
	case err := <-onCloseCh:
		if !errors.Is(err, acp.ErrClosed) {
			t.Fatalf("OnClose err = %v, want ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnClose")
	}

	select {
	case <-writerExited:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer writer goroutine to exit after Close")
	}

	if notifyCount.Load() != 1 {
		t.Fatalf("OnNotification called %d times after Close, want 1", notifyCount.Load())
	}
}
