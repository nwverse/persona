package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

func TestPortHalfCloseControlParserRapid(t *testing.T) {
	wsChar := rapid.SampledFrom([]string{" ", "\t", "\r", "\n"})
	wsSeq := rapid.Custom(func(t *rapid.T) string {
		n := rapid.IntRange(0, 6).Draw(t, "wsLen")
		var b strings.Builder
		for range n {
			b.WriteString(wsChar.Draw(t, "ws"))
		}
		return b.String()
	})

	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.IntRange(0, 6).Draw(t, "kind")
		switch kind {
		case 0:
			// Any structural whitespace combination within portControlMaxBytes must be accepted; > max rejected.
			s := wsSeq.Draw(t, "w0") + "{" + wsSeq.Draw(t, "w1") + `"t"` + wsSeq.Draw(t, "w2") + ":" +
				wsSeq.Draw(t, "w3") + `"eof"` + wsSeq.Draw(t, "w4") + "}" + wsSeq.Draw(t, "w5")
			pad := rapid.IntRange(0, 260).Draw(t, "pad")
			if pad > 0 {
				s += strings.Repeat(" ", pad)
			}
			err := parsePortControlEOF([]byte(s))
			wantOK := len(s) <= portControlMaxBytes
			if (err == nil) != wantOK {
				t.Fatalf("len=%d valid=%v (err=%v), want %v", len(s), err == nil, err, wantOK)
			}
		case 1:
			// Internal whitespace inside the value string must always fail.
			pos := rapid.IntRange(0, 3).Draw(t, "pos")
			val := "eof"[:pos] + wsChar.Draw(t, "inner") + "eof"[pos:]
			s := `{"t":"` + val + `"}`
			if err := parsePortControlEOF([]byte(s)); err == nil {
				t.Fatalf("accepted value with internal whitespace %q", s)
			}
		case 2:
			// Extra field must always fail.
			extraKey := rapid.SampledFrom([]string{"x", "extra", "t", "T", "abort"}).Draw(t, "extraKey")
			s := `{"t":"eof","` + extraKey + `":"eof"}`
			if err := parsePortControlEOF([]byte(s)); err == nil {
				t.Fatalf("accepted extra/duplicate field %q", s)
			}
		case 3:
			// Any key other than literal lowercase "t" must fail.
			badKey := rapid.SampledFrom([]string{"T", " t", "t ", "type", "eof", ""}).Draw(t, "badKey")
			s := `{"` + badKey + `":"eof"}`
			if err := parsePortControlEOF([]byte(s)); err == nil {
				t.Fatalf("accepted bad key %q", s)
			}
		case 4:
			// Trailing tokens must always fail.
			trail := rapid.SampledFrom([]string{"{}", "null", "1", `"eof"`, "x"}).Draw(t, "trail")
			s := `{"t":"eof"}` + trail
			if err := parsePortControlEOF([]byte(s)); err == nil {
				t.Fatalf("accepted trailing token %q", s)
			}
		case 5:
			// Non-string values must always fail.
			val := rapid.SampledFrom([]string{"null", "true", "false", "0", "[]", "{}"}).Draw(t, "val")
			s := `{"t":` + val + `}`
			if err := parsePortControlEOF([]byte(s)); err == nil {
				t.Fatalf("accepted non-string value %q", s)
			}
		case 6:
			// Arbitrary UTF-8 bytes over portControlMaxBytes must always fail readPortControlEOF without reading past limit.
			extra := rapid.IntRange(1, 2048).Draw(t, "extra")
			raw := append([]byte(portHalfCloseEOFMessage), bytes.Repeat([]byte(" "), portControlMaxBytes-len(portHalfCloseEOFMessage)+extra)...)
			if err := readPortControlEOF(bytes.NewReader(raw)); err == nil {
				t.Fatalf("accepted oversized control message of %d bytes", len(raw))
			}
		}
	})
}

