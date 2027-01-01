package httpauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/extwire"
)

// ServeRelay bounds individual downstream writes and flushes. Leave the
// connection idle between events, even if the next event takes hours.
func ServeRelay(w http.ResponseWriter, r *http.Request, next http.Handler, timeout time.Duration) {
	stream, finish := newRelayWriter(r.Context(), w, timeout)
	defer finish()
	next.ServeHTTP(stream, r)
}

func newRelayWriter(ctx context.Context, w http.ResponseWriter, timeout time.Duration) (http.ResponseWriter, func()) {
	stream := &relayWriter{ResponseWriter: w, controller: http.NewResponseController(w), ctx: ctx, timeout: timeout}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		stream.mu.Lock()
		defer stream.mu.Unlock()
		if stream.writing {
			_ = stream.controller.SetWriteDeadline(time.Now().Add(-time.Second))
		}
	})
	return stream, func() {
		if !stop() {
			<-done
		}
	}
}

type relayWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	ctx        context.Context
	timeout    time.Duration
	mu         sync.Mutex
	writing    bool
}

func (w *relayWriter) begin() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := context.Cause(w.ctx); err != nil {
		return err
	}
	if err := w.controller.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	w.writing = true
	return nil
}

func (w *relayWriter) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writing = false
	_ = w.controller.SetWriteDeadline(time.Time{})
}

func (w *relayWriter) Write(p []byte) (int, error) {
	if err := w.begin(); err != nil {
		return 0, err
	}
	defer w.end()
	return w.ResponseWriter.Write(p)
}

func (w *relayWriter) FlushError() error {
	if err := w.begin(); err != nil {
		return err
	}
	defer w.end()
	return w.controller.Flush()
}

func (w *relayWriter) Flush()                      { _ = w.FlushError() }
func (w *relayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// WriteKeptResponse serves the stored body with the current request's trace headers.
func WriteKeptResponse(w http.ResponseWriter, header http.Header, body []byte) {
	for name, v := range header {
		if ch := http.CanonicalHeaderKey(name); ch == "X-Request-Id" || ch == causaltrace.HeaderTraceID {
			continue
		}
		w.Header()[name] = slices.Clone(v)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// RelayLocalOwner keeps the local marker's original header semantics. A peer
// cannot substitute a query credential for a local request header.
func RelayLocalOwner(r *http.Request, token string, loopback bool) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return loopback && tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(token)) == 1
}

// SetRelayOrigins supplies only origins established by the transport or trusted peer.
func SetRelayOrigins(r *http.Request, set func(string, string), owner, forwarded, forwardedTLS bool, local func() bool) {
	if owner {
		set(extwire.HeaderOwner, "1")
	}
	if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/login") || strings.HasSuffix(r.URL.Path, "/-/auth/step")) {
		secure := r.TLS != nil
		if forwarded {
			secure = forwardedTLS
		}
		scheme := "https://"
		if !secure {
			scheme = "http://"
		}
		if secure || (!forwarded && local()) {
			if origin, ok := extwire.OAuthOrigin(scheme + r.Host); ok {
				set(extwire.HeaderOAuthOrigin, origin)
			}
		}
	}
	if isExtensionLoopbackAuthStartRequest(r) {
		if !forwarded && local() && r.TLS == nil {
			if origin, ok := extwire.LoopbackOriginFromHost(r.Host); ok {
				set(extwire.HeaderLoopbackOrigin, origin)
			}
		}
	}
}

func isExtensionLoopbackAuthStartRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	p := r.URL.Path
	return (strings.HasPrefix(p, "/api/v1/extensions/") || strings.HasPrefix(p, "/api/v1/plugins/")) &&
		strings.HasSuffix(p, "/-/auth/loopback")
}
