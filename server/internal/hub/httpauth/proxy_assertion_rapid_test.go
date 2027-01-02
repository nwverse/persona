package httpauth

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

// Property tests for the Ed25519 JWS trusted-proxy assertion parser and authorization gate
// (server/internal/hub/httpauth/proxy_assertion.go, required by server/REVIEW.md Property tests [P1]).
// Pure and fast: deterministic keys, synthetic clock, no wall-clock sleeps or I/O.

func deterministicTestEd25519Key(seedByte byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	var seed [ed25519.SeedSize]byte
	for i := range seed {
		seed[i] = seedByte ^ byte(i*17+3)
	}
	priv := ed25519.NewKeyFromSeed(seed[:])
	return priv.Public().(ed25519.PublicKey), priv
}

func signRawJWS(priv ed25519.PrivateKey, hdrBytes, payloadBytes []byte) string {
	hEnc := base64.RawURLEncoding.EncodeToString(hdrBytes)
	pEnc := base64.RawURLEncoding.EncodeToString(payloadBytes)
	input := hEnc + "." + pEnc
	sig := ed25519.Sign(priv, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func validTestProxyVerifier(t testing.TB, pub1, pub2 ed25519.PublicKey, now func() time.Time) *ProxyAssertionVerifier {
	t.Helper()
	v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
		From: []string{"127.0.0.1/32", "198.51.100.0/24", "2001:db8::/64"},
		AssertionPublicKeys: map[string]string{
			"k1": base64.RawURLEncoding.EncodeToString(pub1),
			"k2": base64.StdEncoding.EncodeToString(pub2),
		},
		Issuer:           "https://proxy.example.com",
		AllowedSubjects:  []string{"owner@example.com", "alice@example.com"},
		AllowedRoles:     []string{RoleFull, RoleAnswer, RoleScoped},
		MaxTTLSeconds:    60,
		ClockSkewSeconds: 15,
	}, now)
	if err != nil {
		t.Fatalf("NewProxyAssertionVerifier: %v", err)
	}
	return v
}

func assertZeroPrincipal(rt *rapid.T, p Principal) {
	rt.Helper()
	if p.ID != "" || p.Name != "" || p.Role != "" || p.Kind != "" || p.RegisteredDevice || len(p.Scopes) != 0 {
		rt.Fatalf("failed Verify returned non-zero principal: %+v", p)
	}
}

// TestRapidProxyAssertionArbitrarySegmentsFailClosed feeds arbitrary strings, random base64url segment
// counts, random JSON/byte payloads, random signatures, and oversized headers into Verify.
// None may ever panic, accept a principal, return a non-zero Principal, or pollute seenJTI.
func TestRapidProxyAssertionArbitrarySegmentsFailClosed(t *testing.T) {
	pub1, _ := deterministicTestEd25519Key(0x11)
	pub2, _ := deterministicTestEd25519Key(0x22)
	now := time.Unix(1_700_000_000, 0).UTC()
	v := validTestProxyVerifier(t, pub1, pub2, func() time.Time { return now })
	trustedPeer := netip.MustParseAddr("127.0.0.1")

	b64URLChars := rapid.StringMatching(`[A-Za-z0-9_-]{0,128}`)

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 5).Draw(rt, "mode")
		var raw string
		switch mode {
		case 0:
			// Completely arbitrary UTF-8 string.
			raw = rapid.String().Draw(rt, "raw")
		case 1:
			// Arbitrary number of dot-separated base64url segments (0..5).
			n := rapid.IntRange(0, 5).Draw(rt, "segCount")
			segs := make([]string, n)
			for i := range segs {
				segs[i] = b64URLChars.Draw(rt, "seg")
			}
			raw = strings.Join(segs, ".")
		case 2:
			// Arbitrary raw bytes encoded as 3 base64url segments.
			hb := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(rt, "hdrBytes")
			pb := rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(rt, "payBytes")
			sb := rapid.SliceOfN(rapid.Byte(), 0, 96).Draw(rt, "sigBytes")
			raw = base64.RawURLEncoding.EncodeToString(hb) + "." +
				base64.RawURLEncoding.EncodeToString(pb) + "." +
				base64.RawURLEncoding.EncodeToString(sb)
		case 3:
			// Valid EdDSA header + valid claims shape, but random signature bytes.
			hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
			claimBytes, _ := json.Marshal(proxyAssertionClaims{
				Iss:      "https://proxy.example.com",
				Sub:      "owner@example.com",
				Role:     RoleFull,
				DeviceID: "dev-1",
				Iat:      now.Unix(),
				Exp:      now.Add(30 * time.Second).Unix(),
				Jti:      "jti-" + rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "jti"),
			})
			sig := rapid.SliceOfN(rapid.Byte(), 0, 96).Draw(rt, "sig")
			raw = base64.RawURLEncoding.EncodeToString(hdrBytes) + "." +
				base64.RawURLEncoding.EncodeToString(claimBytes) + "." +
				base64.RawURLEncoding.EncodeToString(sig)
		case 4:
			// Oversized token (> maxProxyAssertionBytes) rejected before decoding.
			extra := rapid.IntRange(1, 256).Draw(rt, "extra")
			raw = strings.Repeat("A", maxProxyAssertionBytes+extra)
		case 5:
			// Standard base64 (with padding or +/) in any segment.
			hb := rapid.SliceOfN(rapid.Byte(), 1, 64).Draw(rt, "stdHdr")
			pb := rapid.SliceOfN(rapid.Byte(), 1, 64).Draw(rt, "stdPay")
			sb := rapid.SliceOfN(rapid.Byte(), 64, 64).Draw(rt, "stdSig")
			raw = base64.StdEncoding.EncodeToString(hb) + "." +
				base64.StdEncoding.EncodeToString(pb) + "." +
				base64.StdEncoding.EncodeToString(sb)
		}

		p, err := v.Verify(trustedPeer, raw)
		if err == nil {
			rt.Fatalf("arbitrary unsigned input accepted: raw=%q principal=%+v", raw, p)
		}
		assertZeroPrincipal(rt, p)

		// Nil verifier also always fails closed.
		var nilV *ProxyAssertionVerifier
		if np, nerr := nilV.Verify(trustedPeer, raw); nerr == nil {
			rt.Fatalf("nil verifier accepted input: %+v", np)
		} else {
			assertZeroPrincipal(rt, np)
		}
	})

	v.mu.Lock()
	leaked := len(v.seenJTI)
	v.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("failed arbitrary verifications polluted seenJTI: %d entries", leaked)
	}
}

