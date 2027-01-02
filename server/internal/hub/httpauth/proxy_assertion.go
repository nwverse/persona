package httpauth

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultProxyAssertionHeader is the canonical header carrying a compact Ed25519 JWS identity assertion.
	DefaultProxyAssertionHeader = "X-Persona-Proxy-Assertion"

	// MaxProxyAssertionTTLSeconds is the hard ceiling on assertion lifetime.
	MaxProxyAssertionTTLSeconds = 60
	// DefaultProxyAssertionClockSkewSeconds is the default bounded clock skew tolerance.
	DefaultProxyAssertionClockSkewSeconds = 15
	// MaxProxyAssertionClockSkewSeconds is the hard ceiling on clock skew tolerance.
	MaxProxyAssertionClockSkewSeconds = 60

	// maxProxyAssertionBytes bounds header size before base64 decoding.
	maxProxyAssertionBytes = 8 << 10
	// proxyAssertionReplayCap bounds in-memory jti tracking to prevent unbounded growth.
	proxyAssertionReplayCap = 1 << 16
)

// TrustedProxyConfig is hub.json's "security.trusted_proxy": an opt-in, domain-neutral seam for
// authenticating requests via short-lived Ed25519 JWS assertions from explicit reverse-proxy peers.
// Exported as an alias of the unexported record to keep the application-layer ratchet clean.
type TrustedProxyConfig = trustedProxyConfig

type trustedProxyConfig struct {
	From                []string          `json:"from,omitempty"`
	AssertionPublicKeys map[string]string `json:"assertion_public_keys,omitempty"`
	Issuer              string            `json:"issuer,omitempty"`
	AllowedSubjects     []string          `json:"allowed_subjects,omitempty"`
	AllowedRoles        []string          `json:"allowed_roles,omitempty"`
	MaxTTLSeconds       int               `json:"max_ttl_seconds,omitempty"`
	ClockSkewSeconds    int               `json:"clock_skew_seconds,omitempty"`
	Header              string            `json:"header,omitempty"`
}

// ProxyAssertionVerifier validates security.trusted_proxy configuration and verifies compact Ed25519 JWS assertions.
type ProxyAssertionVerifier struct {
	from            []netip.Prefix
	keys            map[string]ed25519.PublicKey
	singleKey       ed25519.PublicKey
	issuer          string
	allowedSubjects map[string]struct{}
	allowedRoles    map[string]struct{}
	maxTTL          time.Duration
	clockSkew       time.Duration
	header          string
	now             func() time.Time

	mu      sync.Mutex
	seenJTI map[string]time.Time
	sweptAt time.Time
}

