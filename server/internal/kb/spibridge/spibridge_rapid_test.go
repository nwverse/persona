package spibridge

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

// TestParseEndpointConfigPropertyInvariants verifies the fail-closed endpoint parser and
// local transport gate across arbitrary generated URLs, paths, token files, and timeouts.
// Every accepted configuration must satisfy strict local-only invariants (literal 127.0.0.1 / ::1
// HTTP with valid port and no path/query/fragment/userinfo, or clean absolute unix:/// socket
// path with no traversal or control chars), and every non-local or malformed input must be rejected.
func TestParseEndpointConfigPropertyInvariants(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		endpoint := drawCandidateEndpoint(rt)
		tokenFile := drawCandidatePath(rt, true)
		timeoutMS := rapid.IntRange(-1000, MaxTimeoutMS+5000).Draw(rt, "timeout_ms")

		cfg := kbwire.SPIEndpointConfig{
			Endpoint:  endpoint,
			TokenFile: tokenFile,
			TimeoutMS: timeoutMS,
		}

		ep, err := parseEndpointConfig("kb.spi.blob_codec", cfg)
		valErr := ValidateConfig(&kbwire.SPIConfig{BlobCodec: &cfg})
		if (err == nil) != (valErr == nil) {
			rt.Fatalf("parseEndpointConfig err=%v disagreed with ValidateConfig err=%v for %+v", err, valErr, cfg)
		}

		if err != nil {
			return
		}

		// Invariant 1: timeout must be strictly within (0, MaxTimeout].
		if timeoutMS < 0 || timeoutMS > MaxTimeoutMS {
			rt.Fatalf("accepted out-of-range timeout_ms=%d", timeoutMS)
		}
		if ep.timeout <= 0 || ep.timeout > MaxTimeout {
			rt.Fatalf("resolved timeout=%v out of bounds (0, %v]", ep.timeout, MaxTimeout)
		}

		// Invariant 2: no control characters anywhere in raw input.
		if hasControlChar(cfg.Endpoint) || hasControlChar(cfg.TokenFile) {
			rt.Fatalf("accepted control characters in %+v", cfg)
		}

		// Invariant 3: optional token_file must be absolute, non-root, and traversal-free.
		if ep.tokenFile != "" {
			if !filepath.IsAbs(ep.tokenFile) || hasTraversalSegment(ep.tokenFile) {
				rt.Fatalf("accepted unsafe token_file %q", ep.tokenFile)
			}
		}

		// Invariant 4: transport target must be either an absolute traversal-free Unix socket
		// or a strict literal loopback HTTP URL (127.0.0.1 or ::1) with no userinfo/query/fragment/path.
		if ep.isUnix {
			if !strings.HasPrefix(strings.TrimSpace(cfg.Endpoint), "unix://") {
				rt.Fatalf("isUnix true for non-unix endpoint %q", cfg.Endpoint)
			}
			if !filepath.IsAbs(ep.unixPath) || hasTraversalSegment(ep.unixPath) || filepath.Clean(ep.unixPath) == "/" {
				rt.Fatalf("accepted unsafe unix socket path %q from %q", ep.unixPath, cfg.Endpoint)
			}
			if strings.ContainsAny(cfg.Endpoint, "?#@") {
				rt.Fatalf("accepted forbidden URL delimiter in unix endpoint %q", cfg.Endpoint)
			}
			return
		}

		u, parseErr := url.Parse(ep.baseURL)
		if parseErr != nil {
			rt.Fatalf("accepted endpoint produced unparseable baseURL %q: %v", ep.baseURL, parseErr)
		}
		if u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			rt.Fatalf("accepted HTTP baseURL %q violated strict HTTP invariants (raw=%q)", ep.baseURL, cfg.Endpoint)
		}
		host, portStr, splitErr := net.SplitHostPort(u.Host)
		if splitErr != nil || portStr == "" {
			rt.Fatalf("accepted HTTP baseURL %q without host:port", ep.baseURL)
		}
		addr, addrErr := netip.ParseAddr(host)
		if addrErr != nil || !isStrictLoopback(addr) {
			rt.Fatalf("accepted non-loopback host %q (raw=%q)", host, cfg.Endpoint)
		}
	})
}

