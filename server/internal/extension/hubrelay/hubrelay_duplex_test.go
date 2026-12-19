package hubrelay

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/testkit"
)

// An extension's call to the hub with a body gets the hub's whole answer even when the relay's transport is slow to
// finish with the body: it reads a body up to its length and then once more to see it end, and the relay's HTTP/1
// server closed the body as the answer started, cutting the answer off (#28469). testkit.HoldBodyEnd makes that order
// certain.
func TestRelayBodyOutlivesTheAnswer(t *testing.T) {
	answer := bytes.Repeat([]byte("abcdefghijklmnopq"), 40<<10)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a node's port probe (node/ports.go), not this test's client
			http.NotFound(w, r)
			return
		}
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
	}))
	defer hub.Close()
	h, err := Handler(Options{Hub: hub.URL, Manager: "work", Knows: func(tok string) bool { return tok == "pext_x" }})
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(testkit.HoldBodyEnd(h))
	defer relay.Close()
	c := &http.Client{Transport: &http.Transport{Proxy: nil}}
	for i := range 3 {
		req, _ := http.NewRequest(http.MethodPost, relay.URL+"/api/v1/notify", strings.NewReader(`{"text":"Good morning"}`))
		req.Header.Set("Authorization", "Bearer pext_x")
		req.Header.Set(extwire.HeaderManagerProof, "v1,m=work,t=1,n=AAAAAAAAAAAAAAAAAAAAAA,s=x")
		res, err := c.Do(req)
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
