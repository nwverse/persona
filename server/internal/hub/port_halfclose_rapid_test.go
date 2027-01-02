package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
			// Valid canonical or whitespace-padded single-member {"t":"eof"} within 256 bytes.
			raw := wsSeq.Draw(t, "w0") + "{" + wsSeq.Draw(t, "w1") + `"t"` + wsSeq.Draw(t, "w2") + ":" +
				wsSeq.Draw(t, "w3") + `"eof"` + wsSeq.Draw(t, "w4") + "}" + wsSeq.Draw(t, "w5")
			if len(raw) <= portControlMaxBytes {
				if err := readPortControlEOF(strings.NewReader(raw)); err != nil {
					t.Fatalf("rejected valid control %q: %v", raw, err)
				}
			}
		case 1:
			// Internal whitespace inside value must always be rejected.
			pos := rapid.IntRange(1, 2).Draw(t, "split")
			val := "eof"[:pos] + rapid.SampledFrom([]string{" ", "\t", "\n", "\r"}).Draw(t, "inner") + "eof"[pos:]
			raw := `{"t":"` + val + `"}`
			if err := readPortControlEOF(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted whitespace-corrupted value %q", raw)
			}
		case 2:
			// Extra member must always be rejected.
			extraKey := rapid.SampledFrom([]string{"x", "a", "t", "eof", "extra"}).Draw(t, "extraKey")
			raw := `{"t":"eof","` + extraKey + `":"eof"}`
			if err := readPortControlEOF(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted multi-member control %q", raw)
			}
		case 3:
			// Wrong key or wrong value must always be rejected.
			key := rapid.SampledFrom([]string{"T", "type", "t ", " t", "e"}).Draw(t, "badKey")
			val := rapid.SampledFrom([]string{"eof", "EOF", "eo", "eoff", ""}).Draw(t, "val")
			raw := `{"` + key + `":"` + val + `"}`
			if err := readPortControlEOF(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted invalid key/value %q", raw)
			}
		case 4:
			// Trailing tokens after valid object must always be rejected.
			tail := rapid.SampledFrom([]string{"{}", "null", "0", `"eof"`, ",", "x"}).Draw(t, "tail")
			raw := `{"t":"eof"}` + wsSeq.Draw(t, "wTail") + tail
			if err := readPortControlEOF(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted trailing token %q", raw)
			}
		case 5:
			// Arbitrary random bytes must never accept anything whose strict RFC 8259 decoding is not {"t":"eof"}.
			raw := rapid.SliceOfN(rapid.Byte(), 0, 320).Draw(t, "raw")
			err := readPortControlEOF(bytes.NewReader(raw))
			if err == nil {
				if len(raw) > portControlMaxBytes {
					t.Fatalf("accepted >256 byte payload (%d bytes)", len(raw))
				}
				var m map[string]any
				if jerr := json.Unmarshal(raw, &m); jerr != nil || len(m) != 1 || m["t"] != "eof" {
					t.Fatalf("accepted non-eof payload %q", raw)
				}
			}
		case 6:
			// Oversized (>256 bytes) valid-looking JSON must always be rejected.
			pad := rapid.IntRange(portControlMaxBytes-len(portHalfCloseEOFMessage)+1, 512).Draw(t, "pad")
			raw := `{"t":"eof"}` + strings.Repeat(" ", pad)
			if err := readPortControlEOF(strings.NewReader(raw)); err == nil {
				t.Fatalf("accepted oversized control message of %d bytes", len(raw))
			}
		}
	})
}