// TestParseEndpointConfigPropertyRejectsAllNonLoopbackAndMalformed generates explicitly forbidden
// classes (non-loopback IPs, hostnames including localhost, non-http/unix schemes, userinfo,
// traversal segments, queries, fragments, control chars, out-of-range timeouts) and asserts
// unconditional fail-closed rejection.
func TestParseEndpointConfigPropertyRejectsAllNonLoopbackAndMalformed(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 7).Draw(rt, "rejection_class")
		var cfg kbwire.SPIEndpointConfig
		switch kind {
		case 0:
			// Arbitrary non-127.0.0.1 IPv4 address.
			a := rapid.Uint8Range(0, 255).Draw(rt, "a")
			b := rapid.Uint8Range(0, 255).Draw(rt, "b")
			c := rapid.Uint8Range(0, 255).Draw(rt, "c")
			d := rapid.Uint8Range(0, 255).Draw(rt, "d")
			if a == 127 && b == 0 && c == 0 && d == 1 {
				d = 2
			}
			port := rapid.IntRange(1, 65535).Draw(rt, "port")
			cfg.Endpoint = fmt.Sprintf("http://%d.%d.%d.%d:%d", a, b, c, d, port)
		case 1:
			// DNS hostnames (including localhost) must never be accepted.
			host := rapid.SampledFrom([]string{"localhost", "LOCALHOST", "example.com", "127.0.0.1.nip.io", "internal.local"}).Draw(rt, "host")
			port := rapid.IntRange(1, 65535).Draw(rt, "port")
			cfg.Endpoint = fmt.Sprintf("http://%s:%d", host, port)
		case 2:
			// Disallowed schemes (including https).
			scheme := rapid.SampledFrom([]string{"https", "ws", "wss", "file", "ftp", "tcp", "unix+http"}).Draw(rt, "scheme")
			cfg.Endpoint = scheme + "://127.0.0.1:8080"
		case 3:
			// Userinfo on loopback HTTP or Unix socket.
			user := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "user")
			if rapid.Bool().Draw(rt, "unix") {
				cfg.Endpoint = fmt.Sprintf("unix://%s@/tmp/kb.sock", user)
			} else {
				cfg.Endpoint = fmt.Sprintf("http://%s@127.0.0.1:8080", user)
			}
		case 4:
			// Path traversal in unix endpoint or token_file.
			seg := rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "seg")
			if rapid.Bool().Draw(rt, "in_token") {
				cfg.Endpoint = "http://127.0.0.1:8080"
				cfg.TokenFile = fmt.Sprintf("/tmp/%s/../secret.token", seg)
			} else {
				cfg.Endpoint = fmt.Sprintf("unix:///tmp/%s/../kb.sock", seg)
			}
		case 5:
			// Query, fragment, or non-empty path on HTTP loopback.
			suffix := rapid.SampledFrom([]string{"/api", "/v1", "?a=1", "#frag", "/?a=1"}).Draw(rt, "suffix")
			cfg.Endpoint = "http://127.0.0.1:8080" + suffix
		case 6:
			// Control characters (including trailing newline/tab/NUL) in endpoint or token_file.
			ctrl := string(byte(rapid.SampledFrom([]int{0x00, 0x09, 0x0a, 0x0d, 0x1b, 0x7f}).Draw(rt, "ctrl")))
			if rapid.Bool().Draw(rt, "in_token") {
				cfg.Endpoint = "http://127.0.0.1:8080"
				cfg.TokenFile = "/tmp/spi.token" + ctrl
			} else {
				cfg.Endpoint = "http://127.0.0.1:8080" + ctrl
			}
		case 7:
			// Out-of-bounds timeout_ms.
			cfg.Endpoint = "http://127.0.0.1:8080"
			if rapid.Bool().Draw(rt, "negative") {
				cfg.TimeoutMS = -rapid.IntRange(1, 10000).Draw(rt, "neg")
			} else {
				cfg.TimeoutMS = MaxTimeoutMS + rapid.IntRange(1, 100000).Draw(rt, "over")
			}
		}

		if err := ValidateConfig(&kbwire.SPIConfig{BlobCodec: &cfg}); err == nil {
			rt.Fatalf("ValidateConfig unexpectedly accepted forbidden config (class %d): %+v", kind, cfg)
		}
	})
}

