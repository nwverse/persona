package github

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRetryAfterSecondsBounds(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		name   string
		raw    string
		want   time.Duration
		wantOK bool
	}{
		{name: "exact max seconds", raw: "9223372036", want: 9223372036 * time.Second, wantOK: true},
		{name: "one past max seconds", raw: "9223372037", want: maxDuration, wantOK: true},
		{name: "10 billion seconds", raw: "10000000000", want: maxDuration, wantOK: true},
		{name: "20 billion seconds", raw: "20000000000", want: maxDuration, wantOK: true},
		{name: "beyond int64 range", raw: "99999999999999999999", want: maxDuration, wantOK: true},
		{name: "trimmed positive", raw: " 60 ", want: 60 * time.Second, wantOK: true},
		{name: "zero", raw: "0", want: 0, wantOK: false},
		{name: "negative", raw: "-5", want: 0, wantOK: false},
		{name: "negative beyond int64 range", raw: "-99999999999999999999", want: 0, wantOK: false},
		{name: "http date falls through", raw: time.Now().Add(time.Minute).UTC().Format(http.TimeFormat), want: 0, wantOK: false},
		{name: "empty", raw: "", want: 0, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfterSeconds(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseRetryAfterSeconds(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestRateLimitedPollOverflowRetryAfterClampsAndBlocksLocally(t *testing.T) {
	for _, raw := range []string{"10000000000", "20000000000", "99999999999999999999"} {
		t.Run("Retry-After="+raw, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					_, _ = w.Write([]byte(`{"login":"me"}`))
					return
				}
				hits.Add(1)
				w.Header().Set("Retry-After", raw)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"message":"rate limit"}`))
			}))
			defer srv.Close()

			c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
			c.api = srv.URL
			c.check(context.Background())

			wait, moved, err := c.poll(t.Context())
			if err != nil || moved {
				t.Fatalf("first poll: wait=%v moved=%v err=%v", wait, moved, err)
			}
			const minLongPause = 200 * 365 * 24 * time.Hour
			if wait <= minLongPause {
				t.Fatalf("first poll wait = %v, want > %v", wait, minLongPause)
			}
			if !c.ratesLow() {
				t.Fatal("c.ratesLow() = false, want true")
			}
			if left := c.pauseLeft(); left <= minLongPause {
				t.Fatalf("c.pauseLeft() = %v, want > %v", left, minLongPause)
			}

			again, againMoved, againErr := c.poll(t.Context())
			if againErr != nil || againMoved || again <= minLongPause {
				t.Fatalf("second poll during clamped pause: wait=%v moved=%v err=%v", again, againMoved, againErr)
			}
			if n := hits.Load(); n != 1 {
				t.Fatalf("notifications server hits = %d, want 1 (blocked locally)", n)
			}
		})
	}
}

func TestParsePollIntervalBounds(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "standard", raw: "120", want: 120 * time.Second},
		{name: "trimmed", raw: " 120 ", want: 120 * time.Second},
		{name: "exact max seconds", raw: "9223372036", want: 9223372036 * time.Second},
		{name: "one past max seconds", raw: "9223372037", want: maxDuration},
		{name: "10 billion seconds", raw: "10000000000", want: maxDuration},
		{name: "20 billion seconds", raw: "20000000000", want: maxDuration},
		{name: "beyond int64 range", raw: "99999999999999999999", want: maxDuration},
		{name: "zero", raw: "0", want: pollDefault},
		{name: "negative", raw: "-5", want: pollDefault},
		{name: "negative beyond int64 range", raw: "-99999999999999999999", want: pollDefault},
		{name: "invalid", raw: "abc", want: pollDefault},
		{name: "empty", raw: "", want: pollDefault},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePollInterval(tc.raw); got != tc.want {
				t.Fatalf("parsePollInterval(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPoll304XPollIntervalClampsOverflowAndInvalidValues(t *testing.T) {
	const maxDuration = time.Duration(math.MaxInt64)

	cases := []struct {
		header string
		want   time.Duration
	}{
		{header: "120", want: 120 * time.Second},
		{header: "9223372036", want: 9223372036 * time.Second},
		{header: "9223372037", want: maxDuration},
		{header: "10000000000", want: maxDuration},
		{header: "20000000000", want: maxDuration},
		{header: "99999999999999999999", want: maxDuration},
		{header: "0", want: pollDefault},
		{header: "-5", want: pollDefault},
		{header: "abc", want: pollDefault},
	}

	for _, tc := range cases {
		t.Run("X-Poll-Interval="+tc.header, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					_, _ = w.Write([]byte(`{"login":"me"}`))
					return
				}
				w.Header().Set("X-Poll-Interval", tc.header)
				w.WriteHeader(http.StatusNotModified)
			}))
			defer srv.Close()

			c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
			c.api = srv.URL
			c.check(context.Background())

			wait, moved, err := c.poll(t.Context())
			if err != nil || moved {
				t.Fatalf("poll: wait=%v moved=%v err=%v", wait, moved, err)
			}
			if wait <= 0 || wait != tc.want {
				t.Fatalf("poll wait = %v, want %v (> 0)", wait, tc.want)
			}
		})
	}
}
