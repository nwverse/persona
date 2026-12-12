package egress

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit"
)

// An extension's plain-HTTP request with a body gets the far server's whole answer even when the transport is slow to
// finish with the body. forward hands the request's own body to the transport, which reads it up to its length and then
// once more to see it end; the proxy's HTTP/1 server closed the body as the answer started, the second read failed and
// the answer was cut off (#28469). testkit.HoldBodyEnd makes that order certain.
func TestForwardBodyOutlivesTheAnswer(t *testing.T) {
	const size = 640 << 10
	answer := bytes.Repeat([]byte("abcdefghijklmnopq"), size/16)
	far := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	defer far.Close()
	p := newProxy(t, strings.TrimPrefix(far.URL, "http://"), nil)
	p.Register("notes", Rule{Hosts: []string{"api.example.com"}})
	held := httptest.NewServer(testkit.HoldBodyEnd(p.handler("notes")))
	defer held.Close()
	c := client(held.URL)
	for i := range 3 {
		res, err := c.Post("http://api.example.com/notes", "application/json", strings.NewReader(`{"text":"Good morning"}`))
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
