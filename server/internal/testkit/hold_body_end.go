package testkit

import (
	"io"
	"net/http"
	"sync"
	"time"
)

// HoldBodyEnd serves next with the end of each request body held back: a read past the body's last byte waits until
// the answer's first flush has gone out (or 10 s, so a handler that never flushes is slow, not hung). That is an order a
// busy machine may run a reverse proxy in, made certain. The proxy's transport reads a body up to its length and then
// once more to see it end (net/http transfer.go), and the upstream may answer in between; Go's HTTP/1 server closes a
// request's unread body as the answer's first bytes go out unless the handler enabled full duplex, so the second read
// fails and the transport drops the upstream connection with the answer half sent:
// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
func HoldBodyEnd(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fw := &firstFlush{ResponseWriter: w, flushed: make(chan struct{})}
		defer fw.done()
		if r.ContentLength > 0 {
			r.Body = &heldEnd{ReadCloser: r.Body, left: r.ContentLength, flushed: fw.flushed}
		}
		next.ServeHTTP(fw, r)
	})
}

// firstFlush closes flushed once the answer has been flushed to the connection, or the handler has returned.
type firstFlush struct {
	http.ResponseWriter
	once    sync.Once
	flushed chan struct{}
}

func (w *firstFlush) done() { w.once.Do(func() { close(w.flushed) }) }

func (w *firstFlush) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
	w.done()
}

// Unwrap lets http.ResponseController reach the server's own writer (full duplex, deadlines, hijacking).
func (w *firstFlush) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// heldEnd passes a body through and holds any read after its last byte until flushed.
type heldEnd struct {
	io.ReadCloser
	left    int64
	flushed <-chan struct{}
}

func (b *heldEnd) Read(p []byte) (int, error) {
	if b.left <= 0 {
		t := time.NewTimer(10 * time.Second)
		select {
		case <-b.flushed:
		case <-t.C:
		}
		t.Stop()
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}
