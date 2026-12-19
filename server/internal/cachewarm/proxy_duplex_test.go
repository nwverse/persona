package cachewarm

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A request with a body gets an HTTP/1 upstream's whole answer even when the proxy's transport is slow to finish with
// the body: it reads a body up to its length and then once more to see it end, and the proxy's HTTP/1 server closed the
// body as the answer started, cutting the answer off (#28469). testkit.HoldBodyEnd makes that order certain, on the
// handler the proxy's server serves.
func TestProxyBodyOutlivesTheAnswer(t *testing.T) {
	answer := bytes.Repeat([]byte("abcdefghijklmnopq"), 40<<10)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer up.Close()
	p, err := New("session-example", up.URL+"/provider", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	held := httptest.NewServer(testkit.HoldBodyEnd(p.server.Handler))
	defer held.Close()
	base, _ := url.Parse(p.BaseURL())
	for i := range 3 {
		res, err := http.Post(held.URL+base.Path+"/v1/messages/count_tokens", "application/json", strings.NewReader(`{"model":"example"}`))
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