// TestPortHalfCloseWebSocketFSMRapid drives wsHalfCloseConn over real loopback WebSockets across randomized
// interleavings of bidirectional writes, client-observed directional EOF arrival barriers (every path where
// the server sends EOF requires the client to actually read and verify the server's data and {"t":"eof"}
// frame before sending subsequent client EOF or violation frames), protocol violations (invalid/oversized
// control frames, duplicate EOF, post-EOF binary data), and abrupt client disconnects, asserting byte
// fidelity, explicit onAbort callbacks on every post-EOF violation (whether or not the server also called
// CloseWrite), and bounded teardown without goroutine leaks.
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
		violatedCh := make(chan error, 1)
		var gotClientData bytes.Buffer
		var gotClientEOF atomic.Bool
		var aborted atomic.Bool

		clientEOFReceived := make(chan struct{})
		var clientEOFOnce sync.Once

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
			c, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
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
			conn = newWSHalfCloseConn(ctx, c, cancel, func(abortErr error) {
				aborted.Store(true)
				select {
				case violatedCh <- abortErr:
				default:
				}
				_ = conn.Close()
			})
			defer conn.wait()
			defer conn.Close()

			var bothDone atomic.Int32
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
						clientEOFOnce.Do(func() { close(clientEOFReceived) })
						if !serverFirst {
							select {
							case <-serverWriteGate:
							default:
								close(serverWriteGate)
							}
						}
						if bothDone.Add(1) == 2 {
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
				if bothDone.Add(1) == 2 {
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

		// readServerUntilEOF actually reads and verifies all server binary chunks plus the server's
		// {"t":"eof"} control frame on the client socket before allowing the test to proceed.
		readServerUntilEOF := func(stage string) {
			var out bytes.Buffer
			for {
				typ, b, err := ws.Read(ctx)
				if err != nil {
					t.Fatalf("mode=%s (%s): read server EOF barrier: %v", mode, stage, err)
				}
				switch typ {
				case websocket.MessageBinary:
					out.Write(b)
				case websocket.MessageText:
					if string(b) != portHalfCloseEOFMessage {
						t.Fatalf("mode=%s (%s): unexpected server text frame %q", mode, stage, b)
					}
					if out.String() != wantServerData.String() {
						t.Fatalf("mode=%s (%s): server data mismatch: got %x, want %x", mode, stage, out.Bytes(), wantServerData.Bytes())
					}
					return
				default:
					t.Fatalf("mode=%s (%s): unexpected server message type %v", mode, stage, typ)
				}
			}
		}

		// readServerDataOnly reads exact server binary bytes on paths where serverClosesWrite is false.
		readServerDataOnly := func(stage string) {
			var out bytes.Buffer
			for out.Len() < wantServerData.Len() {
				typ, b, err := ws.Read(ctx)
				if err != nil {
					t.Fatalf("mode=%s (%s): read server data barrier: %v", mode, stage, err)
				}
				if typ != websocket.MessageBinary {
					t.Fatalf("mode=%s (%s): expected binary frame while server write remains open, got (%v, %q)", mode, stage, typ, b)
				}
				out.Write(b)
			}
			if out.String() != wantServerData.String() {
				t.Fatalf("mode=%s (%s): server data mismatch: got %x, want %x", mode, stage, out.Bytes(), wantServerData.Bytes())
			}
		}

		// Enforce client-observed server-first ordering before sending any client frames.
		if serverFirst {
			if mode == "graceful" || serverClosesWrite {
				readServerUntilEOF("server-first EOF")
			} else {
				readServerDataOnly("server-first data")
			}
		}

		for i, chunk := range clientChunks {
			if err := ws.Write(ctx, websocket.MessageBinary, chunk); err != nil {
				t.Fatalf("mode=%s: write client binary chunk %d: %v", mode, i, err)
			}
		}

		waitForPostEOFReady := func() {
			// Ensure client EOF was delivered; on !serverFirst paths where the server writes/closes
			// after client EOF, actually receive and verify the server's data and {"t":"eof"} frame
			// on the client socket before sending the post-EOF violation.
			if !serverFirst {
				if serverClosesWrite {
					readServerUntilEOF("client-first server EOF")
					return
				}
				select {
				case <-clientEOFReceived:
				case <-ctx.Done():
					t.Fatalf("mode=%s: timed out waiting for client EOF receipt", mode)
				}
				readServerDataOnly("client-first server data")
				return
			}
			select {
			case <-clientEOFReceived:
			case <-ctx.Done():
				t.Fatalf("mode=%s: timed out waiting for client EOF receipt", mode)
			}
		}

		switch mode {
		case "graceful":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("write client EOF: %v", err)
			}
			if !serverFirst {
				readServerUntilEOF("graceful client-first server EOF")
			}
			_ = ws.Close(websocket.StatusNormalClosure, "")
		case "duplicate_eof":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("mode=%s: write first EOF: %v", mode, err)
			}
			waitForPostEOFReady()
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("mode=%s: write duplicate EOF: %v", mode, err)
			}
		case "binary_after_eof":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("mode=%s: write client EOF: %v", mode, err)
			}
			waitForPostEOFReady()
			if err := ws.Write(ctx, websocket.MessageBinary, []byte("late")); err != nil {
				t.Fatalf("mode=%s: write post-EOF binary: %v", mode, err)
			}
		case "invalid_control":
			if err := ws.Write(ctx, websocket.MessageText, []byte(`{"t":"e of"}`)); err != nil {
				t.Fatalf("mode=%s: write invalid control: %v", mode, err)
			}
		case "oversized_control":
			if err := ws.Write(ctx, websocket.MessageText, []byte(`{"t":"eof"}`+strings.Repeat(" ", 4096))); err != nil {
				t.Fatalf("mode=%s: write oversized control: %v", mode, err)
			}
		case "premature_close_before_eof":
			_ = ws.CloseNow()
		case "premature_close_after_eof":
			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatalf("mode=%s: write client EOF: %v", mode, err)
			}
			waitForPostEOFReady()
			_ = ws.CloseNow()
		}

		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("mode=%s: server handler blocked past 2s teardown bound", mode)
		}

		switch mode {
		case "graceful":
			if aborted.Load() {
				t.Fatalf("graceful mode unexpectedly aborted")
			}
			if !gotClientEOF.Load() {
				t.Fatalf("graceful mode did not deliver client EOF")
			}
			if !bytes.Equal(gotClientData.Bytes(), wantClientData.Bytes()) {
				t.Fatalf("client data mismatch: got %x, want %x", gotClientData.Bytes(), wantClientData.Bytes())
			}
		case "duplicate_eof", "binary_after_eof", "premature_close_after_eof":
			// Every post-EOF violation / abrupt disconnect must trigger an explicit onAbort callback
			// regardless of serverClosesWrite or serverFirst ordering (never passing via gracefulCloseWait timeout).
			select {
			case abortErr := <-violatedCh:
				if abortErr == nil {
					t.Fatalf("mode=%s (serverFirst=%v serverClosesWrite=%v): expected non-nil abort error", mode, serverFirst, serverClosesWrite)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("mode=%s (serverFirst=%v serverClosesWrite=%v): expected explicit onAbort callback, did not fire", mode, serverFirst, serverClosesWrite)
			}
			if !gotClientEOF.Load() {
				t.Fatalf("mode=%s: initial valid EOF before post-EOF violation should have been delivered", mode)
			}
		case "invalid_control", "oversized_control", "premature_close_before_eof":
			if gotClientEOF.Load() {
				t.Fatalf("mode=%s: pre-EOF violation must never be treated as graceful client EOF", mode)
			}
			if !aborted.Load() {
				t.Fatalf("mode=%s: pre-EOF violation must always abort", mode)
			}
		}
	})
}