// NewProxyAssertionVerifier validates cfg fail-closed and returns a compiled verifier.
// A nil cfg returns (nil, nil), leaving trusted-proxy assertions completely disabled.
func NewProxyAssertionVerifier(cfg *TrustedProxyConfig, now func() time.Time) (*ProxyAssertionVerifier, error) {
	if cfg == nil {
		return nil, nil
	}
	from, err := ParseCIDRs(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("security.trusted_proxy.from: %w", err)
	}
	if len(from) == 0 {
		return nil, errors.New("security.trusted_proxy.from is empty: list the proxy peer addresses or CIDRs, e.g. 127.0.0.1/32")
	}
	for _, prefix := range from {
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("security.trusted_proxy.from: %s is too broad: list only explicit proxy peer CIDRs", prefix)
		}
	}

	if len(cfg.AssertionPublicKeys) == 0 {
		return nil, errors.New("security.trusted_proxy.assertion_public_keys is empty: configure at least one Ed25519 verification public key")
	}
	keys := make(map[string]ed25519.PublicKey, len(cfg.AssertionPublicKeys))
	for rawKID, rawKey := range cfg.AssertionPublicKeys {
		kid := strings.TrimSpace(rawKID)
		if kid == "" {
			return nil, errors.New("security.trusted_proxy.assertion_public_keys contains an empty key id")
		}
		if _, dup := keys[kid]; dup {
			return nil, fmt.Errorf("security.trusted_proxy.assertion_public_keys: duplicate key id %q", kid)
		}
		pub, err := parseEd25519PublicKey(rawKey)
		if err != nil {
			return nil, fmt.Errorf("security.trusted_proxy.assertion_public_keys[%q]: %w", kid, err)
		}
		keys[kid] = pub
	}

	allowedSubjects := make(map[string]struct{}, len(cfg.AllowedSubjects))
	for _, rawSub := range cfg.AllowedSubjects {
		sub := strings.TrimSpace(rawSub)
		if sub == "" {
			continue
		}
		allowedSubjects[sub] = struct{}{}
	}
	if len(allowedSubjects) == 0 {
		return nil, errors.New("security.trusted_proxy.allowed_subjects is empty: list at least one authorized subject for this hub")
	}

	rawRoles := cfg.AllowedRoles
	if len(rawRoles) == 0 {
		rawRoles = []string{RoleFull, RoleAnswer, RoleScoped}
	}
	allowedRoles := make(map[string]struct{}, len(rawRoles))
	for _, rawRole := range rawRoles {
		role := strings.TrimSpace(rawRole)
		if role == "" {
			continue
		}
		switch role {
		case RoleFull, RoleAnswer, RoleScoped:
			allowedRoles[role] = struct{}{}
		default:
			return nil, fmt.Errorf("security.trusted_proxy.allowed_roles: %q is not permitted (only %s, %s, %s are allowed)", role, RoleFull, RoleAnswer, RoleScoped)
		}
	}
	if len(allowedRoles) == 0 {
		return nil, errors.New("security.trusted_proxy.allowed_roles is empty")
	}

	maxTTLSec := cfg.MaxTTLSeconds
	if maxTTLSec == 0 {
		maxTTLSec = MaxProxyAssertionTTLSeconds
	}
	if maxTTLSec < 0 || maxTTLSec > MaxProxyAssertionTTLSeconds {
		return nil, fmt.Errorf("security.trusted_proxy.max_ttl_seconds must be between 1 and %d, got %d", MaxProxyAssertionTTLSeconds, maxTTLSec)
	}

	clockSkewSec := cfg.ClockSkewSeconds
	if clockSkewSec == 0 {
		clockSkewSec = DefaultProxyAssertionClockSkewSeconds
	}
	if clockSkewSec < 0 || clockSkewSec > MaxProxyAssertionClockSkewSeconds {
		return nil, fmt.Errorf("security.trusted_proxy.clock_skew_seconds must be between 1 and %d, got %d", MaxProxyAssertionClockSkewSeconds, clockSkewSec)
	}

	header := strings.TrimSpace(cfg.Header)
	if header == "" {
		header = DefaultProxyAssertionHeader
	}
	if !validHeaderName(header) {
		return nil, fmt.Errorf("security.trusted_proxy.header: invalid header name %q", header)
	}
	header = http.CanonicalHeaderKey(header)

	if now == nil {
		now = time.Now
	}

	v := &ProxyAssertionVerifier{
		from:            from,
		keys:            keys,
		issuer:          strings.TrimSpace(cfg.Issuer),
		allowedSubjects: allowedSubjects,
		allowedRoles:    allowedRoles,
		maxTTL:          time.Duration(maxTTLSec) * time.Second,
		clockSkew:       time.Duration(clockSkewSec) * time.Second,
		header:          header,
		now:             now,
		seenJTI:         make(map[string]time.Time),
	}
	if len(keys) == 1 {
		for _, pub := range keys {
			v.singleKey = pub
		}
	}
	return v, nil
}

// HeaderName returns the canonical assertion header name configured for this verifier,
// or DefaultProxyAssertionHeader when v is nil.
func (v *ProxyAssertionVerifier) HeaderName() string {
	if v == nil || v.header == "" {
		return DefaultProxyAssertionHeader
	}
	return v.header
}

// FromStrings returns the normalized trusted peer CIDR strings.
func (v *ProxyAssertionVerifier) FromStrings() []string {
	if v == nil {
		return nil
	}
	out := make([]string, len(v.from))
	for i, prefix := range v.from {
		out[i] = prefix.String()
	}
	return out
}

// KeyCount returns the number of configured Ed25519 verification keys.
func (v *ProxyAssertionVerifier) KeyCount() int {
	if v == nil {
		return 0
	}
	return len(v.keys)
}

// String formats a compact startup summary without disclosing keys or subjects.
func (v *ProxyAssertionVerifier) String() string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("header %s, from %s (%d key(s), %d subject(s), max TTL %ds)",
		v.header, strings.Join(v.FromStrings(), ", "), len(v.keys), len(v.allowedSubjects), int(v.maxTTL/time.Second))
}

