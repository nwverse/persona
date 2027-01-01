package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

func signHubProxyAssertion(t *testing.T, priv ed25519.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr := map[string]any{"alg": "EdDSA"}
	if kid != "" {
		hdr["kid"] = kid
	}
	hb, err := json.Marshal(hdr)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sig := ed25519.Sign(priv, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestTrustedProxyDisabledByDefaultIgnoresAssertionHeader(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = pub
	h := newTestHub(t)
	h.cfg.Security.TrustedProxy = nil

	var seenHeader string
	protected := h.requestAuth().Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeader = r.Header.Get(httpauth.DefaultProxyAssertionHeader)
		w.WriteHeader(http.StatusOK)
	}))

	now := time.Now()
	tok := signHubProxyAssertion(t, priv, "k1", map[string]any{
		"iss":       "https://proxy.example.com",
		"sub":       "owner@example.com",
		"role":      roleFull,
		"device_id": "web-1",
		"iat":       now.Unix(),
		"exp":       now.Add(30 * time.Second).Unix(),
		"jti":       "jti-disabled",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set(httpauth.DefaultProxyAssertionHeader, tok)
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled trusted_proxy: status = %d, want 401", rec.Code)
	}

	// Even when authenticated via master token on loopback, the assertion header is stripped before downstream handlers.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req2.RemoteAddr = "127.0.0.1:43210"
	req2.Header = admissionHeaders()
	req2.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req2.Header.Set(httpauth.DefaultProxyAssertionHeader, tok)
	rec2 := httptest.NewRecorder()
	protected.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("loopback master token with stray assertion header: status = %d, body = %s, want 200", rec2.Code, rec2.Body.String())
	}
	if seenHeader != "" {
		t.Fatalf("expected assertion header to be stripped downstream, got %q", seenHeader)
	}
}