// TestRapidProxyAssertionSingleFaultFailClosed generates a fully valid assertion + verifier on every
// iteration, injects exactly one isolated adversarial fault (so no other check masks a broken gate),
// verifies that the faulted request fails closed without polluting seenJTI, and confirms the clean
// baseline assertion succeeds and cannot be replayed.
func TestRapidProxyAssertionSingleFaultFailClosed(t *testing.T) {
	pub1, priv1 := deterministicTestEd25519Key(0x31)
	pub2, priv2 := deterministicTestEd25519Key(0x42)
	_, privWrong := deterministicTestEd25519Key(0x53)

	baseNow := time.Unix(1_700_000_000, 0).UTC()
	allowedPeers := []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("::ffff:127.0.0.1"),
		netip.MustParseAddr("198.51.100.7"),
		netip.MustParseAddr("198.51.100.254"),
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("2001:db8::abcd"),
	}
	disallowedPeers := []netip.Addr{
		{},
		netip.MustParseAddr("203.0.113.10"),
		netip.MustParseAddr("192.0.2.1"),
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("2001:db8:1::1"),
		netip.MustParseAddr("::ffff:203.0.113.10"),
	}
	validScopes := []string{
		extwire.ScopeAgentsRead,
		extwire.ScopeAgentsControl,
		extwire.ScopeAgentsPermissionMode,
		extwire.ScopeHealthArchiveRead,
	}
	badScopes := []string{
		"admin.write",
		"not.a.scope",
		"hub.master",
		"*",
		"agents.*",
	}

	faults := []string{
		"peer_untrusted",
		"alg_invalid",
		"kid_unknown",
		"kid_missing_multikey",
		"sig_wrong_key",
		"tamper_header",
		"tamper_payload",
		"tamper_sig",
		"truncate_sig",
		"extra_segment",
		"pad_base64",
		"header_json_null",
		"payload_json_null",
		"issuer_mismatch",
		"subject_unlisted",
		"subject_empty",
		"role_disallowed",
		"device_id_invalid",
		"jti_empty",
		"iat_non_positive",
		"exp_not_after_iat",
		"ttl_exceeds_max",
		"iat_future_past_skew",
		"exp_past_skew",
		"timestamp_extreme_int64",
		"scope_disallowed",
	}

	rapid.Check(t, func(rt *rapid.T) {
		now := baseNow
		maxTTLSec := rapid.IntRange(1, MaxProxyAssertionTTLSeconds).Draw(rt, "maxTTLSec")
		clockSkewSec := rapid.IntRange(1, MaxProxyAssertionClockSkewSeconds).Draw(rt, "clockSkewSec")
		v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From: []string{"127.0.0.1/32", "198.51.100.0/24", "2001:db8::/64"},
			AssertionPublicKeys: map[string]string{
				"k1": base64.RawURLEncoding.EncodeToString(pub1),
				"k2": base64.StdEncoding.EncodeToString(pub2),
			},
			Issuer:           "https://proxy.example.com",
			AllowedSubjects:  []string{"owner@example.com", "alice@example.com"},
			AllowedRoles:     []string{RoleFull, RoleAnswer, RoleScoped},
			MaxTTLSeconds:    maxTTLSec,
			ClockSkewSeconds: clockSkewSec,
		}, func() time.Time { return now })
		if err != nil {
			rt.Fatalf("NewProxyAssertionVerifier: %v", err)
		}

		// Construct a guaranteed-valid baseline assertion.
		peer := rapid.SampledFrom(allowedPeers).Draw(rt, "peer")
		useK2 := rapid.Bool().Draw(rt, "useK2")
		kid := "k1"
		signer := priv1
		if useK2 {
			kid = "k2"
			signer = priv2
		}
		sub := rapid.SampledFrom([]string{"owner@example.com", "alice@example.com"}).Draw(rt, "sub")
		role := rapid.SampledFrom([]string{RoleFull, RoleAnswer, RoleScoped}).Draw(rt, "role")
		devID := "dev-" + rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "devSuffix")
		jti := "jti-" + rapid.StringMatching(`[a-z0-9_-]{4,16}`).Draw(rt, "jtiSuffix")
		ttlSec := rapid.IntRange(1, maxTTLSec).Draw(rt, "ttlSec")
		// Pick iat so both iat <= now + clockSkew and exp > now - clockSkew hold.
		minIatOffset := int64(-clockSkewSec - ttlSec + 1)
		maxIatOffset := int64(clockSkewSec)
		iatOffset := rapid.Int64Range(minIatOffset, maxIatOffset).Draw(rt, "iatOffset")
		iat := now.Unix() + iatOffset
		exp := iat + int64(ttlSec)

		var scopes []string
		if role == RoleScoped {
			scopes = []string{rapid.SampledFrom(validScopes).Draw(rt, "scope")}
		}

		hdr := jwsHeader{Alg: "EdDSA", Kid: kid}
		claims := proxyAssertionClaims{
			Iss:      "https://proxy.example.com",
			Sub:      sub,
			Role:     role,
			DeviceID: devID,
			Scopes:   scopes,
			Iat:      iat,
			Exp:      exp,
			Jti:      jti,
		}

		// Build mutated copy with exactly one fault.
		fault := rapid.SampledFrom(faults).Draw(rt, "fault")
		badPeer := peer
		badHdr := hdr
		badClaims := claims
		badSigner := signer
		rawOverride := ""
		postMutate := ""

		switch fault {
		case "peer_untrusted":
			badPeer = rapid.SampledFrom(disallowedPeers).Draw(rt, "badPeer")
		case "alg_invalid":
			badHdr.Alg = rapid.SampledFrom([]string{"none", "None", "NONE", "HS256", "RS256", "ES256", "eddsa", "Ed25519", ""}).Draw(rt, "badAlg")
		case "kid_unknown":
			badHdr.Kid = rapid.SampledFrom([]string{"k3", "unknown", "K1", "k1\x00"}).Draw(rt, "badKid")
		case "kid_missing_multikey":
			badHdr.Kid = rapid.SampledFrom([]string{"", "   "}).Draw(rt, "emptyKid")
		case "sig_wrong_key":
			if useK2 {
				badSigner = rapid.SampledFrom([]ed25519.PrivateKey{priv1, privWrong}).Draw(rt, "wrongSigner")
			} else {
				badSigner = rapid.SampledFrom([]ed25519.PrivateKey{priv2, privWrong}).Draw(rt, "wrongSigner")
			}
		case "tamper_header":
			postMutate = "flip_header"
		case "tamper_payload":
			postMutate = "flip_payload"
		case "tamper_sig":
			postMutate = "flip_sig"
		case "truncate_sig":
			postMutate = "truncate_sig"
		case "extra_segment":
			postMutate = "extra_dot"
		case "pad_base64":
			postMutate = "pad_base64"
		case "header_json_null":
			cb, _ := json.Marshal(badClaims)
			rawOverride = signRawJWS(badSigner, []byte("null"), cb)
		case "payload_json_null":
			hb, _ := json.Marshal(badHdr)
			rawOverride = signRawJWS(badSigner, hb, []byte("null"))
		case "issuer_mismatch":
			badClaims.Iss = rapid.SampledFrom([]string{"", "https://other.example.com", "https://proxy.example.com/", " https://proxy.example.com "}).Draw(rt, "badIss")
		case "subject_unlisted":
			badClaims.Sub = rapid.SampledFrom([]string{"intruder@example.com", "OWNER@example.com", "owner@example.com.evil"}).Draw(rt, "badSub")
		case "subject_empty":
			badClaims.Sub = rapid.SampledFrom([]string{"", "   ", "\t\n"}).Draw(rt, "emptySub")
		case "role_disallowed":
			badClaims.Role = rapid.SampledFrom([]string{"admin", RoleReadOnly, RoleExtension, "owner", "master", "", "   "}).Draw(rt, "badRole")
		case "device_id_invalid":
			badClaims.DeviceID = rapid.SampledFrom([]string{"", "   ", "dev 1", "dev\t1", "dev\n1", "dev\r1"}).Draw(rt, "badDevID")
		case "jti_empty":
			badClaims.Jti = rapid.SampledFrom([]string{"", "   ", "\t\r\n"}).Draw(rt, "emptyJTI")
		case "iat_non_positive":
			badClaims.Iat = rapid.Int64Range(-100, 0).Draw(rt, "nonPosIat")
		case "exp_not_after_iat":
			badClaims.Exp = badClaims.Iat - rapid.Int64Range(0, 30).Draw(rt, "nonPosDelta")
		case "ttl_exceeds_max":
			badClaims.Iat = now.Unix()
			badClaims.Exp = badClaims.Iat + int64(maxTTLSec) + rapid.Int64Range(1, 300).Draw(rt, "extraTTL")
		case "iat_future_past_skew":
			badClaims.Iat = now.Unix() + int64(clockSkewSec) + rapid.Int64Range(1, 300).Draw(rt, "extraFuture")
			badClaims.Exp = badClaims.Iat + 1
		case "exp_past_skew":
			// Boundary: now == exp + clockSkew is already expired (!now.Before(exp.Add(clockSkew))).
			badClaims.Exp = now.Unix() - int64(clockSkewSec) - rapid.Int64Range(0, 300).Draw(rt, "extraPast")
			badClaims.Iat = badClaims.Exp - 1
		case "timestamp_extreme_int64":
			mode := rapid.IntRange(0, 2).Draw(rt, "extremeMode")
			switch mode {
			case 0:
				badClaims.Iat = math.MaxInt64 - 62135596800
				badClaims.Exp = badClaims.Iat + 10
			case 1:
				badClaims.Iat = math.MaxInt64 - 10
				badClaims.Exp = math.MaxInt64
			case 2:
				badClaims.Iat = now.Unix()
				badClaims.Exp = math.MaxInt64
			}
		case "scope_disallowed":
			badClaims.Role = RoleScoped
			badClaims.Scopes = []string{rapid.SampledFrom(validScopes).Draw(rt, "goodScope"), rapid.SampledFrom(badScopes).Draw(rt, "badScope")}
		}

		badTok := rawOverride
		if badTok == "" {
			hb, err := json.Marshal(badHdr)
			if err != nil {
				rt.Fatalf("marshal bad header: %v", err)
			}
			cb, err := json.Marshal(badClaims)
			if err != nil {
				rt.Fatalf("marshal bad claims: %v", err)
			}
			badTok = mutateSignedToken(signRawJWS(badSigner, hb, cb), postMutate)
		}

		gotBad, badErr := v.Verify(badPeer, badTok)
		if badErr == nil {
			rt.Fatalf("fault %q accepted! principal=%+v peer=%v hdr=%+v claims=%+v", fault, gotBad, badPeer, badHdr, badClaims)
		}
		assertZeroPrincipal(rt, gotBad)

		// Critical fail-closed invariant: a rejected assertion must NOT burn the jti in seenJTI.
		// Verify that the clean baseline assertion with the exact same jti still succeeds.
		goodHB, _ := json.Marshal(hdr)
		goodCB, _ := json.Marshal(claims)
		goodTok := signRawJWS(signer, goodHB, goodCB)
		gotGood, goodErr := v.Verify(peer, goodTok)
		if goodErr != nil {
			rt.Fatalf("clean baseline rejected after fault %q: err=%v (iat=%d exp=%d now=%d ttl=%d skew=%d)",
				fault, goodErr, iat, exp, now.Unix(), maxTTLSec, clockSkewSec)
		}
		if gotGood.ID != "proxy:"+devID || gotGood.Name != sub || gotGood.Role != role ||
			gotGood.Kind != "trusted_proxy" || gotGood.RegisteredDevice {
			rt.Fatalf("unexpected principal for valid assertion: %+v", gotGood)
		}
		if !slices.Equal(gotGood.Scopes, scopes) {
			rt.Fatalf("scopes = %v, want %v", gotGood.Scopes, scopes)
		}

		// Immediate replay (both exact and whitespace-padded jti) must fail closed.
		if rp, rerr := v.Verify(peer, goodTok); rerr == nil {
			rt.Fatalf("exact replay accepted: %+v", rp)
		} else {
			assertZeroPrincipal(rt, rp)
		}
		paddedClaims := claims
		paddedClaims.Jti = "  " + jti + "\t"
		paddedCB, _ := json.Marshal(paddedClaims)
		if rp, rerr := v.Verify(peer, signRawJWS(signer, goodHB, paddedCB)); rerr == nil {
			rt.Fatalf("whitespace-padded jti replay accepted: %+v", rp)
		} else {
			assertZeroPrincipal(rt, rp)
		}
	})
}