// AllowsPeer reports whether the immediate transport peer ip matches one of the configured From CIDRs.
func (v *ProxyAssertionVerifier) AllowsPeer(ip netip.Addr) bool {
	if v == nil || !ip.IsValid() {
		return false
	}
	return PrefixesContain(v.from, ip.Unmap().WithZone(""))
}

// TakeProxyAssertion extracts and unconditionally removes the assertion header(s) from r so assertions
// never leak to downstream handlers, proxies, extensions, or logs.
// It always strips DefaultProxyAssertionHeader as well as customHeader (if non-empty).
// When multiple values are present for the active header, present is true and token is "" so callers fail closed.
func TakeProxyAssertion(request *http.Request, customHeader string) (token string, present bool, cleaned *http.Request) {
	active := DefaultProxyAssertionHeader
	if h := strings.TrimSpace(customHeader); h != "" {
		active = http.CanonicalHeaderKey(h)
	}
	defaultKey := http.CanonicalHeaderKey(DefaultProxyAssertionHeader)

	vals := request.Header.Values(active)
	_, activeInMap := request.Header[active]
	_, defaultInMap := request.Header[defaultKey]
	if activeInMap || defaultInMap {
		request = request.Clone(request.Context())
		request.Header.Del(active)
		if defaultKey != active {
			request.Header.Del(defaultKey)
		}
	}
	if len(vals) == 0 {
		return "", false, request
	}
	if len(vals) == 1 && strings.TrimSpace(vals[0]) == "" {
		return "", false, request
	}
	if len(vals) != 1 {
		return "", true, request
	}
	tok := strings.TrimSpace(vals[0])
	if tok == "" {
		return "", true, request
	}
	return tok, true, request
}

type jwsHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid,omitempty"`
	Typ string `json:"typ,omitempty"`
}

type proxyAssertionClaims struct {
	Iss      string   `json:"iss"`
	Sub      string   `json:"sub"`
	Role     string   `json:"role"`
	DeviceID string   `json:"device_id"`
	Scopes   []string `json:"scopes,omitempty"`
	Iat      int64    `json:"iat"`
	Exp      int64    `json:"exp"`
	Jti      string   `json:"jti"`
}

// Verify checks a compact Ed25519 JWS assertion from transport peer ip and returns the mapped Principal.
// Fails closed on any peer mismatch, malformed token, wrong algorithm, unknown kid, bad signature,
// unauthorized issuer/subject/role, missing device_id/jti, excessive TTL, expired/future timestamp,
// or replayed jti.
func (v *ProxyAssertionVerifier) Verify(peerIP netip.Addr, raw string) (Principal, error) {
	if v == nil {
		return Principal{}, errors.New("trusted proxy is disabled")
	}
	if !v.AllowsPeer(peerIP) {
		return Principal{}, errors.New("peer is not in security.trusted_proxy.from")
	}
	if raw == "" || len(raw) > maxProxyAssertionBytes {
		return Principal{}, errors.New("invalid proxy assertion size")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Principal{}, errors.New("malformed compact JWS")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Principal{}, errors.New("invalid JWS header encoding")
	}
	var hdr jwsHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return Principal{}, errors.New("invalid JWS header JSON")
	}
	if hdr.Alg != "EdDSA" {
		return Principal{}, fmt.Errorf("unsupported JWS alg %q", hdr.Alg)
	}
	pub, err := v.resolveKey(hdr.Kid)
	if err != nil {
		return Principal{}, err
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return Principal{}, errors.New("invalid Ed25519 signature encoding")
	}
	signingInput := parts[0] + "." + parts[1]
	if !ed25519.Verify(pub, []byte(signingInput), sigBytes) {
		return Principal{}, errors.New("invalid Ed25519 signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Principal{}, errors.New("invalid JWS payload encoding")
	}
	var claims proxyAssertionClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return Principal{}, errors.New("invalid JWS payload JSON")
	}

	if v.issuer != "" && claims.Iss != v.issuer {
		return Principal{}, errors.New("issuer mismatch")
	}
	sub := strings.TrimSpace(claims.Sub)
	if sub == "" {
		return Principal{}, errors.New("missing sub claim")
	}
	if _, ok := v.allowedSubjects[sub]; !ok {
		return Principal{}, errors.New("subject not allowed")
	}
	role := strings.TrimSpace(claims.Role)
	if _, ok := v.allowedRoles[role]; !ok {
		return Principal{}, errors.New("role not allowed")
	}
	deviceID := strings.TrimSpace(claims.DeviceID)
	if deviceID == "" || strings.ContainsAny(deviceID, " \t\r\n") {
		return Principal{}, errors.New("invalid device_id claim")
	}
	jti := strings.TrimSpace(claims.Jti)
	if jti == "" {
		return Principal{}, errors.New("missing jti claim")
	}

	if claims.Iat <= 0 || claims.Exp <= 0 || claims.Exp <= claims.Iat {
		return Principal{}, errors.New("invalid iat/exp claims")
	}
	iat := time.Unix(claims.Iat, 0)
	exp := time.Unix(claims.Exp, 0)
	if exp.Sub(iat) > v.maxTTL {
		return Principal{}, errors.New("assertion TTL exceeds max_ttl_seconds")
	}
	now := v.now()
	if now.Before(iat.Add(-v.clockSkew)) {
		return Principal{}, errors.New("assertion issued in the future")
	}
	if !now.Before(exp.Add(v.clockSkew)) {
		return Principal{}, errors.New("assertion expired")
	}

	var scopes []string
	if role == RoleScoped {
		for _, s := range claims.Scopes {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if !DeviceAgentScope(s) {
				return Principal{}, fmt.Errorf("scope %q not allowed", s)
			}
			if !slices.Contains(scopes, s) {
				scopes = append(scopes, s)
			}
		}
	}

	if err := v.recordJTI(jti, exp.Add(v.clockSkew), now); err != nil {
		return Principal{}, err
	}

	// Prefix device_id so principal.ID is strictly non-empty and never collides with the empty master-token ID.
	// RegisteredDevice stays false so trusted-proxy assertions never bypass owner-device-only gates
	// (e.g. outward messaging writes or persisted-device-only flows) and never gain implicit /admin access.
	return Principal{
		ID:     "proxy:" + deviceID,
		Name:   sub,
		Role:   role,
		Kind:   "trusted_proxy",
		Scopes: scopes,
	}, nil
}

