package managerhost

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

func TestRelayedSamplesExportBudget(t *testing.T) {
	path := strings.TrimPrefix(assistantwire.RouteHealthHistorySamplesExport, "GET ")
	limit := (bus.MaxMessage - 64*1024) / 4 * 3
	chunk := bytes.Repeat([]byte("x"), 64*1024)
	for _, test := range []struct {
		name     string
		size     int
		gzip     bool
		encoded  bool
		wantCode int
	}{
		{"fits", limit, false, false, http.StatusOK},
		{"one byte over", limit + 1, false, false, http.StatusRequestEntityTooLarge},
		{"fits after compression", limit + 1, true, false, http.StatusOK},
		{"already encoded and too large", limit + 1, true, true, http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/x-ndjson")
				if test.encoded {
					writer.Header().Set("Content-Encoding", "identity")
				}
				writer.WriteHeader(http.StatusOK)
				for left := test.size; left > 0; left -= len(chunk) {
					if _, err := writer.Write(chunk[:min(left, len(chunk))]); err != nil {
						return
					}
				}
			})
			request := assistantwire.HTTPRequest{Method: http.MethodGet, Path: path, AcceptBodyGzip: test.gzip}
			reply, err := ServeRelayedHTTP(context.Background(), handler, request, nil, nil)
			if err != nil || reply.Status != test.wantCode {
				t.Fatalf("status = %d, error = %v, want %d", reply.Status, err, test.wantCode)
			}
			if test.wantCode != http.StatusOK {
				if reply.CanonicalHeader().Get("Content-Encoding") != "" || len(reply.Body) > 4096 {
					t.Fatal("oversized download leaked into the error response")
				}
				return
			}
			if !test.gzip {
				if len(reply.Body) != test.size {
					t.Fatalf("got %d bytes, want %d", len(reply.Body), test.size)
				}
				return
			}
			compressed, err := gzip.NewReader(bytes.NewReader(reply.Body))
			if err != nil {
				t.Fatal(err)
			}
			defer compressed.Close()
			if count, err := io.Copy(io.Discard, compressed); err != nil || count != int64(test.size) {
				t.Fatalf("decoded %d bytes, error = %v, want %d", count, err, test.size)
			}
		})
	}
}
