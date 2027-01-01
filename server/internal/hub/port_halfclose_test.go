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
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/streams"
)

// legacyPortManager decodes devices.call with the pre-9418 envelope and forwards its params unchanged.
type legacyPortManager struct{ assistant.Devices }

func (l legacyPortManager) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall {
		var call struct {
			MachineID string          `json:"machine_id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			TimeoutMS int64           `json:"timeout_ms"`
		}
		if json.Unmarshal(params, &call) == nil && call.Method == devicewire.MethodPortDial {
			params, _ = json.Marshal(call)
		}
	}
	return l.Devices.Request(ctx, method, params)
}

func portTestListener(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := ln.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return ln
}

func portTestAccept(t *testing.T, ln *net.TCPListener) *net.TCPConn {
	t.Helper()
	c, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPortStreamHalfCloseRollingUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		newHub, newManager, newNode bool
	}{
		{"all new", true, true, true},
		{"old hub", false, true, true},
		{"old manager", true, false, true},
		{"old node", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.store = newMeshStore()
			h.cfg.Machines = []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}
			h.startDevices(t.Context())
			srv := newHubServer(t, h)
			box := newMeshNode("uid-box", "box")
			box.portHalfClose = tc.newNode
			wrap := func(d assistant.Devices) assistant.Devices {
				if !tc.newManager {
					return legacyPortManager{d}
				}
				return d
			}
			startTestManagerDialing(t, h, srv, func(string) func(context.Context) (net.Conn, error) {
				return box.dialer(h)
			}, "", wrap)
			m := mirror(t, h, "box")
			eventually(t, 5*time.Second, "box is ready to forward ports", func() bool { return m.portStreams() != nil })
			box.mu.Lock()
			nodeMux := box.conns[len(box.conns)-1].mux
			box.mu.Unlock()
			hubMux := m.portStreams()

			open := func(mux *streams.Mux) (client, server *net.TCPConn) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				ln, front := portTestListener(t), portTestListener(t)
				client, err := net.DialTCP("tcp", nil, front.Addr().(*net.TCPAddr))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { client.Close() })
				if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
					t.Fatal(err)
				}
				bridge := portTestAccept(t, front)
				dial := devicewire.PortDial{ID: hubStreamIDs.next("test"), Port: ln.Addr().(*net.TCPAddr).Port}
				if err := mux.Open(dial.ID); err != nil {
					t.Fatal(err)
				}
				var res devicewire.PortDialReply
				if tc.newHub {
					res, err = m.dialPortStream(ctx, mux, dial, bridge)
				} else {
					err = m.call(ctx, devicewire.MethodPortDial, map[string]any{"id": dial.ID, "port": dial.Port}, &res)
					mux.Start(dial.ID, bridge)
				}
				if err != nil {
					t.Fatal(err)
				}
				want := tc.newHub && tc.newManager && tc.newNode
				if (res.StreamVersion == devicewire.PortStreamHalfCloseV1) != want {
					t.Fatalf("negotiated version %d, want half-close %v", res.StreamVersion, want)
				}
				return client, portTestAccept(t, ln)
			}

			client, server := open(hubMux)
			if _, err := io.WriteString(client, "request"); err != nil {
				t.Fatal(err)
			}
			if err := client.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(server); err != nil || string(got) != "request" {
				t.Fatalf("node read through EOF: %q, %v", got, err)
			}
			if tc.newHub && tc.newManager && tc.newNode {
				if _, err := io.WriteString(server, "response"); err != nil {
					t.Fatal(err)
				}
				if err := server.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(client); err != nil || string(got) != "response" {
					t.Fatalf("hub read through EOF: %q, %v", got, err)
				}
			} else if got, err := io.ReadAll(client); err != nil || len(got) != 0 {
				t.Fatalf("legacy full close: %q, %v", got, err)
			}
			eventually(t, 5*time.Second, "both muxes retire completed stream", func() bool { return hubMux.Len() == 0 && nodeMux.Len() == 0 })

			if tc.name != "all new" {
				return
			}
			client, server = open(hubMux)
			if err := server.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(client); err != nil {
				t.Fatal(err)
			}
			if hubMux.Len() != 1 || nodeMux.Len() != 1 {
				t.Fatal("one EOF ended the stream before reconnect")
			}
			conn := h.busConnOf(devicesOwner)
			if conn == nil {
				t.Fatal("manager bus disconnected before test reconnect")
			}
			if err := conn.ws.CloseNow(); err != nil {
				t.Fatal(err)
			}
			eventually(t, 10*time.Second, "a new bus cleans up both halves", func() bool {
				current := h.busConnOf(devicesOwner)
				return current != nil && current != conn && hubMux.Len() == 0 && nodeMux.Len() == 0
			})
			box.mu.Lock()
			sameNode := len(box.conns) == 1 && box.conns[0].mux == nodeMux
			box.mu.Unlock()
			if !sameNode {
				t.Fatal("the node itself reconnected, bypassing bus stream cleanup")
			}
			if got, err := io.ReadAll(server); err != nil || len(got) != 0 {
				t.Fatalf("node socket after reconnect: %q, %v", got, err)
			}
		})
	}
}

func TestPortWebSocketBridgeHalfCloseAndRollingUpgrade(t *testing.T) {
	const (
		halfCloseProto = "persona-port-halfclose.1"
		eofControl     = `{"t":"eof"}`
	)

	readUntilEOF := func(t *testing.T, ctx context.Context, ws *websocket.Conn) string {
		t.Helper()
		var out strings.Builder
		for {
			typ, b, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("read websocket before eof control frame: %v (got %q)", err, out.String())
			}
			switch typ {
			case websocket.MessageBinary:
				out.Write(b)
			case websocket.MessageText:
				if string(b) != eofControl {
					t.Fatalf("unexpected text control frame %q, want %q", b, eofControl)
				}
				return out.String()
			default:
				t.Fatalf("unexpected websocket message type %v", typ)
			}
		}
	}

	for _, tc := range []struct {
		name          string
		offer         []string
		newManager    bool
		newNode       bool
		wantProto     string
		wantHalfClose bool
	}{
		{"all new", []string{halfCloseProto, "binary"}, true, true, halfCloseProto, true},
		{"old manager", []string{halfCloseProto, "binary"}, false, true, "binary", false},
		{"old node", []string{halfCloseProto, "binary"}, true, false, "binary", false},
		{"legacy binary client", []string{"binary"}, true, true, "binary", false},
		{"legacy raw client", nil, true, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.cfg.Token = "test-token"
			h.store = newMeshStore()
			h.cfg.Machines = []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}
			h.startDevices(t.Context())
			connectDone := make(chan struct{}, 8)
			routes := h.routes()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/connect") {
					defer func() { connectDone <- struct{}{} }()
				}
				routes.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			box := newMeshNode("uid-box", "box")
			box.portHalfClose = tc.newNode
			wrap := func(d assistant.Devices) assistant.Devices {
				if !tc.newManager {
					return legacyPortManager{d}
				}
				return d
			}
			startTestManagerDialing(t, h, srv, func(string) func(context.Context) (net.Conn, error) {
				return box.dialer(h)
			}, "", wrap)
			m := mirror(t, h, "box")
			eventually(t, 5*time.Second, "box is ready to forward ports", func() bool { return m.portStreams() != nil })
			box.mu.Lock()
			nodeMux := box.conns[len(box.conns)-1].mux
			box.mu.Unlock()
			hubMux := m.portStreams()

			awaitBridgeClosed := func(label string) {
				t.Helper()
				select {
				case <-connectDone:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: hub bridgeStream handler did not exit", label)
				}
				eventually(t, 5*time.Second, label+": both muxes retire stream", func() bool {
					return hubMux.Len() == 0 && nodeMux.Len() == 0
				})
			}

			dialWS := func(port int) *websocket.Conn {
				t.Helper()
				h.ports.note("box", port)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/machines/box/ports/" + strconv.Itoa(port) + "/connect"
				ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
					Subprotocols: tc.offer,
					HTTPHeader: http.Header{
						"Authorization":              {"Bearer test-token"},
						"X-Persona-Client-Protocol":  {"2"},
						"X-Persona-Min-Hub-Protocol": {"1"},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ws.CloseNow() })
				if ws.Subprotocol() != tc.wantProto {
					t.Fatalf("selected subprotocol %q, want %q", ws.Subprotocol(), tc.wantProto)
				}
				return ws
			}

			// 1. Client write half-close: upstream waits for EOF before replying.
			func() {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				ln := portTestListener(t)
				ws := dialWS(ln.Addr().(*net.TCPAddr).Port)
				upstream := portTestAccept(t, ln)

				if err := ws.Write(ctx, websocket.MessageBinary, []byte("request")); err != nil {
					t.Fatal(err)
				}
				if tc.wantHalfClose {
					if err := ws.Write(ctx, websocket.MessageText, []byte(eofControl)); err != nil {
						t.Fatal(err)
					}
					if got, err := io.ReadAll(upstream); err != nil || string(got) != "request" {
						t.Fatalf("upstream read through client EOF: %q, %v", got, err)
					}
					if _, err := io.WriteString(upstream, "response"); err != nil {
						t.Fatal(err)
					}
					if err := upstream.CloseWrite(); err != nil {
						t.Fatal(err)
					}
					if got := readUntilEOF(t, ctx, ws); got != "response" {
						t.Fatalf("client read through upstream EOF: %q, want %q", got, "response")
					}
					_ = ws.Close(websocket.StatusNormalClosure, "")
				} else {
					_ = ws.Close(websocket.StatusNormalClosure, "")
					if got, err := io.ReadAll(upstream); err != nil || string(got) != "request" {
						t.Fatalf("legacy upstream read: %q, %v", got, err)
					}
				}
				awaitBridgeClosed("client half-close")
			}()

			if !tc.wantHalfClose {
				return
			}

			// 2. Upstream write half-close first: client reads response to EOF, then finishes writing.
			func() {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				ln2 := portTestListener(t)
				ws2 := dialWS(ln2.Addr().(*net.TCPAddr).Port)
				upstream2 := portTestAccept(t, ln2)

				if _, err := io.WriteString(upstream2, "hello"); err != nil {
					t.Fatal(err)
				}
				if err := upstream2.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				if got := readUntilEOF(t, ctx, ws2); got != "hello" {
					t.Fatalf("client read upstream half-close: %q, want %q", got, "hello")
				}
				if err := ws2.Write(ctx, websocket.MessageBinary, []byte("ack")); err != nil {
					t.Fatal(err)
				}
				if err := ws2.Write(ctx, websocket.MessageText, []byte(eofControl)); err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(upstream2); err != nil || string(got) != "ack" {
					t.Fatalf("upstream read client bytes after upstream half-close: %q, %v", got, err)
				}
				_ = ws2.Close(websocket.StatusNormalClosure, "")
				awaitBridgeClosed("reverse half-close")
			}()

			// 3. Client aborts while waiting for upstream response after sending EOF.
			func() {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				ln3 := portTestListener(t)
				ws3 := dialWS(ln3.Addr().(*net.TCPAddr).Port)
				upstream3 := portTestAccept(t, ln3)

				if err := ws3.Write(ctx, websocket.MessageBinary, []byte("wait")); err != nil {
					t.Fatal(err)
				}
				if err := ws3.Write(ctx, websocket.MessageText, []byte(eofControl)); err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(upstream3); err != nil || string(got) != "wait" {
					t.Fatalf("upstream read before client abort: %q, %v", got, err)
				}
				if err := ws3.CloseNow(); err != nil {
					t.Fatal(err)
				}
				awaitBridgeClosed("client abort after EOF")
				// Verify the node-side TCP peer was actually torn down by writing on the still-open
				// write direction (calling Read after prior EOF would only re-read the earlier FIN).
				_ = upstream3.SetWriteDeadline(time.Now().Add(2 * time.Second))
				var writeErr error
				payload := bytes.Repeat([]byte("x"), 4096)
				for range 64 {
					if _, err := upstream3.Write(payload); err != nil {
						writeErr = err
						break
					}
				}
				if writeErr == nil || errors.Is(writeErr, os.ErrDeadlineExceeded) {
					t.Fatalf("expected non-timeout write failure on closed upstream TCP socket, got %v", writeErr)
				}
			}()
		})
	}
}

type portHalfCloseFixtureDoc struct {
	Version      int    `json:"version"`
	Subprotocol  string `json:"subprotocol"`
	EOFMessage   string `json:"eof_message"`
	MaxBytes     int    `json:"max_bytes"`
	ControlCases []struct {
		Name     string `json:"name"`
		Input    string `json:"input"`
		Expected struct {
			Valid bool `json:"valid"`
		} `json:"expected"`
	} `json:"control_cases"`
	SequenceCases []struct {
		Name   string `json:"name"`
		Frames []struct {
			Kind    string `json:"kind"`
			Payload string `json:"payload"`
		} `json:"frames"`
		Expected struct {
			Abort        bool   `json:"abort"`
			EOFDelivered bool   `json:"eof_delivered"`
			Data         string `json:"data"`
		} `json:"expected"`
	} `json:"sequence_cases"`
}

func loadPortHalfCloseFixtures(t *testing.T) portHalfCloseFixtureDoc {
	t.Helper()
	raw, err := os.ReadFile("../../../spec/fixtures/port-halfclose/control_frames.json")
	if err != nil {
		t.Fatalf("read shared port-halfclose fixtures: %v", err)
	}
	var doc portHalfCloseFixtureDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode shared port-halfclose fixtures: %v", err)
	}
	if doc.Version != 1 || len(doc.ControlCases) == 0 || len(doc.SequenceCases) == 0 {
		t.Fatalf("unexpected fixture doc: version=%d control=%d seq=%d", doc.Version, len(doc.ControlCases), len(doc.SequenceCases))
	}
	return doc
}

func TestPortHalfCloseControlFrameFixtures(t *testing.T) {
	doc := loadPortHalfCloseFixtures(t)
	if doc.Subprotocol != portHalfCloseSubprotocol || doc.EOFMessage != portHalfCloseEOFMessage || doc.MaxBytes != portControlMaxBytes {
		t.Fatalf("fixture constants mismatch: got (%q,%q,%d)", doc.Subprotocol, doc.EOFMessage, doc.MaxBytes)
	}
	for _, tc := range doc.ControlCases {
		t.Run(tc.Name, func(t *testing.T) {
			err := readPortControlEOF(bytes.NewReader([]byte(tc.Input)))
			gotValid := err == nil
			if gotValid != tc.Expected.Valid {
				t.Fatalf("input %q (len=%d): valid=%v (err=%v), want %v", tc.Input, len(tc.Input), gotValid, err, tc.Expected.Valid)
			}
		})
	}
}

func isPeerEarlyDisconnectErr(err error) bool {
	return errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}

func TestPortHalfCloseViolationTeardownIsImmediate(t *testing.T) {
	doc := loadPortHalfCloseFixtures(t)
	type seqCase struct {
		name   string
		frames []struct {
			kind    string
			payload string
		}
		wantAbort       bool
		wantAbortSubstr string
		wantEOF         bool
		wantData        string
	}
	wantSubstrByFixture := map[string]string{
		"single_eof_after_data":        "",
		"duplicate_eof_aborts":         "after eof",
		"binary_after_eof_aborts":      "after eof",
		"invalid_first_frame_aborts":   "unexpected port control",
		"oversized_first_frame_aborts": "port control message too large",
	}
	cases := make([]seqCase, 0, len(doc.SequenceCases)+1)
	for _, sc := range doc.SequenceCases {
		wantSubstr, ok := wantSubstrByFixture[sc.Name]
		if !ok {
			t.Fatalf("missing expected abort-reason mapping for fixture sequence %q", sc.Name)
		}
		c := seqCase{
			name:            sc.Name,
			wantAbort:       sc.Expected.Abort,
			wantAbortSubstr: wantSubstr,
			wantEOF:         sc.Expected.EOFDelivered,
			wantData:        sc.Expected.Data,
		}
		for _, f := range sc.Frames {
			c.frames = append(c.frames, struct {
				kind    string
				payload string
			}{kind: f.Kind, payload: f.Payload})
		}
		cases = append(cases, c)
	}
	// Large unread oversized text frame (128 KiB) must abort immediately due to control-frame size limit
	// without draining or waiting on Close handshake.
	cases = append(cases, seqCase{
		name: "large_unread_oversized_text_frame_aborts_immediately",
		frames: []struct {
			kind    string
			payload string
		}{{kind: "text", payload: `{"t":"eof"}` + strings.Repeat(" ", 128<<10)}},
		wantAbort:       true,
		wantAbortSubstr: "port control message too large",
		wantEOF:         false,
		wantData:        "",
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			var doneOnce sync.Once
			var aborted atomic.Bool
			var violated atomic.Bool
			var gotEOF atomic.Bool
			var gotData strings.Builder
			abortErrCh := make(chan error, 1)
			recordAbortErr := func(err error) {
				if err == nil {
					return
				}
				select {
				case abortErrCh <- err:
				default:
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					http.NotFound(w, r)
					return
				}
				defer doneOnce.Do(func() { close(done) })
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
				conn = newWSHalfCloseConn(ctx, c, cancel, func(err error) {
					aborted.Store(true)
					recordAbortErr(err)
					_ = conn.Close()
				})
				defer func() {
					conn.wait()
					conn.mu.Lock()
					violated.Store(conn.violated)
					conn.mu.Unlock()
				}()
				defer conn.Close()

				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						gotData.Write(buf[:n])
					}
					if err == nil {
						continue
					}
					if errors.Is(err, io.EOF) {
						gotEOF.Store(true)
						if !tc.wantAbort {
							_ = conn.CloseWrite()
							_ = conn.Close()
							return
						}
						// Wait for violation abort triggered by the second frame.
						select {
						case <-ctx.Done():
						case <-time.After(2 * time.Second):
							t.Errorf("timed out waiting for post-EOF violation abort")
						}
						return
					}
					aborted.Store(true)
					recordAbortErr(err)
					_ = conn.Close()
					return
				}
			}))
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
				Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()

			for i, f := range tc.frames {
				typ := websocket.MessageText
				if f.kind == "binary" {
					typ = websocket.MessageBinary
				}
				err := ws.Write(ctx, typ, []byte(f.payload))
				if err != nil {
					// A 128 KiB unread oversized frame may observe an early peer disconnect once the server
					// aborts after reading the first 257 bytes; restrict leniency strictly to explicit
					// peer-close errors on oversized (> 64 KiB) frames, and reject any error on small frames.
					if len(f.payload) <= 64<<10 || !isPeerEarlyDisconnectErr(err) {
						t.Fatalf("write frame %d (%s, %d bytes): %v", i, f.kind, len(f.payload), err)
					}
				}
			}
			if !tc.wantAbort {
				// Read server's EOF control frame and complete normal closure.
				typ, b, err := ws.Read(ctx)
				if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
					t.Fatalf("expected server EOF frame, got (%v, %q, %v)", typ, b, err)
				}
				_ = ws.Close(websocket.StatusNormalClosure, "")
			}

			// Teardown must complete well under CloseRead's 15s / Close's 5s timers.
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("server handler blocked on teardown (>2s) for sequence %s", tc.name)
			}
			if aborted.Load() != tc.wantAbort {
				t.Fatalf("aborted=%v, want %v", aborted.Load(), tc.wantAbort)
			}
			if violated.Load() != tc.wantAbort {
				t.Fatalf("violated=%v, want %v", violated.Load(), tc.wantAbort)
			}
			if tc.wantAbort {
				select {
				case abortErr := <-abortErrCh:
					if !strings.Contains(abortErr.Error(), tc.wantAbortSubstr) {
						t.Fatalf("abort error %q does not match expected violation reason %q", abortErr, tc.wantAbortSubstr)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("expected abort error containing %q, got none", tc.wantAbortSubstr)
				}
			} else {
				select {
				case abortErr := <-abortErrCh:
					t.Fatalf("unexpected abort error on graceful sequence: %v", abortErr)
				default:
				}
			}
			if gotEOF.Load() != tc.wantEOF {
				t.Fatalf("eofDelivered=%v, want %v", gotEOF.Load(), tc.wantEOF)
			}
			if gotData.String() != tc.wantData {
				t.Fatalf("data=%q, want %q", gotData.String(), tc.wantData)
			}
			// Verify the client-side underlying connection actually closes (excluding timeout/cancel).
			rctx, rcancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer rcancel()
			if _, _, err := ws.Read(rctx); err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Fatalf("expected underlying websocket connection to be closed, got err=%v", err)
			}
		})
	}
}

func TestPortHalfCloseWriteFailureStateTransitions(t *testing.T) {
	done := make(chan struct{})
	var firstErr, secondErr, writeAfterErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.NotFound(w, r)
			return
		}
		defer close(done)
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
			Subprotocols:       []string{portHalfCloseSubprotocol},
		})
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		conn := newWSHalfCloseConn(ctx, c, cancel, nil)
		defer conn.wait()
		defer conn.Close()
		// Close underlying transport before CloseWrite so writing {"t":"eof"} fails.
		_ = c.CloseNow()
		firstErr = conn.CloseWrite()
		secondErr = conn.CloseWrite()
		_, writeAfterErr = conn.Write([]byte("after-fail"))
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not complete")
	}
	if firstErr == nil {
		t.Fatal("expected first CloseWrite to fail on closed transport")
	}
	if secondErr == nil {
		t.Fatal("second CloseWrite after failed EOF write must not return nil")
	}
	if writeAfterErr == nil {
		t.Fatal("Write after failed CloseWrite must fail")
	}
}

func TestPortHalfClosePostEOFViolationRaceAndPartialPayload(t *testing.T) {
	t.Run("trailing violation frame immediately after bidirectional EOF", func(t *testing.T) {
		done := make(chan struct{})
		violatedCh := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				http.NotFound(w, r)
				return
			}
			defer close(done)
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
			conn := newWSHalfCloseConn(ctx, c, cancel, func(abortErr error) {
				select {
				case violatedCh <- abortErr:
				default:
				}
			})
			defer conn.wait()
			defer conn.Close()

			buf := make([]byte, 64)
			if _, err := conn.Read(buf); !errors.Is(err, io.EOF) {
				t.Errorf("expected io.EOF, got %v", err)
				return
			}
			if err := conn.CloseWrite(); err != nil {
				t.Errorf("CloseWrite: %v", err)
				return
			}
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
			Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()

		// Send valid EOF, wait for server's EOF so bidirectional EOF is established (and server
		// is inside Close()'s gracefulCloseWait), then send a trailing violation frame instead of normal Close.
		if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
			t.Fatal(err)
		}
		typ, b, err := ws.Read(ctx)
		if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
			t.Fatalf("expected server EOF before trailing violation, got (%v, %q, %v)", typ, b, err)
		}
		if err := ws.Write(ctx, websocket.MessageBinary, []byte("illegal-after-eof")); err != nil {
			t.Fatalf("write trailing violation frame: %v", err)
		}

		// Must observe the explicit violation callback (not silent gracefulCloseWait timeout).
		select {
		case err := <-violatedCh:
			if err == nil {
				t.Fatal("expected non-nil violation abort error")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("expected onAbort violation callback after trailing frame, did not fire")
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("handler blocked on trailing violation frame after bidirectional EOF")
		}
		rctx, rcancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer rcancel()
		if _, _, err := ws.Read(rctx); err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatalf("expected closed websocket after violation, got %v", err)
		}
	})

	t.Run("partial oversized fragmented text payload aborts immediately", func(t *testing.T) {
		done := make(chan struct{})
		var aborted atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				http.NotFound(w, r)
				return
			}
			defer close(done)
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
			conn := newWSHalfCloseConn(ctx, c, cancel, nil)
			defer conn.wait()
			defer conn.Close()

			if _, err := conn.Read(make([]byte, 64)); err != nil && !errors.Is(err, io.EOF) {
				aborted.Store(true)
			}
		}))
		t.Cleanup(srv.Close)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
			Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()

		// Stream a fragmented text message whose first flushed fragment (> 4 KiB coder/websocket buffer)
		// already exceeds portControlMaxBytes, leaving FIN=0 (never calling Writer.Close) to prove the hub
		// aborts immediately without waiting for the rest of the message or close handshake.
		mw, err := ws.Writer(ctx, websocket.MessageText)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mw.Write(bytes.Repeat([]byte(" "), 8192)); err != nil {
			t.Fatal(err)
		}

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("hub blocked waiting for unfinished oversized text payload")
		}
		if !aborted.Load() {
			t.Fatal("expected partial oversized text payload to abort")
		}
	})

	t.Run("silent client after bidirectional EOF closes within bounded gracefulCloseWait", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				http.NotFound(w, r)
				return
			}
			defer close(done)
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
				InsecureSkipVerify: true,
				Subprotocols:       []string{portHalfCloseSubprotocol},
			})
			if err != nil {
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			conn := newWSHalfCloseConn(ctx, c, cancel, nil)
			defer conn.wait()
			defer conn.Close()

			if _, err := conn.Read(make([]byte, 64)); !errors.Is(err, io.EOF) {
				t.Errorf("expected io.EOF, got %v", err)
				return
			}
			if err := conn.CloseWrite(); err != nil {
				t.Errorf("CloseWrite: %v", err)
				return
			}
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
			Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()

		if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
			t.Fatal(err)
		}
		typ, b, err := ws.Read(ctx)
		if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
			t.Fatalf("expected server EOF frame, got (%v, %q, %v)", typ, b, err)
		}
		// Deliberately never send a client Close frame; hub must still reclaim well under 5s.
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("hub did not reclaim silent peer within bounded gracefulCloseWait")
		}
		rctx, rcancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer rcancel()
		if _, _, err := ws.Read(rctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected underlying websocket closed after bounded wait, got %v", err)
		}
	})
}

func TestPortHalfCloseTruncatedFragmentedEOFAborts(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Token = "test-token"
	h.store = newMeshStore()
	h.cfg.Machines = []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}
	h.startDevices(t.Context())
	connectDone := make(chan struct{}, 2)
	routes := h.routes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/connect") {
			defer func() { connectDone <- struct{}{} }()
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	box := newMeshNode("uid-box", "box")
	box.portHalfClose = true
	startTestManagerDialing(t, h, srv, func(string) func(context.Context) (net.Conn, error) {
		return box.dialer(h)
	}, "", func(d assistant.Devices) assistant.Devices { return d })
	m := mirror(t, h, "box")
	eventually(t, 5*time.Second, "box ready", func() bool { return m.portStreams() != nil })
	hubMux := m.portStreams()
	box.mu.Lock()
	nodeMux := box.conns[len(box.conns)-1].mux
	box.mu.Unlock()

	ln := portTestListener(t)
	port := ln.Addr().(*net.TCPAddr).Port
	h.ports.note("box", port)

	raw, err := net.DialTimeout("tcp", strings.TrimPrefix(srv.URL, "http://"), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(5 * time.Second))

	req := fmt.Sprintf("GET /api/v1/machines/box/ports/%d/connect HTTP/1.1\r\n"+
		"Host: %s\r\n"+
		"Upgrade: websocket\r\n"+
		"Connection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"+
		"Sec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Protocol: %s, binary\r\n"+
		"Authorization: Bearer test-token\r\n"+
		"X-Persona-Client-Protocol: 2\r\n"+
		"X-Persona-Min-Hub-Protocol: 1\r\n\r\n",
		port, strings.TrimPrefix(srv.URL, "http://"), portHalfCloseSubprotocol)
	if _, err := io.WriteString(raw, req); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(raw)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("upgrade status %q, err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}

	upstream := portTestAccept(t, ln)

	// Prove the full hub route + httpauth middleware upgraded cleanly into wsHalfCloseConn by
	// sending one valid binary frame first and observing it arrive on upstream.
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	writeMaskedFrame := func(dst net.Conn, b0 byte, payload []byte) {
		frame := make([]byte, 2+4+len(payload))
		frame[0] = b0
		frame[1] = 0x80 | byte(len(payload))
		copy(frame[2:6], mask[:])
		for i, b := range payload {
			frame[6+i] = b ^ mask[i%4]
		}
		if _, err := dst.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	writeMaskedFrame(raw, 0x82, []byte("ok")) // FIN=1, opcode=Binary
	got := make([]byte, 2)
	if _, err := io.ReadFull(upstream, got); err != nil || string(got) != "ok" {
		t.Fatalf("expected initial binary frame before truncated EOF, got %q, err=%v", got, err)
	}

	// Send a FIN=0 text frame containing valid {"t":"eof"}, then abruptly close TCP without any FIN=1 continuation.
	writeMaskedFrame(raw, 0x01, []byte(portHalfCloseEOFMessage)) // FIN=0, opcode=Text
	_ = raw.Close()

	// Upstream must NOT stay half-open expecting a reply: the hub must abort the stream immediately
	// (causing upstream's still-open write direction to fail, and both muxes to drop to 0 without waiting for upstream EOF).
	select {
	case <-connectDone:
	case <-time.After(2 * time.Second):
		t.Fatal("hub bridgeStream stayed open after truncated FIN=0 EOF frame")
	}
	eventually(t, 2*time.Second, "both muxes abort truncated FIN=0 stream without upstream closing", func() bool {
		return hubMux.Len() == 0 && nodeMux.Len() == 0
	})
	_ = upstream.SetWriteDeadline(time.Now().Add(2 * time.Second))
	var writeErr error
	for range 64 {
		if _, err := upstream.Write(bytes.Repeat([]byte("y"), 4096)); err != nil {
			writeErr = err
			break
		}
	}
	if writeErr == nil || errors.Is(writeErr, os.ErrDeadlineExceeded) {
		t.Fatalf("expected upstream write failure from aborted stream, got %v", writeErr)
	}

	// Also verify directly at the wsHalfCloseConn seam that Read() itself never returns io.EOF for a FIN=0 truncated control frame.
	var directReadErr error
	directDone := make(chan struct{})
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.NotFound(w, r)
			return
		}
		defer close(directDone)
		c, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
			Subprotocols:       []string{portHalfCloseSubprotocol},
		})
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		conn := newWSHalfCloseConn(ctx, c, cancel, nil)
		defer conn.wait()
		defer conn.Close()
		_, directReadErr = conn.Read(make([]byte, 64))
	}))
	t.Cleanup(directSrv.Close)

	raw2, err := net.DialTimeout("tcp", strings.TrimPrefix(directSrv.URL, "http://"), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw2.Close()
	_ = raw2.SetDeadline(time.Now().Add(5 * time.Second))
	req2 := fmt.Sprintf("GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: %s, binary\r\n\r\n",
		strings.TrimPrefix(directSrv.URL, "http://"), portHalfCloseSubprotocol)
	if _, err := io.WriteString(raw2, req2); err != nil {
		t.Fatal(err)
	}
	br2 := bufio.NewReader(raw2)
	for {
		line, err := br2.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	writeMaskedFrame(raw2, 0x01, []byte(portHalfCloseEOFMessage)) // FIN=0, opcode=Text
	_ = raw2.Close()
	select {
	case <-directDone:
	case <-time.After(2 * time.Second):
		t.Fatal("direct wsHalfCloseConn handler did not exit")
	}
	if directReadErr == nil || errors.Is(directReadErr, io.EOF) {
		t.Fatalf("FIN=0 truncated EOF frame must return non-EOF error, got %v", directReadErr)
	}
}

type blockingCloseReplyConn struct {
	net.Conn
	closeWriteEntered chan struct{}
	closed            chan struct{}
	once              sync.Once
	enterOnce         sync.Once
}

func (c *blockingCloseReplyConn) Write(p []byte) (int, error) {
	// Server-to-client WebSocket Close control frame starts with 0x88 (FIN=1, opcode=opClose).
	if len(p) > 0 && p[0] == 0x88 {
		c.enterOnce.Do(func() { close(c.closeWriteEntered) })
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *blockingCloseReplyConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type blockingCloseReplyRW struct {
	http.ResponseWriter
	enter chan struct{}
}

func (w *blockingCloseReplyRW) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *blockingCloseReplyRW) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	nc, brw, err := w.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	bc := &blockingCloseReplyConn{
		Conn:              nc,
		closeWriteEntered: w.enter,
		closed:            make(chan struct{}),
	}
	// Reset brw.Writer so coder/websocket's writeControl (0x88 Close reply) routes through bc.Write.
	brw.Writer.Reset(bc)
	return bc, brw, nil
}

// TestPortHalfCloseBlockedCloseReplyUnblockedByCloseNow proves that when watchAfterEOF's automatic
// Close reply write (coder/websocket/read.go:360, which uses context.Background() with a 5s timeout)
// blocks on a stalled peer, Close() breaks it immediately on parent cancellation by calling CloseNow()
// before waiting on watchDone.
func TestPortHalfCloseBlockedCloseReplyUnblockedByCloseNow(t *testing.T) {
	closeWriteEntered := make(chan struct{})
	closeDone := make(chan struct{})
	parentCtx, parentCancel := context.WithCancel(t.Context())
	defer parentCancel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.NotFound(w, r)
			return
		}
		defer close(closeDone)
		rw := &blockingCloseReplyRW{ResponseWriter: w, enter: closeWriteEntered}
		c, err := acceptPortWebSocket(rw, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
			Subprotocols:       []string{portHalfCloseSubprotocol},
		})
		if err != nil {
			return
		}
		ctx, done := context.WithCancel(parentCtx)
		defer done()
		conn := newWSHalfCloseConn(ctx, c, done, nil)
		defer conn.wait()
		defer conn.Close()

		if _, err := conn.Read(make([]byte, 64)); !errors.Is(err, io.EOF) {
			t.Errorf("expected io.EOF, got %v", err)
			return
		}
		if err := conn.CloseWrite(); err != nil {
			t.Errorf("CloseWrite: %v", err)
			return
		}
		// Wait until watchAfterEOF has entered the blocked Close reply write, then enter Close().
		select {
		case <-closeWriteEntered:
		case <-time.After(2 * time.Second):
			t.Error("timed out waiting for blocked Close reply write")
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
		t.Fatal(err)
	}
	typ, b, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
		t.Fatalf("expected server EOF, got (%v, %q, %v)", typ, b, err)
	}
	// Trigger client Close(1000) in the background so watchAfterEOF tries to auto-reply with 0x88 and blocks.
	go func() { _ = ws.Close(websocket.StatusNormalClosure, "") }()

	select {
	case <-closeWriteEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("Close reply write was never entered")
	}

	start := time.Now()
	parentCancel()
	select {
	case <-closeDone:
	case <-time.After(1 * time.Second):
		t.Fatal("Close() blocked on stalled Close reply write instead of unblocking via CloseNow()")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Close() took %v to unblock stalled Close reply write, want < 1s", elapsed)
	}
}

// TestPortHalfClosePostEOFProtocolErrorNotIgnored verifies that even after CloseWrite() succeeded
// (wsWriteSent), a non-normal WebSocket error (such as StatusProtocolError) is NOT ignored by watchAfterEOF.
func TestPortHalfClosePostEOFProtocolErrorNotIgnored(t *testing.T) {
	done := make(chan struct{})
	abortCh := make(chan error, 1)
	releaseClose := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.NotFound(w, r)
			return
		}
		defer close(done)
		c, err := acceptPortWebSocket(w, r, &websocket.AcceptOptions{
			InsecureSkipVerify: true,
			Subprotocols:       []string{portHalfCloseSubprotocol},
		})
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		conn := newWSHalfCloseConn(ctx, c, cancel, func(abortErr error) {
			select {
			case abortCh <- abortErr:
			default:
			}
		})
		defer conn.wait()
		defer conn.Close()

		if _, err := conn.Read(make([]byte, 64)); !errors.Is(err, io.EOF) {
			t.Errorf("expected io.EOF, got %v", err)
			return
		}
		if err := conn.CloseWrite(); err != nil {
			t.Errorf("CloseWrite: %v", err)
			return
		}
		select {
		case <-releaseClose:
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
		t.Fatal(err)
	}
	typ, b, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
		t.Fatalf("expected server EOF, got (%v, %q, %v)", typ, b, err)
	}
	// Peer closes with protocol error (1002) instead of normal closure: watchAfterEOF must report abort.
	_ = ws.Close(websocket.StatusProtocolError, "peer protocol failure")

	select {
	case err := <-abortCh:
		if websocket.CloseStatus(err) != websocket.StatusProtocolError {
			t.Fatalf("expected StatusProtocolError in abort callback, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watchAfterEOF silently ignored StatusProtocolError after wsWriteSent")
	}
	close(releaseClose)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not finish")
	}
}

// TestPortHalfClosePostEOFProtocolErrorWithBlockedCloseReplyNotExempted proves that when a peer sends
// StatusProtocolError (1002) and watchAfterEOF's automatic Close reply stalls until Close() breaks it
// via either the 250ms gracefulCloseWait timeout or parent context cancellation (calling cancel() +
// CloseNow()), watchAfterEOF still sets conn.violated and reports the 1002 protocol error via onAbort
// (never silently exempted by localClosed/w.ctx.Err()).
func TestPortHalfClosePostEOFProtocolErrorWithBlockedCloseReplyNotExempted(t *testing.T) {
	cases := []struct {
		name         string
		cancelParent bool
	}{
		{name: "250ms gracefulCloseWait timeout", cancelParent: false},
		{name: "parent context cancellation", cancelParent: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closeWriteEntered := make(chan struct{})
			closeCalled := make(chan struct{})
			done := make(chan struct{})
			abortCh := make(chan error, 1)
			var violated atomic.Bool
			parentCtx, parentCancel := context.WithCancel(t.Context())
			defer parentCancel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					http.NotFound(w, r)
					return
				}
				defer close(done)
				rw := &blockingCloseReplyRW{ResponseWriter: w, enter: closeWriteEntered}
				c, err := acceptPortWebSocket(rw, r, &websocket.AcceptOptions{
					InsecureSkipVerify: true,
					Subprotocols:       []string{portHalfCloseSubprotocol},
				})
				if err != nil {
					return
				}
				ctx, cancel := context.WithCancel(parentCtx)
				defer cancel()
				conn := newWSHalfCloseConn(ctx, c, cancel, func(abortErr error) {
					select {
					case abortCh <- abortErr:
					default:
					}
				})
				defer func() {
					conn.wait()
					conn.mu.Lock()
					violated.Store(conn.violated)
					conn.mu.Unlock()
				}()
				defer conn.Close()

				if _, err := conn.Read(make([]byte, 64)); !errors.Is(err, io.EOF) {
					t.Errorf("expected io.EOF, got %v", err)
					return
				}
				if err := conn.CloseWrite(); err != nil {
					t.Errorf("CloseWrite: %v", err)
					return
				}
				// Wait until watchAfterEOF is blocked inside writeClose(1002), then enter Close().
				select {
				case <-closeWriteEntered:
				case <-time.After(2 * time.Second):
					t.Error("timed out waiting for blocked 1002 Close reply write")
					return
				}
				close(closeCalled)
				_ = conn.Close()
			}))
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
				Subprotocols: []string{portHalfCloseSubprotocol, "binary"},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()

			if err := ws.Write(ctx, websocket.MessageText, []byte(portHalfCloseEOFMessage)); err != nil {
				t.Fatal(err)
			}
			typ, b, err := ws.Read(ctx)
			if err != nil || typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
				t.Fatalf("expected server EOF, got (%v, %q, %v)", typ, b, err)
			}
			go func() { _ = ws.Close(websocket.StatusProtocolError, "stalled reply protocol failure") }()

			select {
			case <-closeCalled:
			case <-time.After(2 * time.Second):
				t.Fatal("Close() after blocked 1002 Close reply write was never entered")
			}
			start := time.Now()
			if tc.cancelParent {
				parentCancel()
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("Close() blocked on stalled 1002 Close reply write")
			}
			if elapsed := time.Since(start); elapsed >= time.Second {
				t.Fatalf("Close() took %v to unblock stalled 1002 Close reply write, want < 1s", elapsed)
			}
			select {
			case err := <-abortCh:
				if websocket.CloseStatus(err) != websocket.StatusProtocolError {
					t.Fatalf("expected StatusProtocolError in abort callback, got %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("1002 StatusProtocolError was silently exempted when Close() broke stalled reply")
			}
			if !violated.Load() {
				t.Fatal("expected conn.violated=true after post-EOF 1002 protocol error")
			}
		})
	}
}

// sameReadEOFConn simulates Go's crypto/tls.(*Conn).Read returning (n>0, io.EOF) on a single Read
// call (e.g. a WebSocket frame immediately followed by TLS close_notify).
type sameReadEOFConn struct {
	net.Conn
	chunk []byte
	sent  bool
}

func (c *sameReadEOFConn) Read(p []byte) (int, error) {
	if !c.sent {
		c.sent = true
		n := copy(p, c.chunk)
		return n, io.EOF
	}
	return 0, io.EOF
}

type sameReadEOFRW struct {
	http.ResponseWriter
	frame []byte
}

func (w *sameReadEOFRW) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sameReadEOFRW) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	nc, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &sameReadEOFConn{Conn: nc, chunk: w.frame}, brw, nil
}

// TestPortHalfCloseSameReadEOFDeliverVsTruncated verifies that when the underlying hijacked conn
// returns (n>0, io.EOF) on the same Read call (as Go crypto/tls does on close_notify):
//   - a complete FIN=1 {"t":"eof"} control frame is accepted and delivers io.EOF cleanly;
//   - a truncated FIN=0 {"t":"eof"} fragment missing its FIN=1 continuation aborts with io.ErrUnexpectedEOF.
func TestPortHalfCloseSameReadEOFDeliverVsTruncated(t *testing.T) {
	makeMaskedTextFrame := func(fin bool, payload string) []byte {
		mask := [4]byte{0x12, 0x34, 0x56, 0x78}
		b0 := byte(0x01) // opcode=Text
		if fin {
			b0 |= 0x80
		}
		frame := make([]byte, 2+4+len(payload))
		frame[0] = b0
		frame[1] = 0x80 | byte(len(payload))
		copy(frame[2:6], mask[:])
		for i := range len(payload) {
			frame[6+i] = payload[i] ^ mask[i%4]
		}
		return frame
	}

	cases := []struct {
		name    string
		fin     bool
		wantEOF bool
	}{
		{name: "complete FIN=1 eof with same-read io.EOF delivers io.EOF", fin: true, wantEOF: true},
		{name: "truncated FIN=0 eof with same-read io.EOF aborts", fin: false, wantEOF: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := makeMaskedTextFrame(tc.fin, portHalfCloseEOFMessage)
			var readErr error
			done := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					http.NotFound(w, r)
					return
				}
				defer close(done)
				rw := &sameReadEOFRW{ResponseWriter: w, frame: frame}
				c, err := acceptPortWebSocket(rw, r, &websocket.AcceptOptions{
					InsecureSkipVerify: true,
					Subprotocols:       []string{portHalfCloseSubprotocol},
				})
				if err != nil {
					readErr = err
					return
				}
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				conn := newWSHalfCloseConn(ctx, c, cancel, nil)
				defer conn.wait()
				defer conn.Close()
				_, readErr = conn.Read(make([]byte, 64))
			}))
			t.Cleanup(srv.Close)

			raw, err := net.DialTimeout("tcp", strings.TrimPrefix(srv.URL, "http://"), 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
			req := fmt.Sprintf("GET / HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: %s, binary\r\n\r\n",
				strings.TrimPrefix(srv.URL, "http://"), portHalfCloseSubprotocol)
			if _, err := io.WriteString(raw, req); err != nil {
				t.Fatal(err)
			}
			br := bufio.NewReader(raw)
			statusLine, err := br.ReadString('\n')
			if err != nil || !strings.Contains(statusLine, "101") {
				t.Fatalf("upgrade status %q, err=%v", statusLine, err)
			}
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					t.Fatal(err)
				}
				if line == "\r\n" {
					break
				}
			}

			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not complete")
			}
			if tc.wantEOF {
				if !errors.Is(readErr, io.EOF) {
					t.Fatalf("complete FIN=1 frame with same-read io.EOF must deliver io.EOF, got %v", readErr)
				}
			} else {
				if readErr == nil || errors.Is(readErr, io.EOF) || !errors.Is(readErr, io.ErrUnexpectedEOF) {
					t.Fatalf("truncated FIN=0 frame with same-read io.EOF must abort with io.ErrUnexpectedEOF, got %v", readErr)
				}
			}
		})
	}
}