func (v *ProxyAssertionVerifier) resolveKey(kid string) (ed25519.PublicKey, error) {
	kid = strings.TrimSpace(kid)
	if kid != "" {
		pub, ok := v.keys[kid]
		if !ok {
			return nil, fmt.Errorf("unknown kid %q", kid)
		}
		return pub, nil
	}
	if len(v.singleKey) == ed25519.PublicKeySize {
		return v.singleKey, nil
	}
	return nil, errors.New("missing kid when multiple verification keys are configured")
}

func (v *ProxyAssertionVerifier) recordJTI(jti string, retainUntil, now time.Time) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seenJTI == nil {
		v.seenJTI = make(map[string]time.Time)
	}
	if now.Sub(v.sweptAt) >= time.Second || len(v.seenJTI) >= proxyAssertionReplayCap {
		v.sweptAt = now
		for id, until := range v.seenJTI {
			if !now.Before(until) {
				delete(v.seenJTI, id)
			}
		}
	}
	if until, exists := v.seenJTI[jti]; exists && now.Before(until) {
		return errors.New("assertion jti replayed")
	}
	if len(v.seenJTI) >= proxyAssertionReplayCap {
		return errors.New("assertion replay cache full")
	}
	v.seenJTI[jti] = retainUntil
	return nil
}

func parseEd25519PublicKey(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty public key")
	}
	if strings.HasPrefix(s, "-----BEGIN ") {
		block, _ := pem.Decode([]byte(s))
		if block == nil {
			return nil, errors.New("invalid PEM block")
		}
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parse PEM public key: %w", err)
		}
		pub, ok := parsed.(ed25519.PublicKey)
		if !ok || len(pub) != ed25519.PublicKeySize {
			return nil, errors.New("PEM key is not an Ed25519 public key")
		}
		return pub, nil
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		b, err := enc.DecodeString(s)
		if err != nil {
			continue
		}
		if len(b) == ed25519.PublicKeySize {
			return ed25519.PublicKey(b), nil
		}
		if parsed, err := x509.ParsePKIXPublicKey(b); err == nil {
			if pub, ok := parsed.(ed25519.PublicKey); ok && len(pub) == ed25519.PublicKeySize {
				return pub, nil
			}
		}
	}
	return nil, errors.New("expected 32-byte Ed25519 public key (base64, base64url, or PEM)")
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}
