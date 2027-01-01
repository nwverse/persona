package cookiesync

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestVaultAES256GCMAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	v := &Vault{now: func() time.Time { return now }}
	secret := []byte(`[{"name":"sid","value":"super-secret-session-cookie"}]`)
	sites := []string{"example.com"}

	tok, err := v.Put(secret, "mac", "linux-cdp", "remote_strict", "remote_private_allowed", sites, 99*time.Hour)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if v.Size() != 1 {
		t.Fatalf("size = %d, want 1", v.Size())
	}

	v.mu.Lock()
	e := v.entries[tok]
	ctCopy := append([]byte(nil), e.ciphertext...)
	exp := e.expiresAt
	v.mu.Unlock()
	if bytes.Contains(ctCopy, []byte("super-secret-session-cookie")) || bytes.Equal(ctCopy, secret) {
		t.Fatal("ciphertext leaked plaintext cookie value")
	}
	if exp.Sub(now) != MaxTTL {
		t.Fatalf("TTL = %v, want clamped %v", exp.Sub(now), MaxTTL)
	}

	// Wrong AAD (swapped machine, profile or sites) must fail GCM authentication.
	for _, tc := range []struct {
		name     string
		src, dst string
		sp, tp   proto.BrowserCookieProfile
		sites    []string
	}{
		{"source", "wrong", "linux-cdp", "remote_strict", "remote_private_allowed", sites},
		{"target", "mac", "wrong", "remote_strict", "remote_private_allowed", sites},
		{"source profile", "mac", "linux-cdp", "remote_private_allowed", "remote_private_allowed", sites},
		{"target profile", "mac", "linux-cdp", "remote_strict", "remote_strict", sites},
		{"sites", "mac", "linux-cdp", "remote_strict", "remote_private_allowed", []string{"other.com"}},
	} {
		if _, err := v.Take(tok, tc.src, tc.dst, tc.sp, tc.tp, tc.sites); err == nil {
			t.Fatalf("%s in AAD should fail GCM open", tc.name)
		}
	}

	got, err := v.Take(tok, "mac", "linux-cdp", "remote_strict", "remote_private_allowed", sites)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("open = (%q, %v)", got, err)
	}

	oversized := make([]byte, MaxBytes)
	if _, err := v.Put(oversized, "mac", "linux-cdp", "", "", sites, time.Minute); err == nil {
		t.Fatal("oversized payload must fail pre-seal budget check")
	}

	now = now.Add(MaxTTL + time.Second)
	if _, err := v.Take(tok, "mac", "linux-cdp", "remote_strict", "remote_private_allowed", sites); err == nil {
		t.Fatal("expired entry must not open")
	}
	if v.Size() != 0 || v.TotalBytes() != 0 {
		t.Fatalf("expired entry not purged: size=%d bytes=%d", v.Size(), v.TotalBytes())
	}
}

// validProfileOracle is an independent oracle for the closed browser cookie profile set: it never calls the
// production predicate.
func validProfileOracle(profile string) bool {
	return profile == "" || profile == "remote_strict" || profile == "remote_private_allowed"
}

func remoteProfileOracle(profile string) bool {
	return profile == "remote_strict" || profile == "remote_private_allowed"
}

func sameEndpointOracle(srcID, dstID string, srcProfile, dstProfile proto.BrowserCookieProfile) bool {
	return srcID == dstID && srcProfile == dstProfile
}

func TestProfileValidationAndCapabilityGatingRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		profile := rapid.StringMatching(`[a-zA-Z0-9_./:-]{0,32}`).Draw(rt, "profile")
		got, err := ValidateProfile(profile)
		wantValid := validProfileOracle(profile)
		if wantValid != (err == nil) {
			rt.Fatalf("ValidateProfile(%q) error = %v, want valid %v", profile, err, wantValid)
		}
		if wantValid && string(got) != profile {
			rt.Fatalf("ValidateProfile(%q) = %q, want unchanged", profile, got)
		}
		typed := proto.BrowserCookieProfile(profile)
		if wantValid != typed.Valid() {
			rt.Fatalf("BrowserCookieProfile(%q).Valid() = %v, want %v", profile, typed.Valid(), wantValid)
		}
		capable := rapid.Bool().Draw(rt, "capable")
		capErr := CheckCapability(typed, capable)
		wantCapErr := remoteProfileOracle(profile) && !capable
		if wantCapErr != (capErr != nil) {
			rt.Fatalf("CheckCapability(%q, %v) = %v, want error %v", profile, capable, capErr, wantCapErr)
		}
		if remoteProfileOracle(profile) != RequiresRemoteCapability(typed) {
			rt.Fatalf("RequiresRemoteCapability(%q) disagreed with oracle", profile)
		}
	})
}

func TestCrossProfileSyncRulesRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		machines := []string{"mac", "linux", "phone"}
		profiles := []proto.BrowserCookieProfile{proto.BrowserCookieProfileAssistant, proto.BrowserCookieProfileRemoteStrict, proto.BrowserCookieProfileRemotePrivateAllowed}
		srcID := rapid.SampledFrom(machines).Draw(rt, "srcID")
		dstID := rapid.SampledFrom(machines).Draw(rt, "dstID")
		srcProfile := rapid.SampledFrom(profiles).Draw(rt, "srcProfile")
		dstProfile := rapid.SampledFrom(profiles).Draw(rt, "dstProfile")
		got := SameEndpoint(srcID, dstID, srcProfile, dstProfile)
		want := sameEndpointOracle(srcID, dstID, srcProfile, dstProfile)
		if got != want {
			rt.Fatalf("SameEndpoint(%q,%q,%q,%q) = %v, want %v", srcID, dstID, srcProfile, dstProfile, got, want)
		}
	})
}

func TestVerifyExportedCookiesReusesSharedRules(t *testing.T) {
	allowed := []string{"example.com"}
	ok := []proto.BrowserCookie{{Name: "sid", Value: "v", Domain: ".example.com"}}
	if err := VerifyExportedCookies(ok, allowed); err != nil {
		t.Fatalf("valid cookie rejected: %v", err)
	}
	for _, tc := range []proto.BrowserCookie{
		{Name: "sid", Value: "v", Domain: ".bank.example.org"},
		{Name: "sid", Value: strings.Repeat("x", MaxValueBytes+1), Domain: ".example.com"},
		{Name: "", Value: "v", Domain: ".example.com"},
		{Name: "sid", Value: "v", Domain: "com"},
		{Name: "sid", Value: "v", Domain: "bad..example.com"},
	} {
		if err := VerifyExportedCookies([]proto.BrowserCookie{tc}, allowed); err == nil {
			t.Fatalf("invalid cookie %+v accepted", tc)
		}
	}
}

func TestVaultJSONAADDoesNotLeakIntoWire(t *testing.T) {
	// The AAD struct is internal; ensure marshaling it stays a plain structured binding without cookie values.
	b := buildAAD("tok", "mac", "linux", "remote_strict", "", []string{"example.com"})
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["sp"] != "remote_strict" || decoded["tp"] != nil {
		t.Fatalf("unexpected AAD binding: %s", b)
	}
}