// TestRapidProxyAssertionSingleKeyAndOptionalIssuer checks single-key omitted-kid fallback,
// optional issuer acceptance, whitespace trimming on sub/role/device_id/scopes, and scope deduplication.
func TestRapidProxyAssertionSingleKeyAndOptionalIssuer(t *testing.T) {
	pub1, priv1 := deterministicTestEd25519Key(0x61)
	now := time.Unix(1_700_000_000, 0).UTC()
	peer := netip.MustParseAddr("127.0.0.1")
	validScopes := []string{
		extwire.ScopeAgentsRead,
		extwire.ScopeAgentsControl,
		extwire.ScopeAgentsPermissionMode,
		extwire.ScopeHealthArchiveRead,
	}

	rapid.Check(t, func(rt *rapid.T) {
		v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"only": base64.RawURLEncoding.EncodeToString(pub1)},
			Issuer:              "",
			AllowedSubjects:     []string{"owner@example.com"},
			AllowedRoles:        []string{RoleFull, RoleAnswer, RoleScoped},
			MaxTTLSeconds:       60,
			ClockSkewSeconds:    15,
		}, func() time.Time { return now })
		if err != nil {
			rt.Fatalf("NewProxyAssertionVerifier: %v", err)
		}

		kid := rapid.SampledFrom([]string{"", "   ", "only", " only "}).Draw(rt, "kid")
		iss := rapid.SampledFrom([]string{"", "https://any-proxy.example.com", "custom-issuer"}).Draw(rt, "iss")
		role := rapid.SampledFrom([]string{RoleFull, RoleAnswer, RoleScoped}).Draw(rt, "role")
		s1 := rapid.SampledFrom(validScopes).Draw(rt, "s1")
		s2 := rapid.SampledFrom(validScopes).Draw(rt, "s2")
		rawScopes := []string{"  " + s1 + "  ", "", "   ", s1, s2}

		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: kid})
		claims := proxyAssertionClaims{
			Iss:      iss,
			Sub:      "  owner@example.com  ",
			Role:     " " + role + " ",
			DeviceID: " dev-single ",
			Scopes:   rawScopes,
			Iat:      now.Unix(),
			Exp:      now.Add(30 * time.Second).Unix(),
			Jti:      "jti-" + rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(rt, "jti"),
		}
		cb, _ := json.Marshal(claims)
		got, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb))
		if err != nil {
			rt.Fatalf("single-key assertion rejected: %v", err)
		}
		if got.ID != "proxy:dev-single" || got.Name != "owner@example.com" || got.Role != role || got.RegisteredDevice {
			rt.Fatalf("unexpected principal: %+v", got)
		}
		if role == RoleScoped {
			want := []string{s1}
			if s2 != s1 {
				want = append(want, s2)
			}
			if !slices.Equal(got.Scopes, want) {
				rt.Fatalf("deduped scopes = %v, want %v", got.Scopes, want)
			}
		} else if len(got.Scopes) != 0 {
			rt.Fatalf("non-scoped role %q leaked scopes: %v", role, got.Scopes)
		}
	})
}

