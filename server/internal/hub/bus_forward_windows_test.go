package hub

import "net/http"

// The shared HTTP benchmark needs only the discard writer on Windows. Its
// byte-counting variant is defined alongside the Unix session benchmarks.
type discardResponse struct {
	header http.Header
}

func (d *discardResponse) Header() http.Header {
	if d.header == nil {
		d.header = http.Header{}
	}
	return d.header
}

func (*discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (*discardResponse) WriteHeader(int)             {}
