package httpauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestForwardedHTTPSBrowserFacingAndStrictQuotes(t *testing.T) {
	cases := []struct {
		name      string
		xfp       []string
		forwarded []string
		want      bool
	}{
		{
			name: "single X-Forwarded-Proto https accepted",
			xfp:  []string{"https"},
			want: true,
		},
		{
			name: "single X-Forwarded-Proto http rejected",
			xfp:  []string{"http"},
			want: false,
		},
		{
			name: "chained proxy X-Forwarded-Proto https then http preserves browser HTTPS",
			xfp:  []string{"https, http"},
			want: true,
		},
		{
			name: "chained proxy separate X-Forwarded-Proto headers https then http preserves browser HTTPS",
			xfp:  []string{"https", "http"},
			want: true,
		},
		{
			name: "chained proxy browser HTTP then internal HTTPS rejected",
			xfp:  []string{"http, https"},
			want: false,
		},
		{
			name: "chained proxy separate headers browser HTTP then internal HTTPS rejected",
			xfp:  []string{"http", "https"},
			want: false,
		},
		{
			name: "leading empty X-Forwarded-Proto entry rejected",
			xfp:  []string{", https"},
			want: false,
		},
		{
			name:      "empty X-Forwarded-Proto falls back to Forwarded",
			xfp:       []string{""},
			forwarded: []string{"proto=https"},
			want:      true,
		},
		{
			name:      "X-Forwarded-Proto http overrides Forwarded https",
			xfp:       []string{"http"},
			forwarded: []string{"proto=https"},
			want:      false,
		},
		{
			name:      "chained proxy Forwarded https then http preserves browser HTTPS",
			forwarded: []string{"for=203.0.113.1;proto=https, for=198.51.100.2;proto=http"},
			want:      true,
		},
		{
			name:      "chained proxy separate Forwarded headers https then http preserves browser HTTPS",
			forwarded: []string{"for=203.0.113.1;proto=https", "for=198.51.100.2;proto=http"},
			want:      true,
		},
		{
			name:      "chained proxy Forwarded browser HTTP then internal HTTPS rejected",
			forwarded: []string{"proto=http, proto=https"},
			want:      false,
		},
		{
			name:      "leftmost Forwarded element without proto does not fall back to later hop",
			forwarded: []string{"for=203.0.113.1, proto=https"},
			want:      false,
		},
		{
			name:      "quoted proto https accepted",
			forwarded: []string{`for=203.0.113.1;proto="https"`},
			want:      true,
		},
		{
			name:      "quoted comma inside Forwarded parameter ignored when splitting hops",
			forwarded: []string{`by="edge,1";proto=https, proto=http`},
			want:      true,
		},
		{
			name:      "quoted semicolon inside Forwarded parameter ignored when splitting params",
			forwarded: []string{`by="edge;proto=http";proto=https`},
			want:      true,
		},
		{
			name:      "unterminated quote after proto fails closed",
			forwarded: []string{`proto=https;by="unterminated`},
			want:      false,
		},
		{
			name:      "unterminated quote in proto value fails closed",
			forwarded: []string{`for=203.0.113.1;proto="https`},
			want:      false,
		},
		{
			name:      "trailing backslash escape in quoted parameter fails closed",
			forwarded: []string{`proto=https;by="abc\`},
			want:      false,
		},
		{
			name:      "unterminated quote in later Forwarded header fails closed",
			forwarded: []string{"proto=https", `by="unterminated`},
			want:      false,
		},
		{
			name:      "stray trailing characters after quoted proto fail closed",
			forwarded: []string{`proto="https"extra`},
			want:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://hub.example/overview", nil)
			if tc.xfp != nil {
				req.Header["X-Forwarded-Proto"] = append([]string(nil), tc.xfp...)
			}
			if tc.forwarded != nil {
				req.Header["Forwarded"] = append([]string(nil), tc.forwarded...)
			}
			if got := ForwardedHTTPS(req); got != tc.want {
				t.Fatalf("ForwardedHTTPS() = %v, want %v (X-Forwarded-Proto=%q Forwarded=%q)", got, tc.want, tc.xfp, tc.forwarded)
			}
		})
	}
}
