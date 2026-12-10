package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// heldAnswerSize is what the streaming extension answers: more than one flush, as /speak's audio.
const heldAnswerSize = 640 << 10

// heldAnswer is the streaming extension's answer: bytes that are not all alike, so a lost or shifted piece shows.
func heldAnswer() []byte {
	b := make([]byte, heldAnswerSize)
	for i := range b {
		b[i] = 'a' + byte(i%23)
	}
	return b
}

// startStreamingExtension serves an extension on sock that reads each POST's body whole and then streams heldAnswer in
// flushed pieces, as a voice extension's /speak does.
func startStreamingExtension(t *testing.T, sock string) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, map[string]any{"ok": true}) })
	mux.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer := heldAnswer()
		w.WriteHeader(http.StatusOK)
		for len(answer) > 0 {
			piece := answer[:min(len(answer), 16<<10)]
			answer = answer[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
}

// heldServer serves hub's routes over HTTP/1.1 only, as the plain listener and a front proxy reach the hub, with the end
// of each request body held back until the answer has started (testkit.HoldBodyEnd).
func heldServer(t *testing.T, hub *voiceMeshHub) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(testkit.HoldBodyEnd(idleBodies(hub.h.routes())))
	srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, publicProxyKey{}, true)
	}
	srv.StartTLS() // EnableHTTP2 is off: HTTP/1.1
	t.Cleanup(srv.Close)
	return srv
}

// A request with a body that a hub passes on gets the whole answer even when the proxy's transport is slow to finish
// with the body. The transport reads a body up to its length and then once more to see it end; on a busy machine the
// answer could come in between, and Go's HTTP/1 server closed the body as the answer's first bytes went out: the second
// read failed, the transport dropped its connection and the answer was cut off. testkit.HoldBodyEnd makes that order
// certain: before the fix each case here failed. The extension's own proxy in the manager is extmgr's
// TestRelayedBodyOutlivesTheAnswer.
func TestHubRelayedBodyOutlivesTheAnswer(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "stream.sock")
	startStreamingExtension(t, sock)
	center := startVoiceMeshHub(t, hubB, "Center", nil, nil, sock)
	member := startVoiceMeshHub(t, hubA, "Member", nil, nil, "")
	memberTok, _ := member.deviceToken(t, roleFull)
	joinHubs(t, member.testHub, center.testHub)
	member.waitCenter(t, hubB)
	center.waitCenter(t, hubB)
	centerTok, _ := center.deviceToken(t, roleFull)
	waitLocalVoiceReady(t, center, centerTok)
	eventually(t, 15*time.Second, "member token handed over to center", func() bool {
		st, _ := center.do(t, http.MethodGet, "/api/v1/machines", memberTok, "")
		return st == http.StatusOK
	})
	memberHeld, centerHeld := heldServer(t, member), heldServer(t, center)
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	t.Cleanup(client.CloseIdleConnections)

	for _, c := range []struct {
		name, base, token, path string
		body                    int
	}{
		// memberForward → meshForwardTo (peer_http.go): the mesh's proxy streams every body.
		{"a member passes a request on to its center", memberHeld.URL, memberTok, "/api/v1/extensions/voice/stream", 64},
		// serveMemberVoiceRoute (voice_fallback.go) keeps /speak bodies up to voiceSpeakBodyLimit; a larger one streams.
		{"a member passes a large /speak on to its center", memberHeld.URL, memberTok, "/api/v1/extensions/voice/speak", voiceSpeakBodyLimit + 1},
		// relayTo (extensions_link.go) keeps bodies up to relayRetryBodyLimit for a retry; a larger one streams.
		{"a hub relays a large body to its manager", centerHeld.URL, centerTok, "/api/v1/extensions/voice/stream", relayRetryBodyLimit + 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			for i := range 2 {
				req, _ := http.NewRequest(http.MethodPost, c.base+c.path, bytes.NewReader(bytes.Repeat([]byte{'x'}, c.body)))
				req.Header.Set("Authorization", "Bearer "+c.token)
				res, err := client.Do(req)
				if err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
				b, err := io.ReadAll(res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, heldAnswer()) {
					t.Fatalf("request %d: %d, %d of %d bytes, %v", i, res.StatusCode, len(b), heldAnswerSize, err)
				}
			}
		})
	}
}