func mutateSignedToken(tok, mode string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return tok
	}
	flipByte := func(s string) string {
		raw, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil || len(raw) == 0 {
			return s + "A"
		}
		raw[len(raw)/2] ^= 0x01
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	switch mode {
	case "flip_header":
		parts[0] = flipByte(parts[0])
		return strings.Join(parts, ".")
	case "flip_payload":
		parts[1] = flipByte(parts[1])
		return strings.Join(parts, ".")
	case "flip_sig":
		parts[2] = flipByte(parts[2])
		return strings.Join(parts, ".")
	case "truncate_sig":
		if len(parts[2]) > 4 {
			parts[2] = parts[2][:len(parts[2])-4]
		}
		return strings.Join(parts, ".")
	case "extra_dot":
		return tok + ".extra"
	case "pad_base64":
		return parts[0] + "==." + parts[1] + "." + parts[2]
	default:
		return tok
	}
}

// TestRapidProxyAssertionJTIReplayStateMachine models the bounded jti replay window across random
// monotonic clock steps, interleaved valid and invalid assertions, and key rotations.
func TestRapidProxyAssertionJTIReplayStateMachine(t *testing.T) {
	pub1, priv1 := deterministicTestEd25519Key(0x64)
	pub2, priv2 := deterministicTestEd25519Key(0x75)
	_, privWrong := deterministicTestEd25519Key(0x76)
	peer := netip.MustParseAddr("127.0.0.1")

	rapid.Check(t, func(rt *rapid.T) {
		clock := time.Unix(1_700_000_000, 0).UTC()
		clockSkewSec := rapid.IntRange(1, 30).Draw(rt, "clockSkewSec")
		maxTTLSec := rapid.IntRange(5, 60).Draw(rt, "maxTTLSec")

		v, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From: []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{
				"k1": base64.RawURLEncoding.EncodeToString(pub1),
				"k2": base64.RawURLEncoding.EncodeToString(pub2),
			},
			Issuer:           "https://proxy.example.com",
			AllowedSubjects:  []string{"owner@example.com"},
			AllowedRoles:     []string{RoleFull},
			MaxTTLSeconds:    maxTTLSec,
			ClockSkewSeconds: clockSkewSec,
		}, func() time.Time { return clock })
		if err != nil {
			rt.Fatalf("NewProxyAssertionVerifier: %v", err)
		}

		// Model of active jti retention windows: jti -> retainUntil (exp + clockSkew).
		active := make(map[string]time.Time)
		jtiPool := []string{"jti-a", "jti-b", "jti-c", "jti-d"}

		steps := rapid.IntRange(2, 20).Draw(rt, "steps")
		for range steps {
			stepSec := rapid.Int64Range(0, 45).Draw(rt, "stepSec")
			clock = clock.Add(time.Duration(stepSec) * time.Second)

			jti := rapid.SampledFrom(jtiPool).Draw(rt, "jti")
			ttl := rapid.IntRange(1, maxTTLSec).Draw(rt, "ttl")
			iat := clock.Unix()
			exp := clock.Add(time.Duration(ttl) * time.Second).Unix()
			claims := proxyAssertionClaims{
				Iss:      "https://proxy.example.com",
				Sub:      "owner@example.com",
				Role:     RoleFull,
				DeviceID: "dev-sm",
				Iat:      iat,
				Exp:      exp,
				Jti:      jti,
			}
			cb, _ := json.Marshal(claims)

			// Interleave invalid-signature attempts to prove they never record into active replay state.
			if rapid.Bool().Draw(rt, "invalidAttempt") {
				hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
				if p, err := v.Verify(peer, signRawJWS(privWrong, hdrBytes, cb)); err == nil {
					rt.Fatalf("bad-signature attempt accepted: %+v", p)
				}
				continue
			}

			kid := "k1"
			signer := priv1
			if rapid.Bool().Draw(rt, "useK2") {
				kid = "k2"
				signer = priv2
			}
			hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: kid})
			tok := signRawJWS(signer, hdrBytes, cb)

			until, seen := active[jti]
			isReplayed := seen && clock.Before(until)

			got, verifyErr := v.Verify(peer, tok)
			if isReplayed {
				if verifyErr == nil {
					rt.Fatalf("replayed jti=%q accepted at %v (retained until %v)", jti, clock, until)
				}
				assertZeroPrincipal(rt, got)
			} else {
				if verifyErr != nil {
					rt.Fatalf("non-replayed jti=%q rejected at %v: %v", jti, clock, verifyErr)
				}
				active[jti] = time.Unix(exp, 0).Add(time.Duration(clockSkewSec) * time.Second)
			}
		}
	})
}

