package httpauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

func generateTestEd25519Key(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return pub, priv
}

func encodeEd25519PEM(t *testing.T, pub ed25519.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func signTestProxyAssertion(t *testing.T, priv ed25519.PrivateKey, hdr any, claims any) string {
	t.Helper()
	hb, err := json.Marshal(hdr)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	hEnc := base64.RawURLEncoding.EncodeToString(hb)
	cEnc := base64.RawURLEncoding.EncodeToString(cb)
	input := hEnc + "." + cEnc
	sig := ed25519.Sign(priv, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestNewProxyAssertionVerifierConfigValidation(t *testing.T) {
	if v, err := NewProxyAssertionVerifier(nil, nil); v != nil || err != nil {
		t.Fatalf("nil config: got (%v, %v), want (nil, nil)", v, err)
	}

	pub, _ := generateTestEd25519Key(t)
	pubRawURL := base64.RawURLEncoding.EncodeToString(pub)
	pubStd := base64.StdEncoding.EncodeToString(pub)
	pubPEM := encodeEd25519PEM(t, pub)

	for _, tc := range []struct {
		name string
		cfg  TrustedProxyConfig
		err  string
	}{
		{
			name: "valid defaults with raw base64url key",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32", "::1"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
			},
		},
		{
			name: "valid with std base64 and PEM keys",
			cfg: TrustedProxyConfig{
				From:                []string{"10.0.0.10"},
				AssertionPublicKeys: map[string]string{"k1": pubStd, "k2": pubPEM},
				Issuer:              "https://proxy.example.com",
				AllowedSubjects:     []string{"owner@example.com"},
				AllowedRoles:        []string{RoleFull, RoleAnswer},
				MaxTTLSeconds:       30,
				ClockSkewSeconds:    10,
				Header:              "X-Custom-Proxy-Assertion",
			},
		},
		{
			name: "empty from",
			cfg: TrustedProxyConfig{
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			err: "from is empty",
		},
		{
			name: "wildcard ipv4 rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"0.0.0.0/0"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			err: "too broad",
		},
		{
			name: "wildcard ipv6 rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"::/0"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			err: "too broad",
		},
		{
			name: "invalid cidr",
			cfg: TrustedProxyConfig{
				From:                []string{"proxy.example.com"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			err: "not a network",
		},
		{
			name: "empty keys rejected",
			cfg: TrustedProxyConfig{
				From:            []string{"127.0.0.1/32"},
				AllowedSubjects: []string{"owner@example.com"},
			},
			err: "assertion_public_keys is empty",
		},
		{
			name: "bad public key rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": "not-a-valid-key"},
				AllowedSubjects:     []string{"owner@example.com"},
			},
			err: "Ed25519",
		},
		{
			name: "empty allowed subjects rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
			},
			err: "allowed_subjects is empty",
		},
		{
			name: "admin role rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
				AllowedRoles:        []string{"admin"},
			},
			err: "not permitted",
		},
		{
			name: "max ttl over 60 rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
				MaxTTLSeconds:       61,
			},
			err: "max_ttl_seconds",
		},
		{
			name: "clock skew over 60 rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
				ClockSkewSeconds:    61,
			},
			err: "clock_skew_seconds",
		},
		{
			name: "invalid header rejected",
			cfg: TrustedProxyConfig{
				From:                []string{"127.0.0.1/32"},
				AssertionPublicKeys: map[string]string{"k1": pubRawURL},
				AllowedSubjects:     []string{"owner@example.com"},
				Header:              "Bad Header: Value",
			},
			err: "invalid header name",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := NewProxyAssertionVerifier(&tc.cfg, nil)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want substring %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if v == nil {
				t.Fatal("expected non-nil verifier")
			}
		})
	}
}

