package todolist

import (
	"bytes"
	"net/http"
)

// Capture buffers a list response while its dependencies are recorded. It keeps the parent available through
// ResponseController and Unwrap, just as a direct response writer would.
type Capture struct {
	parent http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

// NewCapture starts a buffered response for parent.
func NewCapture(parent http.ResponseWriter) *Capture {
	return &Capture{parent: parent, header: make(http.Header)}
}

// Header returns the captured response headers.
func (capture *Capture) Header() http.Header { return capture.header }

// Unwrap exposes the parent writer to response controllers.
func (capture *Capture) Unwrap() http.ResponseWriter { return capture.parent }

// WriteHeader records the status without sending it.
func (capture *Capture) WriteHeader(status int) { capture.status = status }

// Write appends body bytes without sending them.
func (capture *Capture) Write(body []byte) (int, error) { return capture.body.Write(body) }

// Status returns the captured status; zero means the handler never called WriteHeader.
func (capture *Capture) Status() int { return capture.status }

// Body returns the captured bytes.
func (capture *Capture) Body() []byte { return capture.body.Bytes() }