func TestRapidProxyAssertionConfigValidationFailClosed(t *testing.T) {
	pub1, _ := deterministicTestEd25519Key(0x88)
	validKey := base64.RawURLEncoding.EncodeToString(pub1)

	rapid.Check(t, func(rt *rapid.T) {
		badTTL := rapid.OneOf(
			rapid.IntRange(-1000, -1),
			rapid.IntRange(MaxProxyAssertionTTLSeconds+1, 1000),
		).Draw(rt, "badTTL")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
			MaxTTLSeconds:       badTTL,
		}, nil); err == nil {
			rt.Fatalf("invalid MaxTTLSeconds=%d accepted", badTTL)
		}

		badSkew := rapid.OneOf(
			rapid.IntRange(-1000, -1),
			rapid.IntRange(MaxProxyAssertionClockSkewSeconds+1, 1000),
		).Draw(rt, "badSkew")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
			ClockSkewSeconds:    badSkew,
		}, nil); err == nil {
			rt.Fatalf("invalid ClockSkewSeconds=%d accepted", badSkew)
		}

		badRole := rapid.String().Filter(func(s string) bool {
			r := strings.TrimSpace(s)
			return r != "" && r != RoleFull && r != RoleAnswer && r != RoleScoped
		}).Draw(rt, "badRole")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
			AllowedRoles:        []string{badRole},
		}, nil); err == nil {
			rt.Fatalf("disallowed role %q accepted in config", badRole)
		}

		badKey := rapid.String().Filter(func(s string) bool {
			_, err := parseEd25519PublicKey(s)
			return err != nil
		}).Draw(rt, "badKey")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": badKey},
			AllowedSubjects:     []string{"owner@example.com"},
		}, nil); err == nil {
			rt.Fatalf("invalid public key %q accepted", badKey)
		}

		badHeader := rapid.StringMatching(`.*[^A-Za-z0-9_-].*`).Filter(func(s string) bool {
			return strings.TrimSpace(s) != "" && !validHeaderName(strings.TrimSpace(s))
		}).Draw(rt, "badHeader")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
			Header:              badHeader,
		}, nil); err == nil {
			rt.Fatalf("invalid header name %q accepted", badHeader)
		}

		badFrom := rapid.SampledFrom([]string{"0.0.0.0/0", "::/0", "::ffff:0.0.0.0/0", "not-a-cidr", "proxy.example.com/24"}).Draw(rt, "badFrom")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{badFrom},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
		}, nil); err == nil {
			rt.Fatalf("invalid/broad From %q accepted", badFrom)
		}

		blank := rapid.SampledFrom([]string{"", " ", "\t", "\r\n"}).Draw(rt, "blank")
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{blank: validKey},
			AllowedSubjects:     []string{"owner@example.com"},
		}, nil); err == nil {
			rt.Fatalf("blank kid %q accepted", blank)
		}
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{blank},
		}, nil); err == nil {
			rt.Fatalf("blank AllowedSubjects %q accepted", blank)
		}
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"k1": validKey},
			AllowedSubjects:     []string{"owner@example.com"},
			AllowedRoles:        []string{blank},
		}, nil); err == nil {
			rt.Fatalf("blank AllowedRoles %q accepted", blank)
		}
	})
}