// TestPortHalfCloseWebSocketFSMRapid drives wsHalfCloseConn over real loopback WebSockets across randomized
// interleavings of bidirectional writes, directional EOFs, protocol violations (invalid/oversized control frames,
// duplicate EOF, post-EOF binary data), and premature client aborts, checking byte fidelity, fail-closed abort,
// and bounded teardown without goroutine leaks.
func TestPortHalfCloseWebSocketFSMRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clientChunks := rapid.SliceOfN(rapid.SliceOfN(rapid.Byte(), 1, 64), 0, 4).Draw(t, "clientChunks")
		serverChunks := rapid.SliceOfN(rapid.SliceOfN(rapid.Byte(), 1, 64), 0, 4).Draw(t, "serverChunks")
		serverFirst := rapid.Bool().Draw(t, "serverFirst")
		serverClosesWrite := rapid.Bool().Draw(t, "serverClosesWrite")
		mode := rapid.SampledFrom([]string{
			"graceful",
			"duplicate_eof",
			"binary_after_eof",
			"invalid_control",
			"oversized_control",
			"premature_close_before_eof",
			"premature_close_after_eof",
		}).Draw(t, "mode")

		var wantClientData, wantServerData bytes.Buffer
		for _, c := range clientChunks {
			wantClientData.Write(c)
		}
		for _, s := range serverChunks {
			wantServerData.Write(s)
		}

		handlerDone := make(chan struct{})
		var handlerOnce sync.Once
		var gotClientData bytes.Buffer
		var gotClientEOF atomic.Bool
		var aborted atomic.Bool
		serverWriteGate := make(chan struct{})
		if serverFirst {
			close(serverWriteGate)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ws-fsm" {
				http.NotFound(w, r)
				return
			}
			defer handlerOnce.Do(func() { close(handlerDone) })
			c, transportErr, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
				InsecureSkipVerify: true,
				Subprotocols:       []string{portHalfCloseSubprotocol},
			})
			if err != nil {
				return
			}
			c.SetReadLimit(1 << 20)
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()

			var conn *wsHalfCloseConn
			conn = newWSHalfCloseConn(ctx, c, cancel, func(error) {
				aborted.Store(true)
				_ = conn.Close()
			}, transportErr)
			defer conn.wait()
			defer conn.Close()

			var readDone, writeDone atomic.Bool
			var wg sync.WaitGroup
			wg.Add(2)

			go func() {
				defer wg.Done()
				buf := make([]byte, 37) // prime size to exercise partial binary frame reads
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						gotClientData.Write(buf[:n])
					}
					if err == nil {
						continue
					}
					if errors.Is(err, io.EOF) {
						gotClientEOF.Store(true)
						readDone.Store(true)
						if !serverFirst {
							select {
							case <-serverWriteGate:
							default:
								close(serverWriteGate)
							}
						}
						if writeDone.Load() {
							_ = conn.Close()
						}
						return
					}
					aborted.Store(true)
					_ = conn.Close()
					return
				}
			}()

			go func() {
				defer wg.Done()
				// Exercise concurrent server writes and both CloseWrite orderings even under violation modes.
				select {
				case <-serverWriteGate:
				case <-ctx.Done():
					return
				}
				for _, chunk := range serverChunks {
					if _, err := conn.Write(chunk); err != nil {
						aborted.Store(true)
						_ = conn.Close()
						return
					}
				}
				if mode != "graceful" && !serverClosesWrite {
					<-ctx.Done()
					return
				}
				if err := conn.CloseWrite(); err != nil {
					aborted.Store(true)
					_ = conn.Close()
					return
				}
				writeDone.Store(true)
				if readDone.Load() {
					_ = conn.Close()
				}
			}()

			<-ctx.Done()
			wg.Wait()
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws-fsm", &websocket.DialOptions{
			HTTPClient:   srv.Client(),
			Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()

		readServerAll := func() (string, error) {
			var out bytes.Buffer
			for {
				typ, b, err := ws.Read(ctx)
				if err != nil {
					return out.String(), err
				}
				switch typ {
				case websocket.MessageBinary:
					out.Write(b)
				case websocket.MessageText:
					if string(b) != portHalfCloseEOFMessage {
						t.Fatalf("unexpected server text frame %q", b)
					}
					return out.String(), nil
				default:
					t.Fatalf("unexpected server message type %v", typ)
				}
			}
		}

		var serverReceived string
		var serverReadErr error
		readDoneCh := make(chan struct{})
		if mode == "graceful" {
			go func() {
				defer close(readDoneCh)
				serverReceived, serverReadErr = readServerAll()
			}()
		} else {
			close(readDoneCh)
		}

		for _, chunk := range clientChunks {
			if err := ws.Write(ctx, websocket.MessageBinary, chunk); err != nil && mode == "graceful" {
				t.Fatalf("write binary chunk: %v", err)
			}
		}

		switch mode {
		case "graceful":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("write client EOF: %v", err)
			}
			<-readDoneCh
			if serverReadErr != nil {
				t.Fatalf("read server stream: %v", serverReadErr)
			}
			if serverReceived != wantServerData.String() {
				t.Fatalf("server data mismatch: got %x, want %x", serverReceived, wantServerData.Bytes())
			}
			_ = ws.Close(websocket.StatusNormalClosure, "")
		case "duplicate_eof":
			_ = ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage))
			_ = ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage))
		case "binary_after_eof":
			_ = ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage))
			_ = ws.Write(ctx, websocket.MessageBinary, []byte("late"))
		case "invalid_control":
			_ = ws.Write(ctx, websocket.MessageText, []byte(`{"t":"e of"}`))
		case "oversized_control":
			_ = ws.Write(ctx, websocket.MessageText, []byte(`{"t":"eof"}`+strings.Repeat(" ", 4096)))
		case "premature_close_before_eof":
			_ = ws.CloseNow()
		case "premature_close_after_eof":
			_ = ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage))
			_ = ws.CloseNow()
		}

		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("mode=%s: server handler blocked past 2s teardown bound", mode)
		}

		if mode == "graceful" {
			if aborted.Load() {
				t.Fatalf("graceful mode unexpectedly aborted")
			}
			if !gotClientEOF.Load() {
				t.Fatalf("graceful mode did not deliver client EOF")
			}
			if !bytes.Equal(gotClientData.Bytes(), wantClientData.Bytes()) {
				t.Fatalf("client data mismatch: got %x, want %x", gotClientData.Bytes(), wantClientData.Bytes())
			}
		} else {
			if !serverClosesWrite && !aborted.Load() {
				t.Fatalf("mode=%s: expected protocol violation / premature close to abort", mode)
			}
			if mode == "invalid_control" || mode == "oversized_control" || mode == "premature_close_before_eof" {
				if gotClientEOF.Load() {
					t.Fatalf("mode=%s: violation must never be treated as graceful client EOF", mode)
				}
				if !aborted.Load() {
					t.Fatalf("mode=%s: pre-EOF violation must always abort", mode)
				}
			}
		}
	})
}