func TestTrustedProxyStartPublicFailClosedOnInvalidConfig(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)

	for _, tc := range []struct {
		name string
		cfg  *httpauth.TrustedProxyConfig
		want string
	}{
		{
			name: "empty from",
			cfg: &httpauth.TrustedProxyConfig{
				AssertionPublicKeys: map[string]string{"k1": pubB64},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			want: "security.trusted_proxy.from",
		},
		{
			name: "0.0.0.0/0 rejected",
			cfg: &httpauth.TrustedProxyConfig{
				From:                []string{"0.0.0.0/0"},
				AssertionPublicKeys: map[string]string{"k1": pubB64},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			want: "too broad",
		},
		{
			name: "::/0 rejected",
			cfg: &httpauth.TrustedProxyConfig{
				From:                []string{"::/0"},
				AssertionPublicKeys: map[string]string{"k1": pubB64},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			want: "too broad",
		},
		{
			name: "empty keys rejected",
			cfg: &httpauth.TrustedProxyConfig{
				From:            []string{"127.0.0.1/32"},
				AllowedSubjects: []string{"owner@example.com"},
			},
			want: "assertion_public_keys",
		},
		{
			name: "max_ttl_seconds > 60 rejected",
			cfg: &httpauth.TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubB64},
				AllowedSubjects:     []string{"owner@example.com"},
				MaxTTLSeconds:       120,
			},
			want: "max_ttl_seconds",
		},
		{
			name: "empty allowed_subjects rejected",
			cfg: &httpauth.TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubB64},
			},
			want: "allowed_subjects",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.cfg.Security.TrustedProxy = tc.cfg
			err := h.startPublic(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startPublic err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTrustedProxyHubAuthIntegration(t *testing.T) {
	pub1, priv1, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, priv2, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1_700_000_000, 0).UTC()
	h := newTestHub(t)
	h.proofNow = func() time.Time { return now }
	h.cfg.Security.TrustedProxy = &httpauth.TrustedProxyConfig{
		From: []string{"127.0.0.1/32"},
		AssertionPublicKeys: map[string]string{
			"k1": base64.RawURLEncoding.EncodeToString(pub1),
			"k2": base64.StdEncoding.EncodeToString(pub2),
		},
		Issuer:          "https://proxy.example.com",
		AllowedSubjects: []string{"owner@example.com"},
		AllowedRoles:    []string{roleFull, roleAnswer, roleScoped},
		MaxTTLSeconds:   60,
	}
	v, err := httpauth.NewProxyAssertionVerifier(h.cfg.Security.TrustedProxy, h.proofNow)
	if err != nil {
		t.Fatal(err)
	}
	h.public.trustedProxy = v

	var capturedPrincipal principal
	var downstreamHeader string
	protected := h.requestAuth().Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPrincipal = principalOf(r.Context())
		downstreamHeader = r.Header.Get(httpauth.DefaultProxyAssertionHeader)
		w.WriteHeader(http.StatusOK)
	}))

	makeToken := func(priv ed25519.PrivateKey, kid, role, jti string) string {
		return signHubProxyAssertion(t, priv, kid, map[string]any{
			"iss":       "https://proxy.example.com",
			"sub":       "owner@example.com",
			"role":      role,
			"device_id": "browser-42",
			"iat":       now.Unix(),
			"exp":       now.Add(45 * time.Second).Unix(),
			"jti":       jti,
		})
	}

	// 1. Trusted peer with valid assertion + X-Forwarded-For (public classification) succeeds,
	//    maps to non-empty ID (never master token), and strips header downstream.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header = admissionHeaders()
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv1, "k1", roleFull, "jti-ok-1"))
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("trusted peer valid assertion: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if capturedPrincipal.ID != "proxy:browser-42" || capturedPrincipal.Role != roleFull || capturedPrincipal.registeredDevice {
		t.Fatalf("unexpected principal: %+v", capturedPrincipal)
	}
	if downstreamHeader != "" {
		t.Fatalf("assertion header leaked downstream: %q", downstreamHeader)
	}

	// 1b. Confirm master token from the same forwarded proxy peer is still refused (403 master_token_local_only),
	//     while the trusted-proxy principal above has non-empty ID and is distinct from master token.
	reqMaster := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqMaster.RemoteAddr = "127.0.0.1:50001"
	reqMaster.Header = admissionHeaders()
	reqMaster.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqMaster.Header.Set("X-Forwarded-Proto", "https")
	reqMaster.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	recMaster := httptest.NewRecorder()
	protected.ServeHTTP(recMaster, reqMaster)
	if recMaster.Code != http.StatusForbidden || !strings.Contains(recMaster.Body.String(), "master_token_local_only") {
		t.Fatalf("forwarded master token: status = %d, body = %s, want 403 master_token_local_only", recMaster.Code, recMaster.Body.String())
	}

	// 2. Key rotation to k2 works seamlessly.
	reqRot := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqRot.RemoteAddr = "127.0.0.1:50002"
	reqRot.Header = admissionHeaders()
	reqRot.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqRot.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv2, "k2", roleFull, "jti-ok-2"))
	recRot := httptest.NewRecorder()
	protected.ServeHTTP(recRot, reqRot)
	if recRot.Code != http.StatusOK {
		t.Fatalf("rotated key assertion: status = %d, body = %s", recRot.Code, recRot.Body.String())
	}

	// 3. Replay of jti-ok-1 returns 401.
	reqReplay := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqReplay.RemoteAddr = "127.0.0.1:50003"
	reqReplay.Header = admissionHeaders()
	reqReplay.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqReplay.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv1, "k1", roleFull, "jti-ok-1"))
	recReplay := httptest.NewRecorder()
	protected.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed jti: status = %d, want 401", recReplay.Code)
	}

	// 4. Untrusted peer with valid signed assertion returns 401, even if X-Forwarded-For spoofs 127.0.0.1.
	reqSpoof := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqSpoof.RemoteAddr = "198.51.100.77:50004"
	reqSpoof.Header = admissionHeaders()
	reqSpoof.Header.Set("X-Forwarded-For", "127.0.0.1")
	reqSpoof.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv1, "k1", roleFull, "jti-spoof"))
	recSpoof := httptest.NewRecorder()
	protected.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted peer with valid assertion: status = %d, want 401", recSpoof.Code)
	}

	// 5. Plaintext identity headers (X-Forwarded-User / X-Remote-User) are never trusted.
	reqPlain := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqPlain.RemoteAddr = "127.0.0.1:50005"
	reqPlain.Header = admissionHeaders()
	reqPlain.Header.Set("X-Forwarded-User", "owner@example.com")
	reqPlain.Header.Set("X-Remote-User", "owner@example.com")
	recPlain := httptest.NewRecorder()
	protected.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusUnauthorized {
		t.Fatalf("plaintext forwarding headers: status = %d, want 401", recPlain.Code)
	}

	// 6. Invalid assertion presented alongside valid Bearer token fails closed (no downgrade).
	reqConflict := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqConflict.RemoteAddr = "127.0.0.1:50006"
	reqConflict.Header = admissionHeaders()
	reqConflict.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	reqConflict.Header.Set(httpauth.DefaultProxyAssertionHeader, "not.a.validjws")
	recConflict := httptest.NewRecorder()
	protected.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusUnauthorized {
		t.Fatalf("invalid assertion with bearer token must fail closed: status = %d, want 401", recConflict.Code)
	}

	// 7. Outward messaging write gate stays enforced (trusted proxy principal is not a persisted owner device).
	reqMsg := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/chat/send", nil)
	reqMsg.RemoteAddr = "127.0.0.1:50007"
	reqMsg.Header = admissionHeaders()
	reqMsg.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv1, "k1", roleFull, "jti-msg-write"))
	recMsg := httptest.NewRecorder()
	protected.ServeHTTP(recMsg, reqMsg)
	if recMsg.Code != http.StatusForbidden {
		t.Fatalf("messaging write from proxy assertion: status = %d, want 403", recMsg.Code)
	}

	// 8. Admin routes never accept proxy assertion for implicit admin access.
	routes := h.routes()
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/admin/network", nil)
	reqAdmin.RemoteAddr = "127.0.0.1:50008"
	reqAdmin.Header = admissionHeaders()
	reqAdmin.Header.Set(httpauth.DefaultProxyAssertionHeader, makeToken(priv1, "k1", roleFull, "jti-admin"))
	recAdmin := httptest.NewRecorder()
	routes.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code == http.StatusOK {
		t.Fatalf("admin endpoint must not accept proxy assertion: status = %d", recAdmin.Code)
	}
}

