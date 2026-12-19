package noderunner

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A runner's tool-gate request with a body gets the node's whole answer even when the forwarder's transport is slow to
// finish with the body: it reads a body up to its length and then once more to see it end, and the forwarder's HTTP/1
// server closed the body as the answer started, cutting the answer off (#28469). testkit.HoldBodyEnd makes that order
// certain, on the handler the forwarder's server serves.
func TestRunnerGateBodyOutlivesTheAnswer(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "gate.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	answer := bytes.Repeat([]byte("abcdefghijklmnopq"), 40<<10)
	node := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		for b := answer; len(b) > 0; {
			piece := b[:min(len(b), 16<<10)]
			b = b[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})}
	go node.Serve(ln)
	defer node.Close()
	gate, _, err := newGateForwarder(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	held := httptest.NewServer(testkit.HoldBodyEnd(gate.Handler))
	defer held.Close()
	for i := range 3 {
		res, err := http.Post(held.URL+"/key/v1/send", "application/json", strings.NewReader(`{"tool":"fixture"}`))
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, answer) {
			t.Fatalf("request %d: %d, %d of %d bytes, %v", i, res.StatusCode, len(b), len(answer), err)
		}
	}
}