type countingHalfCloseConn struct {
	streams.HalfCloseConn
	readBytes *atomic.Int64
	onRead    func(total int64)
}

func (c *countingHalfCloseConn) Read(p []byte) (int, error) {
	n, err := c.HalfCloseConn.Read(p)
	if n > 0 {
		total := c.readBytes.Add(int64(n))
		if c.onRead != nil {
			c.onRead(total)
		}
	}
	return n, err
}

// TestPortHalfCloseBackpressureCancelRapid explicitly withholds stream.ack from nodeMux and waits
// on a deterministic barrier proving nodeMux has filled the 512 KiB window and already read the next
// chunk (blocking in streams.go:305 s.inflight+n > window) before cancelling, then asserts the blocked
// upstream write returns a non-timeout error, the underlying WS closes, and both muxes drain to zero.
func TestPortHalfCloseBackpressureCancelRapid(t *testing.T) {
	const streamWindow = 512 << 10
	rapid.Check(t, func(t *rapid.T) {
		chunkSize := rapid.IntRange(16<<10, 64<<10).Draw(t, "chunkSize")
		abortBy := rapid.SampledFrom([]string{"client_close_now", "client_post_eof_violation", "hub_ctx_cancel"}).Draw(t, "abortBy")

		rpcCtx, rpcCancel := context.WithCancel(context.Background())
		defer rpcCancel()
		h2nR, h2nW := io.Pipe()
		n2hR, n2hW := io.Pipe()
		hubPeer, nodePeer := rpc.New("h", h2nW), rpc.New("n", n2hW)

		var nodeSentBytes atomic.Int64
		var nodeReadBytes atomic.Int64
		backpressured := make(chan struct{})
		var bpOnce sync.Once
		checkBackpressured := func() {
			// streams.Mux reads up to 32 KiB per chunk and blocks at streams.go:305 when
			// inflight+n > 512 KiB. With all stream.ack withheld, once nodeConn has read >512 KiB
			// and sent bytes are in [480 KiB, 512 KiB], s.read() is deterministically blocked on
			// the 512 KiB credit window.
			sent := nodeSentBytes.Load()
			if nodeReadBytes.Load() > streamWindow && sent >= streamWindow-(32<<10) && sent <= streamWindow {
				bpOnce.Do(func() { close(backpressured) })
			}
		}

		// Withhold stream.ack from hub -> node so nodeMux is guaranteed to hit the 512 KiB credit window.
		hubMux := streams.New(func(event string, params any) error {
			if event == streams.EventAck {
				return nil
			}
			return hubPeer.Notify(event, params)
		})
		nodeMux := streams.New(func(event string, params any) error {
			err := nodePeer.Notify(event, params)
			if err == nil && event == streams.EventData {
				raw, _ := json.Marshal(params)
				var msg struct {
					Data []byte `json:"data"`
				}
				if json.Unmarshal(raw, &msg) == nil {
					nodeSentBytes.Add(int64(len(msg.Data)))
					checkBackpressured()
				}
			}
			return err
		})
		hubPeer.OnEvent = func(e string, p json.RawMessage) { hubMux.Event(e, p) }
		nodePeer.OnEvent = func(e string, p json.RawMessage) { nodeMux.Event(e, p) }
		var rpcWG sync.WaitGroup
		rpcWG.Add(2)
		go func() { defer rpcWG.Done(); _ = hubPeer.Serve(rpcCtx, n2hR) }()
		go func() { defer rpcWG.Done(); _ = nodePeer.Serve(rpcCtx, h2nR) }()
		defer func() {
			rpcCancel()
			_ = h2nW.Close()
			_ = n2hW.Close()
			rpcWG.Wait()
		}()

		const streamID = "bp-stream"
		if err := hubMux.Open(streamID); err != nil {
			t.Fatal(err)
		}
		if err := nodeMux.Open(streamID); err != nil {
			t.Fatal(err)
		}

		ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		_ = ln.SetDeadline(time.Now().Add(5 * time.Second))
		rawNodeConn, err := net.DialTCP("tcp", nil, ln.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer rawNodeConn.Close()
		var upstream *net.TCPConn
		for {
			c, err := ln.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
			if c.RemoteAddr().String() == rawNodeConn.LocalAddr().String() {
				upstream = c
				break
			}
			_ = c.Close()
		}
		defer upstream.Close()
		_ = upstream.SetDeadline(time.Now().Add(5 * time.Second))
		nodeConn := &countingHalfCloseConn{
			HalfCloseConn: rawNodeConn,
			readBytes:     &nodeReadBytes,
			onRead:        func(int64) { checkBackpressured() },
		}
		nodeMux.StartHalfClose(streamID, nodeConn, true)

		handlerDone := make(chan struct{})
		var handlerDoneOnce sync.Once
		handlerReady := make(chan context.CancelFunc, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ws-bp" {
				http.NotFound(w, r)
				return
			}
			defer handlerDoneOnce.Do(func() { close(handlerDone) })
			c, transportErr, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
				InsecureSkipVerify: true,
				Subprotocols:       []string{portHalfCloseSubprotocol},
			})
			if err != nil {
				hubMux.Abort(streamID, err)
				return
			}
			c.SetReadLimit(1 << 20)
			reqCtx, reqCancel := context.WithCancel(r.Context())
			handlerReady <- reqCancel
			defer reqCancel()
			ctx, done := context.WithCancel(reqCtx)
			defer done()
			conn := newWSHalfCloseConn(ctx, c, done, func(err error) { hubMux.Abort(streamID, err) }, transportErr)
			defer conn.wait()
			defer conn.Close()
			hubMux.StartHalfClose(streamID, conn, false)
			<-ctx.Done()
			if err := reqCtx.Err(); err != nil {
				_ = c.CloseNow()
				hubMux.Abort(streamID, err)
			}
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws-bp", &websocket.DialOptions{
			HTTPClient:   srv.Client(),
			Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		reqCancel := <-handlerReady

		if err := ws.Write(ctx, websocket.MessageBinary, []byte("go")); err != nil {
			t.Fatal(err)
		}
		if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(upstream); err != nil || string(got) != "go" {
			t.Fatalf("upstream read: %q, %v", got, err)
		}

		// Continuously write from upstream with all stream.ack withheld until abort tears down the socket;
		// once nodeMux blocks at the 512 KiB window, loopback TCP buffers fill and upstream.Write stays blocked.
		upstreamDone := make(chan error, 1)
		chunk := bytes.Repeat([]byte("A"), chunkSize)
		go func() {
			for {
				if _, err := upstream.Write(chunk); err != nil {
					upstreamDone <- err
					return
				}
			}
		}()

		// Deterministic barrier: wait until nodeMux has sent the full 512 KiB window AND read the next
		// chunk from nodeConn (proving s.read() is blocked at streams.go:305 s.inflight+n > window).
		select {
		case <-backpressured:
		case err := <-upstreamDone:
			t.Fatalf("upstream write failed early before hitting window backpressure: %v (sent=%d read=%d)",
				err, nodeSentBytes.Load(), nodeReadBytes.Load())
		case <-time.After(3 * time.Second):
			t.Fatalf("did not reach 512 KiB backpressure barrier (sent=%d read=%d hub=%d node=%d)",
				nodeSentBytes.Load(), nodeReadBytes.Load(), hubMux.Len(), nodeMux.Len())
		}
		select {
		case err := <-upstreamDone:
			t.Fatalf("upstream write should still be blocked under window backpressure, got %v", err)
		default:
		}

		// Trigger cancellation / violation while deterministically blocked on window backpressure.
		switch abortBy {
		case "client_close_now":
			_ = ws.CloseNow()
		case "client_post_eof_violation":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("write post-EOF violation under backpressure: %v", err)
			}
		case "hub_ctx_cancel":
			reqCancel()
		}

		select {
		case <-handlerDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("abortBy=%s: hub handler deadlocked under window backpressure", abortBy)
		}
		select {
		case writeErr := <-upstreamDone:
			if writeErr == nil || errors.Is(writeErr, context.DeadlineExceeded) || errors.Is(writeErr, os.ErrDeadlineExceeded) {
				t.Fatalf("abortBy=%s: expected non-timeout error from blocked upstream write, got %v", abortBy, writeErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("abortBy=%s: upstream write remained blocked after backpressure abort", abortBy)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if hubMux.Len() == 0 && nodeMux.Len() == 0 {
				break
			}
			runtime.Gosched()
		}
		if hubMux.Len() != 0 || nodeMux.Len() != 0 {
			t.Fatalf("abortBy=%s: leaked streams hub=%d node=%d", abortBy, hubMux.Len(), nodeMux.Len())
		}
		if abortBy != "client_close_now" {
			rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer rcancel()
			for {
				if _, _, err := ws.Read(rctx); err != nil {
					if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
						t.Fatalf("abortBy=%s: expected closed client websocket, got timeout %v", abortBy, err)
					}
					break
				}
			}
		}
	})
}