// pipeHalfCloseConn is an unbuffered streams.HalfCloseConn backed by two io.Pipes so an upstream Write
// returns only after streams.(*stream).read has consumed those bytes from Read(), and the next Write
// blocks synchronously once streams.go:305 stops calling Read() on the 512 KiB credit window.
type pipeHalfCloseConn struct {
	r         *io.PipeReader
	w         *io.PipeWriter
	readBytes *atomic.Int64
}

func (c *pipeHalfCloseConn) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.readBytes.Add(int64(n))
	}
	return n, err
}

func (c *pipeHalfCloseConn) Write(p []byte) (int, error) {
	return c.w.Write(p)
}

func (c *pipeHalfCloseConn) CloseWrite() error {
	return c.w.Close()
}

func (c *pipeHalfCloseConn) Close() error {
	errR := c.r.Close()
	errW := c.w.Close()
	if errR != nil {
		return errR
	}
	return errW
}

//go:noinline
func writeBlockedPostWindow(w *io.PipeWriter, chunk []byte) error {
	_, err := w.Write(chunk)
	return err
}

// waitForBackpressureBlocked polls runtime.Stack until both streams.(*stream).read is parked in
// sync.(*Cond).Wait (streams.go:306 credit-window wait) and writeBlockedPostWindow is parked inside
// io.(*pipe).write, guaranteeing that cancellation wakes that exact blocked Write rather than racing ahead.
func waitForBackpressureBlocked(t interface{ Fatalf(string, ...any) }, blockedWriteErr <-chan error, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	buf := make([]byte, 64<<10)
	for {
		select {
		case err := <-blockedWriteErr:
			t.Fatalf("post-window Write should remain blocked on 512 KiB credit window, returned early: %v", err)
		default:
		}
		var n int
		for {
			n = runtime.Stack(buf, true)
			if n < len(buf) {
				break
			}
			buf = make([]byte, len(buf)*2)
		}
		var streamInCondWait, writerInPipeWrite bool
		for _, g := range strings.Split(string(buf[:n]), "\n\ngoroutine ") {
			header, _, _ := strings.Cut(g, "\n")
			if strings.Contains(header, "[running]") || strings.Contains(header, "[runnable]") {
				continue
			}
			if strings.Contains(g, "sync.(*Cond).Wait") && strings.Contains(g, "(*stream).read(") {
				streamInCondWait = true
			}
			if strings.Contains(g, "writeBlockedPostWindow(") &&
				(strings.Contains(g, "io.(*pipe).write(") || strings.Contains(g, "io.(*PipeWriter).Write(")) {
				writerInPipeWrite = true
			}
		}
		if streamInCondWait && writerInPipeWrite {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for backpressure block (streamInCondWait=%v, writerInPipeWrite=%v)", streamInCondWait, writerInPipeWrite)
		}
		select {
		case err := <-blockedWriteErr:
			t.Fatalf("post-window Write should remain blocked on 512 KiB credit window, returned early: %v", err)
		case <-ticker.C:
		}
	}
}