func TestDoctorTrustedProxyReporting(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)

	t.Run("valid configuration reports OK", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{
			Listen: ":18660",
			Token:  randomHex(24),
			Public: PublicConfig{TLSListen: ":18662"},
			Security: SecurityConfig{
				TrustedProxy: &httpauth.TrustedProxyConfig{
					From:                []string{"127.0.0.1/32"},
					AssertionPublicKeys: map[string]string{"k1": pubB64},
					AllowedSubjects:     []string{"owner@example.com"},
				},
			},
		}
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(filepath.Join(dir, "hub.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		d := &doctorReport{l: i18n.En}
		d.config(dir)
		out := reportText(d)
		want := "OK | security.trusted_proxy: Accepts Ed25519 JWS assertions in X-Persona-Proxy-Assertion from 127.0.0.1/32 (1 verification key(s))"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in doctor output:\n%s", want, out)
		}
	})

	t.Run("invalid configuration reports Problem", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{
			Listen: ":18660",
			Token:  randomHex(24),
			Public: PublicConfig{TLSListen: ":18662"},
			Security: SecurityConfig{
				TrustedProxy: &httpauth.TrustedProxyConfig{
					From:                []string{"0.0.0.0/0"},
					AssertionPublicKeys: map[string]string{"k1": pubB64},
					AllowedSubjects:     []string{"owner@example.com"},
				},
			},
		}
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(filepath.Join(dir, "hub.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		d := &doctorReport{l: i18n.En}
		d.config(dir)
		out := reportText(d)
		if !strings.Contains(out, "Problem | security.trusted_proxy: Misconfigured") {
			t.Fatalf("expected Problem line for invalid trusted_proxy in:\n%s", out)
		}
	})
}