// TestParseEndpointConfigRegressions preserves concrete edge cases discovered during parser
// hardening (such as trailing control characters stripped by TrimSpace or escaped traversal).
func TestParseEndpointConfigRegressions(t *testing.T) {
	t.Parallel()

	regressions := []kbwire.SPIEndpointConfig{
		// Leading/trailing control characters must be checked before TrimSpace.
		{Endpoint: "http://127.0.0.1:8080\n"},
		{Endpoint: "\thttp://127.0.0.1:8080"},
		{Endpoint: "http://127.0.0.1:8080", TokenFile: "/tmp/token\r"},
		// Percent-encoded traversal in unix:// URL path decodes via url.Parse into ".." and must be rejected.
		{Endpoint: "unix:///tmp/%2e%2e/etc/spi.sock"},
		// Zone-scoped IPv6 loopback must be rejected.
		{Endpoint: "http://[::1%25lo0]:8080"},
		// Empty kb.spi object must fail closed.
	}
	for _, cfg := range regressions {
		if err := ValidateConfig(&kbwire.SPIConfig{BlobCodec: &cfg}); err == nil {
			t.Errorf("regression case unexpectedly accepted: %+v", cfg)
		}
	}
	if err := ValidateConfig(&kbwire.SPIConfig{}); err == nil {
		t.Error("empty SPIConfig unexpectedly accepted")
	}
}

func drawCandidateEndpoint(rt *rapid.T) string {
	switch rapid.IntRange(0, 4).Draw(rt, "ep_shape") {
	case 0:
		// Valid or near-valid loopback HTTP.
		host := rapid.SampledFrom([]string{"127.0.0.1", "[::1]", "localhost", "127.0.0.2", "[::ffff:127.0.0.1]", "10.0.0.1"}).Draw(rt, "host")
		port := rapid.IntRange(0, 70000).Draw(rt, "port")
		scheme := rapid.SampledFrom([]string{"http", "https"}).Draw(rt, "scheme")
		suffix := rapid.SampledFrom([]string{"", "/", "/v1", "?k=v", "#x", "\n"}).Draw(rt, "suffix")
		return fmt.Sprintf("%s://%s:%d%s", scheme, host, port, suffix)
	case 1:
		// Valid or near-valid unix socket URL.
		prefix := rapid.SampledFrom([]string{"unix://", "unix://localhost", "unix://user@"}).Draw(rt, "prefix")
		p := drawCandidatePath(rt, false)
		suffix := rapid.SampledFrom([]string{"", "?q=1", "#f", "\n"}).Draw(rt, "unix_suffix")
		return prefix + p + suffix
	case 2:
		// Userinfo variants.
		return fmt.Sprintf("http://%s@127.0.0.1:8080", rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "u"))
	case 3:
		// Encoded unix traversal.
		return "unix:///var/run/%2e%2e/spi.sock"
	default:
		// Arbitrary fuzzed ASCII string.
		return rapid.String().Draw(rt, "arbitrary_ep")
	}
}

func drawCandidatePath(rt *rapid.T, allowEmpty bool) string {
	if allowEmpty && rapid.Bool().Draw(rt, "empty_path") {
		return ""
	}
	switch rapid.IntRange(0, 4).Draw(rt, "path_shape") {
	case 0:
		return "/tmp/" + rapid.StringMatching(`[a-z0-9._-]{1,12}`).Draw(rt, "clean_name")
	case 1:
		return "/tmp/../" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "trav_name")
	case 2:
		return "relative/" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "rel_name")
	case 3:
		return "/"
	default:
		return rapid.String().Draw(rt, "arbitrary_path")
	}
}

func hasTraversalSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