func runPortHalfCloseBackpressureCancelCase(t interface {
	Fatal(...any)
	Fatalf(string, ...any)
}, chunkSize int, abortBy string) {
	const streamWindow = 512 << 10

	rpcCtx, rpcCancel := context.WithCancel(context.Background())
	defer rpcCancel()
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", h2nW), rpc.New("n", n2hW)

	var nodeSentBytes atomic.Int64
	var nodeReadBytes atomic.Int64

	// Withhold stream.ack from hub -> node so nodeMux is guaranteed to exhaust the 512 KiB credit window.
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

	upToNodeR, upToNodeW := io.Pipe()
	nodeToUpR, nodeToUpW := io.Pipe()
	defer upToNodeR.Close()
	defer upToNodeW.Close()
	defer nodeToUpR.Close()
	defer nodeToUpW.Close()
	nodeConn := &pipeHalfCloseConn{r: upToNodeR, w: nodeToUpW, readBytes: &nodeReadBytes}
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
		c, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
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
		conn := newWSHalfCloseConn(ctx, c, done, func(err error) { hubMux.Abort(streamID, err) })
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
	if got, err := io.ReadAll(nodeToUpR); err != nil || string(got) != "go" {
		t.Fatalf("upstream read: %q, %v", got, err)
	}

	// Fill the 512 KiB window plus one overflow chunk synchronously through the unbuffered pipe.
	// Tracking writtenBytes locally avoids racing with pipeHalfCloseConn.Read's atomic add after io.Pipe
	// unblocks Write; once writtenBytes > streamWindow, s.read() has received the overflow chunk and enters
	// streams.go:306 cond.Wait().
	chunk := bytes.Repeat([]byte("A"), chunkSize)
	var writtenBytes int64
	for writtenBytes <= streamWindow {
		n, err := upToNodeW.Write(chunk)
		if err != nil {
			t.Fatalf("fill window write failed early: %v (written=%d sent=%d read=%d)", err, writtenBytes, nodeSentBytes.Load(), nodeReadBytes.Load())
		}
		writtenBytes += int64(n)
	}

	blockedWriteErr := make(chan error, 1)
	go func() {
		blockedWriteErr <- writeBlockedPostWindow(upToNodeW, chunk)
	}()

	// Positively observe both goroutines parked (streams.go:306 cond.Wait + io.Pipe Write) before aborting.
	waitForBackpressureBlocked(t, blockedWriteErr, 3*time.Second)

	if sent := nodeSentBytes.Load(); sent > streamWindow {
		t.Fatalf("nodeMux exceeded 512 KiB window without ack: sent=%d written=%d", sent, writtenBytes)
	}

	// Trigger abort while the single post-window Write is confirmed blocked awaiting another Read.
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
	case writeErr := <-blockedWriteErr:
		if !errors.Is(writeErr, io.ErrClosedPipe) {
			t.Fatalf("abortBy=%s: expected blocked post-window Write to wake with io.ErrClosedPipe, got %v", abortBy, writeErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("abortBy=%s: post-window Write remained blocked after backpressure abort", abortBy)
	}
	if sent := nodeSentBytes.Load(); sent > streamWindow {
		t.Fatalf("abortBy=%s: nodeMux sent %d bytes exceeding 512 KiB window without ack", abortBy, sent)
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
}

// TestPortHalfCloseBackpressureUnblocksBlockedWrite deterministically proves across all three abort
// triggers (client abrupt close, post-EOF violation, hub context cancel) that once streams.(*stream).read
// is parked in streams.go:306 cond.Wait() on the exhausted 512 KiB credit window and a post-window
// upstream Write is parked in io.(*pipe).write, cancellation wakes that exact blocked Write with
// io.ErrClosedPipe and drains both muxes to zero.
func TestPortHalfCloseBackpressureUnblocksBlockedWrite(t *testing.T) {
	for _, abortBy := range []string{"client_close_now", "client_post_eof_violation", "hub_ctx_cancel"} {
		t.Run(abortBy, func(t *testing.T) {
			runPortHalfCloseBackpressureCancelCase(t, 32<<10, abortBy)
		})
	}
}

// TestPortHalfCloseBackpressureCancelRapid exercises randomized chunk sizes (16..32 KiB) and abort triggers
// after positively observing both streams.(*stream).read parked in cond.Wait() and the post-window upstream
// Write parked in io.(*pipe).write, verifying that abort wakes that exact blocked Write without exceeding
// the 512 KiB window or leaking streams.
func TestPortHalfCloseBackpressureCancelRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		chunkSize := rapid.IntRange(16<<10, 32<<10).Draw(t, "chunkSize")
		abortBy := rapid.SampledFrom([]string{"client_close_now", "client_post_eof_violation", "hub_ctx_cancel"}).Draw(t, "abortBy")
		runPortHalfCloseBackpressureCancelCase(t, chunkSize, abortBy)
	})
}