func TestRapidTakeProxyAssertionAlwaysStrips(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		useCustom := rapid.Bool().Draw(rt, "useCustom")
		customHdr := ""
		activeHdr := DefaultProxyAssertionHeader
		if useCustom {
			customHdr = "X-Proxy-Assertion-" + rapid.StringMatching(`[A-Za-z0-9]{1,8}`).Draw(rt, "hdrSuffix")
			activeHdr = customHdr
		}

		nActive := rapid.IntRange(0, 3).Draw(rt, "nActive")
		nDefault := rapid.IntRange(0, 2).Draw(rt, "nDefault")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
		activeVals := make([]string, 0, nActive)
		for range nActive {
			val := rapid.SampledFrom([]string{"", "   ", "a.b.c", "  x.y.z  "}).Draw(rt, "activeVal")
			req.Header.Add(activeHdr, val)
			activeVals = append(activeVals, val)
		}
		if useCustom {
			for range nDefault {
				val := rapid.SampledFrom([]string{"", "d.e.f"}).Draw(rt, "defaultVal")
				req.Header.Add(DefaultProxyAssertionHeader, val)
			}
		}

		tok, present, cleaned := TakeProxyAssertion(req, customHdr)
		// Invariant 1: both default and custom headers are unconditionally stripped from cleaned request.
		if len(cleaned.Header.Values(DefaultProxyAssertionHeader)) != 0 {
			rt.Fatalf("default assertion header leaked downstream: %v", cleaned.Header.Values(DefaultProxyAssertionHeader))
		}
		if len(cleaned.Header.Values(activeHdr)) != 0 {
			rt.Fatalf("active assertion header %q leaked downstream: %v", activeHdr, cleaned.Header.Values(activeHdr))
		}

		// Invariant 2: multiple active headers fail closed (present=true, tok="").
		if len(activeVals) > 1 {
			if !present || tok != "" {
				rt.Fatalf("multiple active headers (%v): got tok=%q present=%v, want (\"\", true)", activeVals, tok, present)
			}
		}
		// Invariant 3: single active header yields trimmed token when non-blank, and absent when blank.
		if len(activeVals) == 1 {
			trimmed := strings.TrimSpace(activeVals[0])
			if trimmed == "" {
				if present || tok != "" {
					rt.Fatalf("single blank active header: got (%q, %v), want (\"\", false)", tok, present)
				}
			} else if !present || tok != trimmed {
				rt.Fatalf("single active header %q: got (%q, %v), want (%q, true)", activeVals[0], tok, present, trimmed)
			}
		}
	})
}

