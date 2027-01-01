package hub

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"pgregory.net/rapid"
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
			defer handlerOnce.Do(func() { close(handlerDone) })
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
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
			})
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
				// For post-EOF violation/abort modes, hold server writes open until client aborts or ctx ends.
				if mode == "duplicate_eof" || mode == "binary_after_eof" || mode == "premature_close_after_eof" {
					<-ctx.Done()
					return
				}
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
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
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
			if !aborted.Load() {
				t.Fatalf("mode=%s: expected protocol violation / premature close to abort", mode)
			}
			if mode == "invalid_control" || mode == "oversized_control" || mode == "premature_close_before_eof" {
				if gotClientEOF.Load() {
					t.Fatalf("mode=%s: violation must never be treated as graceful client EOF", mode)
				}
			}
		}
	})
}