func TestProxyAssertionVerifyAndReplay(t *testing.T) {
	pub1, priv1 := generateTestEd25519Key(t)
	pub2, priv2 := generateTestEd25519Key(t)
	_, privUnknown := generateTestEd25519Key(t)

	now := time.Unix(1_700_000_000, 0).UTC()
	clock := func() time.Time { return now }

	v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
		From: []string{"127.0.0.1/32", "10.10.0.0/24"},
		AssertionPublicKeys: map[string]string{
			"old": base64.RawURLEncoding.EncodeToString(pub1),
			"new": encodeEd25519PEM(t, pub2),
		},
		Issuer:           "https://proxy.example.com",
		AllowedSubjects:  []string{"owner@example.com"},
		AllowedRoles:     []string{RoleFull, RoleAnswer, RoleScoped},
		MaxTTLSeconds:    60,
		ClockSkewSeconds: 15,
	}, clock)
	if err != nil {
		t.Fatalf("NewProxyAssertionVerifier: %v", err)
	}

	trustedPeer := netip.MustParseAddr("127.0.0.1")
	untrustedPeer := netip.MustParseAddr("198.51.100.25")

	baseClaims := func(jti string) proxyAssertionClaims {
		return proxyAssertionClaims{
			Iss:      "https://proxy.example.com",
			Sub:      "owner@example.com",
			Role:     RoleFull,
			DeviceID: "web-1",
			Iat:      now.Unix(),
			Exp:      now.Add(60 * time.Second).Unix(),
			Jti:      jti,
		}
	}

	// Valid assertion with old key, then rotated new key.
	tokOld := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA", Kid: "old"}, baseClaims("jti-1"))
	p, err := v.Verify(trustedPeer, tokOld)
	if err != nil {
		t.Fatalf("valid old-key assertion failed: %v", err)
	}
	if p.ID != "proxy:web-1" || p.Role != RoleFull || p.Name != "owner@example.com" || p.RegisteredDevice {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Replay with same jti must fail closed.
	if _, err := v.Verify(trustedPeer, tokOld); err == nil || !strings.Contains(err.Error(), "replayed") {
		t.Fatalf("replay err = %v, want replayed", err)
	}

	// Key rotation: new key works immediately.
	tokNew := signTestProxyAssertion(t, priv2, jwsHeader{Alg: "EdDSA", Kid: "new"}, baseClaims("jti-2"))
	if _, err := v.Verify(netip.MustParseAddr("10.10.0.42"), tokNew); err != nil {
		t.Fatalf("valid new-key assertion failed: %v", err)
	}

	// Scoped role carries allowlisted scopes only.
	scopedClaims := baseClaims("jti-scoped")
	scopedClaims.Role = RoleScoped
	scopedClaims.Scopes = []string{extwire.ScopeAgentsRead}
	tokScoped := signTestProxyAssertion(t, priv2, jwsHeader{Alg: "EdDSA", Kid: "new"}, scopedClaims)
	sp, err := v.Verify(trustedPeer, tokScoped)
	if err != nil || sp.Role != RoleScoped || len(sp.Scopes) != 1 || sp.Scopes[0] != extwire.ScopeAgentsRead {
		t.Fatalf("scoped assertion: (%+v, %v)", sp, err)
	}

	// Untrusted peer rejected even with valid signature.
	tokUntrusted := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA", Kid: "old"}, baseClaims("jti-untrusted"))
	if _, err := v.Verify(untrustedPeer, tokUntrusted); err == nil || !strings.Contains(err.Error(), "peer") {
		t.Fatalf("untrusted peer err = %v", err)
	}

	// alg: none rejected.
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"old"}`))
	cb, _ := json.Marshal(baseClaims("jti-none"))
	noneTok := noneHdr + "." + base64.RawURLEncoding.EncodeToString(cb) + "." + base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	if _, err := v.Verify(trustedPeer, noneTok); err == nil || !strings.Contains(err.Error(), "alg") {
		t.Fatalf("alg:none err = %v", err)
	}

	// Tampered payload rejected.
	tampered := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA", Kid: "old"}, baseClaims("jti-tamper"))
	parts := strings.Split(tampered, ".")
	altClaims := baseClaims("jti-tamper-2")
	altBytes, _ := json.Marshal(altClaims)
	tampered = parts[0] + "." + base64.RawURLEncoding.EncodeToString(altBytes) + "." + parts[2]
	if _, err := v.Verify(trustedPeer, tampered); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("tampered err = %v", err)
	}

	// Unknown kid rejected.
	tokUnknownKID := signTestProxyAssertion(t, privUnknown, jwsHeader{Alg: "EdDSA", Kid: "unknown"}, baseClaims("jti-unk"))
	if _, err := v.Verify(trustedPeer, tokUnknownKID); err == nil || !strings.Contains(err.Error(), "unknown kid") {
		t.Fatalf("unknown kid err = %v", err)
	}

	// Missing kid rejected when multiple keys configured.
	tokNoKID := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA"}, baseClaims("jti-nokid"))
	if _, err := v.Verify(trustedPeer, tokNoKID); err == nil || !strings.Contains(err.Error(), "missing kid") {
		t.Fatalf("missing kid with multiple keys err = %v", err)
	}

	// Single-key verifier allows omitted kid.
	singleV, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
		From:                []string{"127.0.0.1/32"},
		AssertionPublicKeys: map[string]string{"only": base64.StdEncoding.EncodeToString(pub1)},
		AllowedSubjects:     []string{"owner@example.com"},
	}, clock)
	if err != nil {
		t.Fatalf("single-key verifier: %v", err)
	}
	if _, err := singleV.Verify(trustedPeer, tokNoKID); err != nil {
		t.Fatalf("single-key omitted kid failed: %v", err)
	}

	// Negative claim cases.
	badCases := []struct {
		name   string
		mutate func(*proxyAssertionClaims)
		errSub string
	}{
		{"issuer mismatch", func(c *proxyAssertionClaims) { c.Iss = "https://other.example.com" }, "issuer"},
		{"unauthorized sub", func(c *proxyAssertionClaims) { c.Sub = "intruder@example.com" }, "subject"},
		{"unauthorized role admin", func(c *proxyAssertionClaims) { c.Role = "admin" }, "role"},
		{"missing device_id", func(c *proxyAssertionClaims) { c.DeviceID = "" }, "device_id"},
		{"missing jti", func(c *proxyAssertionClaims) { c.Jti = "" }, "jti"},
		{"TTL > 60s", func(c *proxyAssertionClaims) { c.Exp = c.Iat + 61 }, "TTL"},
		{"expired past skew", func(c *proxyAssertionClaims) { c.Iat = now.Unix() - 80; c.Exp = now.Unix() - 20 }, "expired"},
		{"future past skew", func(c *proxyAssertionClaims) { c.Iat = now.Unix() + 30; c.Exp = now.Unix() + 60 }, "future"},
		{"disallowed scoped claim", func(c *proxyAssertionClaims) { c.Role = RoleScoped; c.Scopes = []string{"not.a.scope"} }, "scope"},
	}
	for i, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseClaims("jti-bad-" + string(rune('a'+i)))
			tc.mutate(&c)
			tok := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA", Kid: "old"}, c)
			if _, err := v.Verify(trustedPeer, tok); err == nil || !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("got err = %v, want %q", err, tc.errSub)
			}
		})
	}

	// Replay cache expiry sweep allows old jti entry cleanup after retention window.
	now = now.Add(2 * time.Minute)
	tokFresh := signTestProxyAssertion(t, priv1, jwsHeader{Alg: "EdDSA", Kid: "old"}, baseClaims("jti-after-sweep"))
	if _, err := v.Verify(trustedPeer, tokFresh); err != nil {
		t.Fatalf("fresh assertion after sweep failed: %v", err)
	}
	v.mu.Lock()
	_, oldStillPresent := v.seenJTI["jti-1"]
	v.mu.Unlock()
	if oldStillPresent {
		t.Fatal("expected expired jti-1 to be swept from replay cache")
	}
}

func TestTakeProxyAssertionStripsHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req.Header.Set(DefaultProxyAssertionHeader, "a.b.c")
	tok, present, cleaned := TakeProxyAssertion(req, "")
	if !present || tok != "a.b.c" {
		t.Fatalf("got (%q, %v), want (a.b.c, true)", tok, present)
	}
	if cleaned.Header.Get(DefaultProxyAssertionHeader) != "" {
		t.Fatal("assertion header was not stripped from cleaned request")
	}
	if req.Header.Get(DefaultProxyAssertionHeader) != "a.b.c" {
		t.Fatal("original request header should remain untouched after clone")
	}

	// Duplicate headers fail closed (present=true, tok="").
	dup := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	dup.Header.Add(DefaultProxyAssertionHeader, "a.b.c")
	dup.Header.Add(DefaultProxyAssertionHeader, "d.e.f")
	tok, present, cleaned = TakeProxyAssertion(dup, "")
	if !present || tok != "" {
		t.Fatalf("duplicate headers: got (%q, %v), want (\"\", true)", tok, present)
	}
	if len(cleaned.Header.Values(DefaultProxyAssertionHeader)) != 0 {
		t.Fatal("duplicate assertion headers were not stripped")
	}
}

func TestRequestAuthProxyAssertionIntegration(t *testing.T) {
	pub1, priv1 := generateTestEd25519Key(t)
	pub2, priv2 := generateTestEd25519Key(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
		From: []string{"127.0.0.1/32"},
		AssertionPublicKeys: map[string]string{
			"k1": base64.RawURLEncoding.EncodeToString(pub1),
			"k2": base64.StdEncoding.EncodeToString(pub2),
		},
		Issuer:          "https://proxy.example.com",
		AllowedSubjects: []string{"owner@example.com"},
		AllowedRoles:    []string{RoleFull, RoleAnswer, RoleScoped},
		MaxTTLSeconds:   60,
	}, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewProxyAssertionVerifier: %v", err)
	}

	makeTok := func(priv ed25519.PrivateKey, kid, role, jti string) string {
		return signTestProxyAssertion(t, priv, jwsHeader{Alg: "EdDSA", Kid: kid}, proxyAssertionClaims{
			Iss:      "https://proxy.example.com",
			Sub:      "owner@example.com",
			Role:     role,
			DeviceID: "browser-42",
			Iat:      now.Unix(),
			Exp:      now.Add(45 * time.Second).Unix(),
			Jti:      jti,
		})
	}

	buildAuth := func(enabled bool) (http.Handler, *Principal, *string) {
		var captured Principal
		var downstreamHdr string
		a := RequestAuth[Principal]{
			Client: ClientAdmission[Principal]{
				Facts:        func(p Principal) Principal { return p },
				Bind:         func(r *http.Request, _ Principal) *http.Request { return r },
				Stopping:     func() bool { return false },
				AwaitManager: func(context.Context) {},
				Check:        func(context.Context) (string, error) { return "", nil },
			},
			Budget: FailureBudget{
				Public:    func(r *http.Request) bool { return HasForwardingHeaders(r) || !RemoteAddrIP(r.RemoteAddr).IsLoopback() },
				Forwarded: func(*http.Request) bool { return false },
				SourceKey: func(r *http.Request) string { return SourceKey(r, RemoteAddrIP(r.RemoteAddr)) },
				ProxyKey:  func(*http.Request) string { return "" },
				Device: FailureBook{
					Retry: func(string, time.Time) time.Duration { return 0 },
					Fail:  func(string, time.Time) int { return 1 },
				},
				Error: func(w http.ResponseWriter, _ *http.Request, status int, code string, _ int) {
					w.Header().Set("X-Test-ErrCode", code)
					w.WriteHeader(status)
				},
			},
			Local:        func(*http.Request) bool { return false },
			FromIdentity: func(p Principal) Principal { return p },
			Resolve: func(_ context.Context, tok string) (Principal, bool, error) {
				if tok == "master-secret" {
					return Principal{Role: RoleFull}, true, nil
				}
				return Principal{}, false, nil
			},
			Spoken: func(Principal, *http.Request, []byte) bool { return false },
			Touch:  func(string) {},
			Peer:   func(context.Context, Principal) {},
			Observe: func(next http.Handler, w http.ResponseWriter, r *http.Request, p Principal) {
				captured = p
				next.ServeHTTP(w, r)
			},
		}
		if enabled {
			a.ProxyAssertion = func(r *http.Request, raw string) (Principal, bool) {
				p, err := v.Verify(RemoteAddrIP(r.RemoteAddr), raw)
				if err != nil {
					return Principal{}, false
				}
				return p, true
			}
		}
		h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			downstreamHdr = r.Header.Get(DefaultProxyAssertionHeader)
			w.WriteHeader(http.StatusOK)
		}))
		return h, &captured, &downstreamHdr
	}

	// Disabled: ignores assertion header and still strips it for legitimate requests.
	disabledH, _, disabledHdr := buildAuth(false)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req.RemoteAddr = "127.0.0.1:40001"
	req.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-off"))
	rec := httptest.NewRecorder()
	disabledH.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled status = %d, want 401", rec.Code)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req2.RemoteAddr = "127.0.0.1:40002"
	req2.Header.Set("Authorization", "Bearer master-secret")
	req2.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-off-2"))
	rec2 := httptest.NewRecorder()
	disabledH.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || *disabledHdr != "" {
		t.Fatalf("disabled strip: status=%d hdr=%q", rec2.Code, *disabledHdr)
	}

	// Enabled: trusted peer succeeds, strips header, maps to non-empty ID, supports rotation, blocks replay/spoof/downgrade/messaging writes.
	enabledH, captured, downstreamHdr := buildAuth(true)

	reqOK := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqOK.RemoteAddr = "127.0.0.1:50001"
	reqOK.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqOK.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-wrap-1"))
	recOK := httptest.NewRecorder()
	enabledH.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || captured.ID != "proxy:browser-42" || captured.RegisteredDevice || *downstreamHdr != "" {
		t.Fatalf("valid assertion: status=%d principal=%+v hdr=%q", recOK.Code, *captured, *downstreamHdr)
	}

	// Master token through forwarded proxy still hits master_token_local_only.
	reqMaster := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqMaster.RemoteAddr = "127.0.0.1:50001"
	reqMaster.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqMaster.Header.Set("Authorization", "Bearer master-secret")
	recMaster := httptest.NewRecorder()
	enabledH.ServeHTTP(recMaster, reqMaster)
	if recMaster.Code != http.StatusForbidden || recMaster.Header().Get("X-Test-ErrCode") != "master_token_local_only" {
		t.Fatalf("forwarded master token: status=%d code=%q", recMaster.Code, recMaster.Header().Get("X-Test-ErrCode"))
	}

	// Key rotation k2 succeeds.
	reqRot := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqRot.RemoteAddr = "127.0.0.1:50002"
	reqRot.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqRot.Header.Set(DefaultProxyAssertionHeader, makeTok(priv2, "k2", RoleFull, "jti-wrap-2"))
	recRot := httptest.NewRecorder()
	enabledH.ServeHTTP(recRot, reqRot)
	if recRot.Code != http.StatusOK {
		t.Fatalf("rotated key: status=%d", recRot.Code)
	}

	// Replayed jti -> 401.
	reqRep := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqRep.RemoteAddr = "127.0.0.1:50003"
	reqRep.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-wrap-1"))
	recRep := httptest.NewRecorder()
	enabledH.ServeHTTP(recRep, reqRep)
	if recRep.Code != http.StatusUnauthorized {
		t.Fatalf("replay: status=%d, want 401", recRep.Code)
	}

	// Untrusted peer with spoofed XFF -> 401.
	reqSpoof := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqSpoof.RemoteAddr = "198.51.100.77:50004"
	reqSpoof.Header.Set("X-Forwarded-For", "127.0.0.1")
	reqSpoof.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-wrap-spoof"))
	recSpoof := httptest.NewRecorder()
	enabledH.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted peer: status=%d, want 401", recSpoof.Code)
	}

	// Invalid assertion + valid Bearer token fails closed (no downgrade).
	reqConflict := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqConflict.RemoteAddr = "127.0.0.1:50005"
	reqConflict.Header.Set("Authorization", "Bearer master-secret")
	reqConflict.Header.Set(DefaultProxyAssertionHeader, "bad.jws.token")
	recConflict := httptest.NewRecorder()
	enabledH.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusUnauthorized {
		t.Fatalf("conflicting invalid assertion: status=%d, want 401", recConflict.Code)
	}

	// Plaintext forwarding user headers -> 401.
	reqPlain := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	reqPlain.RemoteAddr = "127.0.0.1:50006"
	reqPlain.Header.Set("X-Forwarded-User", "owner@example.com")
	reqPlain.Header.Set("X-Remote-User", "owner@example.com")
	recPlain := httptest.NewRecorder()
	enabledH.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusUnauthorized {
		t.Fatalf("plaintext user headers: status=%d, want 401", recPlain.Code)
	}

	// Messaging outward write gate stays enforced.
	reqMsg := httptest.NewRequest(http.MethodPost, "/api/v1/messaging/chat/send", nil)
	reqMsg.RemoteAddr = "127.0.0.1:50007"
	reqMsg.Header.Set(DefaultProxyAssertionHeader, makeTok(priv1, "k1", RoleFull, "jti-wrap-msg"))
	recMsg := httptest.NewRecorder()
	enabledH.ServeHTTP(recMsg, reqMsg)
	if recMsg.Code != http.StatusForbidden {
		t.Fatalf("messaging write: status=%d, want 403", recMsg.Code)
	}
}