func TestProxyAssertionBoundaryRegressions(t *testing.T) {
	pub1, priv1 := deterministicTestEd25519Key(0x91)
	pub2, _ := deterministicTestEd25519Key(0x92)
	now := time.Unix(1_700_000_000, 0).UTC()
	peer := netip.MustParseAddr("127.0.0.1")

	v := validTestProxyVerifier(t, pub1, pub2, func() time.Time { return now })
	baseClaims := func(jti string) proxyAssertionClaims {
		return proxyAssertionClaims{
			Iss:      "https://proxy.example.com",
			Sub:      "owner@example.com",
			Role:     RoleFull,
			DeviceID: "dev-reg",
			Iat:      now.Unix(),
			Exp:      now.Add(60 * time.Second).Unix(),
			Jti:      jti,
		}
	}

	t.Run("exact TTL and clock skew boundaries", func(t *testing.T) {
		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})

		// Exact maxTTL (60s) and exact future skew boundary (iat = now + 15s) succeeds.
		cExactFuture := baseClaims("jti-exact-future")
		cExactFuture.Iat = now.Add(15 * time.Second).Unix()
		cExactFuture.Exp = cExactFuture.Iat + 60
		cb, _ := json.Marshal(cExactFuture)
		if _, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err != nil {
			t.Fatalf("exact future skew boundary rejected: %v", err)
		}

		// 1 second past future skew boundary (iat = now + 16s) rejected.
		cTooFuture := baseClaims("jti-too-future")
		cTooFuture.Iat = now.Add(16 * time.Second).Unix()
		cTooFuture.Exp = cTooFuture.Iat + 30
		cb, _ = json.Marshal(cTooFuture)
		if _, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err == nil {
			t.Fatal("1s past future skew boundary accepted")
		}

		// Exact expiry + skew boundary (now == exp + 15s) must fail closed (!now.Before(exp+skew)).
		cExactExp := baseClaims("jti-exact-exp")
		cExactExp.Exp = now.Add(-15 * time.Second).Unix()
		cExactExp.Iat = cExactExp.Exp - 30
		cb, _ = json.Marshal(cExactExp)
		if _, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err == nil {
			t.Fatal("exact expiry+skew boundary accepted")
		}

		// 1 second before expiry + skew boundary (exp = now - 14s) succeeds.
		cBeforeExp := baseClaims("jti-before-exp")
		cBeforeExp.Exp = now.Add(-14 * time.Second).Unix()
		cBeforeExp.Iat = cBeforeExp.Exp - 30
		cb, _ = json.Marshal(cBeforeExp)
		if _, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err != nil {
			t.Fatalf("1s before expiry+skew boundary rejected: %v", err)
		}
	})

	t.Run("extreme int64 timestamps fail closed", func(t *testing.T) {
		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
		for _, tc := range []struct {
			name     string
			iat, exp int64
		}{
			{"near_unixToInternal_wrap", math.MaxInt64 - 62135596800, math.MaxInt64 - 62135596800 + 10},
			{"max_int64_window", math.MaxInt64 - 10, math.MaxInt64},
			{"huge_ttl_clamp", now.Unix(), math.MaxInt64},
		} {
			c := baseClaims("jti-extreme-" + tc.name)
			c.Iat = tc.iat
			c.Exp = tc.exp
			cb, _ := json.Marshal(c)
			if p, err := v.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err == nil {
				t.Fatalf("%s: accepted %+v", tc.name, p)
			}
		}
	})

	t.Run("non-canonical base64 padding rejected", func(t *testing.T) {
		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
		cb, _ := json.Marshal(baseClaims("jti-padded"))
		tok := signRawJWS(priv1, hdrBytes, cb)
		parts := strings.Split(tok, ".")
		padded := parts[0] + "==." + parts[1] + "." + parts[2]
		if _, err := v.Verify(peer, padded); err == nil {
			t.Fatal("padded base64 JWS header accepted")
		}
	})

	t.Run("non-Ed25519 PEM public key rejected", func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("ecdsa.GenerateKey: %v", err)
		}
		der, err := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
		if err != nil {
			t.Fatalf("MarshalPKIXPublicKey: %v", err)
		}
		pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
		if _, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From:                []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{"ec": pemStr},
			AllowedSubjects:     []string{"owner@example.com"},
		}, nil); err == nil {
			t.Fatal("non-Ed25519 ECDSA PEM public key accepted")
		}
	})

	t.Run("ipv4-mapped ipv6 peer normalized", func(t *testing.T) {
		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
		cb, _ := json.Marshal(baseClaims("jti-v4mapped"))
		if _, err := v.Verify(netip.MustParseAddr("::ffff:127.0.0.1"), signRawJWS(priv1, hdrBytes, cb)); err != nil {
			t.Fatalf("IPv4-mapped IPv6 trusted peer rejected: %v", err)
		}
	})

	t.Run("duplicate whitespace-normalized kid rejected in config", func(t *testing.T) {
		_, err := NewProxyAssertionVerifier(&TrustedProxyConfig{
			From: []string{"127.0.0.1/32"},
			AssertionPublicKeys: map[string]string{
				"k1":   base64.RawURLEncoding.EncodeToString(pub1),
				" k1 ": base64.RawURLEncoding.EncodeToString(pub2),
			},
			AllowedSubjects: []string{"owner@example.com"},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "duplicate key id") {
			t.Fatalf("duplicate trimmed kid err = %v, want duplicate key id", err)
		}
	})

	t.Run("concurrent replay race admits at most one", func(t *testing.T) {
		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
		cb, _ := json.Marshal(baseClaims("jti-concurrent-race"))
		tok := signRawJWS(priv1, hdrBytes, cb)

		const workers = 16
		var accepted atomic.Int32
		var start sync.WaitGroup
		var done sync.WaitGroup
		start.Add(1)
		done.Add(workers)
		for range workers {
			go func() {
				defer done.Done()
				start.Wait()
				if _, err := v.Verify(peer, tok); err == nil {
					accepted.Add(1)
				}
			}()
		}
		start.Done()
		done.Wait()
		if got := accepted.Load(); got != 1 {
			t.Fatalf("concurrent replay admitted %d times, want exactly 1", got)
		}
	})

	t.Run("replay cache full fails closed", func(t *testing.T) {
		capV := validTestProxyVerifier(t, pub1, pub2, func() time.Time { return now })
		capV.mu.Lock()
		capV.sweptAt = now
		future := now.Add(time.Minute)
		for i := range proxyAssertionReplayCap {
			capV.seenJTI[string(rune('a'+i%26))+string(rune(i>>5))+strings.Repeat("x", 1)+base64.RawURLEncoding.EncodeToString([]byte{byte(i), byte(i >> 8), byte(i >> 16)})] = future
		}
		capV.mu.Unlock()

		hdrBytes, _ := json.Marshal(jwsHeader{Alg: "EdDSA", Kid: "k1"})
		cb, _ := json.Marshal(baseClaims("jti-over-cap"))
		if p, err := capV.Verify(peer, signRawJWS(priv1, hdrBytes, cb)); err == nil || !strings.Contains(err.Error(), "replay cache full") {
			t.Fatalf("over-cap Verify = (%+v, %v), want replay cache full", p, err)
		}
	})
}
