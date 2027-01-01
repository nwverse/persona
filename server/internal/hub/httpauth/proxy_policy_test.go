package httpauth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestProxyProtocolPolicy(t *testing.T) {
	if p, err := (*ProxyProtocolConfig)(nil).Policy(); p != nil || err != nil {
		t.Fatalf("unset: %v, %v", p, err)
	}
	for _, tc := range []struct {
		name      string
		cfg       ProxyProtocolConfig
		err       string
		tls, http bool
		from      string
	}{
		{"default is the TLS port", ProxyProtocolConfig{From: []string{"127.0.0.1/32"}}, "", true, false, "127.0.0.1/32"},
		{"bare address", ProxyProtocolConfig{From: []string{"127.0.0.1", "::1"}}, "", true, false, "127.0.0.1/32,::1/128"},
		{"mapped address", ProxyProtocolConfig{From: []string{"::ffff:127.0.0.1"}}, "", true, false, "127.0.0.1/32"},
		{"HTTP behind a proxy elsewhere", ProxyProtocolConfig{From: []string{"192.0.2.10"}, Listeners: []string{"tls", "HTTP"}}, "", true, true, "192.0.2.10/32"},
		{"HTTP only", ProxyProtocolConfig{From: []string{"192.0.2.10"}, Listeners: []string{"http"}}, "", false, true, "192.0.2.10/32"},
		{"empty", ProxyProtocolConfig{}, "from is empty", false, false, ""},
		{"blank", ProxyProtocolConfig{From: []string{" "}}, "from is empty", false, false, ""},
		{"not an address", ProxyProtocolConfig{From: []string{"proxy.example.com"}}, "not a network", false, false, ""},
		{"everyone, IPv4", ProxyProtocolConfig{From: []string{"0.0.0.0/0"}}, "anyone", false, false, ""},
		{"everyone, IPv6", ProxyProtocolConfig{From: []string{"::/0"}}, "anyone", false, false, ""},
		{"unknown listener", ProxyProtocolConfig{From: []string{"127.0.0.1"}, Listeners: []string{"admin"}}, "not tls or http", false, false, ""},
		{"HTTP with loopback", ProxyProtocolConfig{From: []string{"127.0.0.1/32"}, Listeners: []string{"http"}}, "hub pair", false, false, ""},
		{"HTTP with IPv6 loopback", ProxyProtocolConfig{From: []string{"::1"}, Listeners: []string{"tls", "http"}}, "hub pair", false, false, ""},
		{"HTTP with a range around loopback", ProxyProtocolConfig{From: []string{"127.0.0.0/8"}, Listeners: []string{"http"}}, "hub pair", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := tc.cfg.Policy()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			var from []string
			for _, prefix := range p.From() {
				from = append(from, prefix.String())
			}
			if p.OnTLS() != tc.tls || p.OnHTTP() != tc.http || strings.Join(from, ",") != tc.from {
				t.Fatalf("policy = %+v, want tls=%v http=%v from=%s", p, tc.tls, tc.http, tc.from)
			}
		})
	}
}

func TestReportDoctorProxyConfig(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)

	var oks, probs []string
	recordOK := func(item, detail string) { oks = append(oks, item+": "+detail) }
	recordProb := func(item, detail string) { probs = append(probs, item+": "+detail) }

	ReportDoctorProxyConfig(i18n.En, nil, &TrustedProxyConfig{
		From:                []string{"127.0.0.1/32"},
		AssertionPublicKeys: map[string]string{"k1": pubB64},
		AllowedSubjects:     []string{"owner@example.com"},
	}, ":18662", recordOK, recordProb)
	if len(probs) != 0 || len(oks) != 1 || !strings.Contains(oks[0], "security.trusted_proxy: Accepts Ed25519 JWS assertions in X-Persona-Proxy-Assertion from 127.0.0.1/32 (1 verification key(s))") {
		t.Fatalf("valid trusted_proxy: oks=%v probs=%v", oks, probs)
	}

	oks, probs = nil, nil
	ReportDoctorProxyConfig(i18n.En, nil, &TrustedProxyConfig{
		From:                []string{"0.0.0.0/0"},
		AssertionPublicKeys: map[string]string{"k1": pubB64},
		AllowedSubjects:     []string{"owner@example.com"},
	}, ":18662", recordOK, recordProb)
	if len(oks) != 0 || len(probs) != 1 || !strings.Contains(probs[0], "security.trusted_proxy: Misconfigured") {
		t.Fatalf("invalid trusted_proxy: oks=%v probs=%v", oks, probs)
	}
}
