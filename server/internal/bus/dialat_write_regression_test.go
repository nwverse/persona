package bus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDialAtSchemeTimeoutAndRevokedToken(t *testing.T) {
	t.Run("rejects_invalid_scheme_with_bad_hub_url_error", func(t *testing.T) {
		var calls atomic.Int32
		client := &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return nil, errors.New("should not dial")
			}),
		}
		for _, hub := range []string{"ftp://hub.example:8080", "file://hub.example/tmp"} {
			_, err := DialAt(context.Background(), hub, "tok", client, "/api/v1/relay", "id=1")
			if err == nil || !strings.Contains(err.Error(), "bad hub url") || !strings.Contains(err.Error(), "want http(s)://") {
				t.Fatalf("DialAt(%q) err = %v, want bad hub url scheme error", hub, err)
			}
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("RoundTrip called %d times for invalid schemes, want 0", got)
		}
	})

	t.Run("applies_default_dial_timeout_when_ctx_and_client_are_unbounded", func(t *testing.T) {
		var sawDeadline atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				_, ok := r.Context().Deadline()
				sawDeadline.Store(ok)
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Status:     "403 Forbidden",
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"error":"summary","detail":"relay closed"}`)),
					Request:    r,
				}, nil
			}),
		}
		_, err := DialAt(context.Background(), "http://hub.example:8080", "tok", client, "/api/v1/relay", "id=1")
		if err == nil || !strings.Contains(err.Error(), "relay closed") {
			t.Fatalf("DialAt 403 err = %v, want relay closed", err)
		}
		if !sawDeadline.Load() {
			t.Fatal("DialAt sent upgrade request without a deadline when ctx and client.Timeout were unbounded")
		}
	})

	t.Run("401_revoked_returns_ErrRevoked_and_plain_401_returns_ErrRejected", func(t *testing.T) {
		mkClient := func(payload string) *http.Client {
			return &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Status:     "401 Unauthorized",
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(payload)),
						Request:    r,
					}, nil
				}),
			}
		}

		_, err := DialAt(context.Background(), "http://hub.example:8080", "tok", mkClient(`{"code":"`+CodeTokenRevoked+`"}`), "/api/v1/relay", "id=1")
		if !errors.Is(err, ErrRevoked) || !errors.Is(err, ErrRejected) {
			t.Fatalf("DialAt 401 token_revoked err = %v, want ErrRevoked", err)
		}

		_, err = DialAt(context.Background(), "http://hub.example:8080", "tok", mkClient(`{"error":"unauthorized"}`), "/api/v1/relay", "id=1")
		if !errors.Is(err, ErrRejected) || errors.Is(err, ErrRevoked) {
			t.Fatalf("DialAt 401 plain err = %v, want plain ErrRejected", err)
		}
	})
}

func TestConnWriteBoundsPartialBufferAndReportsWrittenBytes(t *testing.T) {
	t.Run("partial_chunks_exceeding_limit_fail_immediately_and_clear_buffer", func(t *testing.T) {
		ctx := context.Background()
		const limit = 64
		cws, sws := wsPair(t, false)
		sws.SetReadLimit(limit)
		c := newConn(ctx, cws, limit)

		part1 := bytes.Repeat([]byte("a"), 40)
		if n, err := c.Write(part1); n != len(part1) || err != nil {
			t.Fatalf("first partial Write = %d, %v; want %d, nil", n, err, len(part1))
		}
		part2 := bytes.Repeat([]byte("b"), 25) // 40 + 25 = 65 > 64, still no newline
		if n, err := c.Write(part2); n != 0 || !errors.Is(err, rpc.ErrMessageTooLarge) {
			t.Fatalf("over-limit partial Write = %d, %v; want 0, rpc.ErrMessageTooLarge", n, err)
		}
		if len(c.wbuf) != 0 {
			t.Fatalf("wbuf retained %d bytes after over-limit partial rejection, want 0", len(c.wbuf))
		}
		if n, err := c.Write([]byte("after\n")); n != 6 || err != nil {
			t.Fatalf("Write after partial rejection = %d, %v; want 6, nil", n, err)
		}
		if _, got, err := sws.Read(ctx); err != nil || string(got) != "after" {
			t.Fatalf("Read after partial rejection = %q, %v; want %q", got, err, "after")
		}
	})

	t.Run("single_unterminated_write_over_limit_rejected", func(t *testing.T) {
		ctx := context.Background()
		const limit = 64
		cws, sws := wsPair(t, false)
		sws.SetReadLimit(limit)
		c := newConn(ctx, cws, limit)

		over := bytes.Repeat([]byte("z"), limit+1)
		if n, err := c.Write(over); n != 0 || !errors.Is(err, rpc.ErrMessageTooLarge) {
			t.Fatalf("over-limit unterminated Write = %d, %v; want 0, rpc.ErrMessageTooLarge", n, err)
		}
		if len(c.wbuf) != 0 {
			t.Fatalf("wbuf retained %d bytes after rejection, want 0", len(c.wbuf))
		}
		if _, err := c.Write([]byte("ok\n")); err != nil {
			t.Fatalf("Write after rejection failed: %v", err)
		}
		if _, got, err := sws.Read(ctx); err != nil || string(got) != "ok" {
			t.Fatalf("Read after rejection = %q, %v; want %q", got, err, "ok")
		}
	})

	t.Run("multi_line_write_reports_bytes_sent_before_line_error", func(t *testing.T) {
		ctx := context.Background()
		const limit = 64
		cws, sws := wsPair(t, false)
		sws.SetReadLimit(limit)
		c := newConn(ctx, cws, limit)

		first := "first\n"
		payload := append([]byte(first), bytes.Repeat([]byte("x"), limit+1)...)
		payload = append(payload, '\n')
		n, err := c.Write(payload)
		if !errors.Is(err, rpc.ErrMessageTooLarge) {
			t.Fatalf("multi-line Write err = %v, want rpc.ErrMessageTooLarge", err)
		}
		if n != len(first) {
			t.Fatalf("multi-line Write n = %d, want %d (bytes of sent first line)", n, len(first))
		}
		if _, got, rerr := sws.Read(ctx); rerr != nil || string(got) != "first" {
			t.Fatalf("Read first line = %q, %v; want %q", got, rerr, "first")
		}
	})

	t.Run("multi_line_write_reports_bytes_sent_before_oversized_trailing_partial", func(t *testing.T) {
		ctx := context.Background()
		const limit = 64
		cws, sws := wsPair(t, false)
		sws.SetReadLimit(limit)
		c := newConn(ctx, cws, limit)

		first := "first\n"
		payload := append([]byte(first), bytes.Repeat([]byte("y"), limit+1)...)
		n, err := c.Write(payload)
		if !errors.Is(err, rpc.ErrMessageTooLarge) {
			t.Fatalf("multi-line trailing partial Write err = %v, want rpc.ErrMessageTooLarge", err)
		}
		if n != len(first) {
			t.Fatalf("multi-line trailing partial Write n = %d, want %d", n, len(first))
		}
		if len(c.wbuf) != 0 {
			t.Fatalf("wbuf retained %d bytes after oversized trailing partial, want 0", len(c.wbuf))
		}
		if _, got, rerr := sws.Read(ctx); rerr != nil || string(got) != "first" {
			t.Fatalf("Read first line = %q, %v; want %q", got, rerr, "first")
		}
		if _, err := c.Write([]byte("second\n")); err != nil {
			t.Fatalf("Write second failed: %v", err)
		}
		if _, got, rerr := sws.Read(ctx); rerr != nil || string(got) != "second" {
			t.Fatalf("Read second line = %q, %v; want %q", got, rerr, "second")
		}
	})
}
