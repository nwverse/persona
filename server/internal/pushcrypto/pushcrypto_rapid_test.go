package pushcrypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	mrand "math/rand"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"pgregory.net/rapid"
)

type rapidTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	if testing.Short() {
		// rapid.Check reduces checks from 100 to 20 under -short, so a
		// Draw-driven branch map can miss a branch by chance. The deterministic
		// witnesses asserted by rapidRequireWitnessHits still verify every
		// branch under -short; default full runs enforce strict Draw-driven
		// branch coverage (see docs/lessons/testing.md).
		return
	}
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

// rapidStdSeal is an independent reference using only Go's crypto/hpke package.
func rapidStdSeal(tb rapidTB, pub *ecdh.PublicKey, info, plaintext []byte) []byte {
	tb.Helper()
	pk, err := hpke.NewDHKEMPublicKey(pub)
	if err != nil {
		tb.Fatalf("stdlib hpke public key: %v", err)
	}
	sealed, err := hpke.Seal(pk, hpke.HKDFSHA256(), hpke.AES256GCM(), info, plaintext)
	if err != nil {
		tb.Fatalf("stdlib hpke seal: %v", err)
	}
	return sealed
}

// rapidStdOpen is an independent reference using only Go's crypto/hpke package.
func rapidStdOpen(tb rapidTB, priv *ecdh.PrivateKey, info, sealed []byte) ([]byte, error) {
	tb.Helper()
	k, err := hpke.NewDHKEMPrivateKey(priv)
	if err != nil {
		tb.Fatalf("stdlib hpke private key: %v", err)
	}
	return hpke.Open(k, hpke.HKDFSHA256(), hpke.AES256GCM(), info, sealed)
}

func rapidPushKeyPool(t *testing.T, count int) []*ecdh.PrivateKey {
	t.Helper()
	keys := make([]*ecdh.PrivateKey, 0, count)
	for len(keys) < count {
		k, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate P-256 key: %v", err)
		}
		keys = append(keys, k)
	}
	return keys
}

func rapidPushKeyPoolURLSafe(t *testing.T, count int) []*ecdh.PrivateKey {
	t.Helper()
	keys := make([]*ecdh.PrivateKey, 0, count)
	for len(keys) < count {
		k, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate P-256 key: %v", err)
		}
		enc := base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
		if !strings.ContainsAny(enc, "+/") {
			continue
		}
		keys = append(keys, k)
	}
	return keys
}

func rapidPickString(rt *rapid.T, label string, values []string) string {
	return values[rapid.IntRange(0, len(values)-1).Draw(rt, label)]
}

func rapidSeededExact(rt *rapid.T, prefix string, length int) []byte {
	seed := rapid.Int64().Draw(rt, prefix+"seed")
	rng := mrand.New(mrand.NewSource(seed))
	buf := make([]byte, length)
	if length > 0 {
		if _, err := rng.Read(buf); err != nil {
			rt.Fatalf("seeded bytes: %v", err)
		}
	}
	return buf
}

func rapidSeededBytes(rt *rapid.T, prefix string, minLen, maxLen int) []byte {
	length := rapid.IntRange(minLen, maxLen).Draw(rt, prefix+"len")
	return rapidSeededExact(rt, prefix, length)
}

var rapidPlaintextKinds = []string{"empty", "one-byte", "random-binary", "utf8-json", "multi-kib"}

func rapidPlaintext(rt *rapid.T, prefix, kind string) []byte {
	switch kind {
	case "empty":
		return []byte{}
	case "one-byte":
		return []byte{rapid.Byte().Draw(rt, prefix+"byte")}
	case "random-binary":
		return rapidSeededBytes(rt, prefix+"bin", 2, 128)
	case "utf8-json":
		title := rapid.StringN(1, 24, 96).Draw(rt, prefix+"title")
		payload := map[string]any{"aps": map[string]any{"alert": map[string]any{"title": title}}}
		raw, err := json.Marshal(payload)
		if err != nil {
			rt.Fatalf("json marshal: %v", err)
		}
		return raw
	case "multi-kib":
		return rapidSeededBytes(rt, prefix+"big", 2048, 4096)
	default:
		rt.Fatalf("unknown plaintext kind %q", kind)
		return nil
	}
}

func TestRapidPushCryptoSealOpenRoundTrip(t *testing.T) {
	keys := rapidPushKeyPool(t, 4)
	required := make([]string, 0, len(rapidPlaintextKinds))
	for _, kind := range rapidPlaintextKinds {
		required = append(required, "plaintext:"+kind)
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 12).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			priv := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, prefix+"key")]
			kind := rapidPickString(rt, prefix+"kind", rapidPlaintextKinds)
			plaintext := rapidPlaintext(rt, prefix, kind)
			sealed1, err := Seal(priv.PublicKey(), plaintext)
			if err != nil {
				rt.Fatalf("Seal(%s): %v", kind, err)
			}
			if len(sealed1) != EncLen+len(plaintext)+16 {
				rt.Fatalf("sealed length = %d, want %d", len(sealed1), EncLen+len(plaintext)+16)
			}
			got, err := Open(priv, sealed1)
			if err != nil || !bytes.Equal(got, plaintext) {
				rt.Fatalf("Open(%s) = %q, %v", kind, got, err)
			}
			sealed2, err := Seal(priv.PublicKey(), plaintext)
			if err != nil {
				rt.Fatalf("second Seal(%s): %v", kind, err)
			}
			if len(sealed2) != len(sealed1) {
				rt.Fatalf("repeated Seal lengths differ: %d vs %d", len(sealed2), len(sealed1))
			}
			if bytes.Equal(sealed1[:EncLen], sealed2[:EncLen]) {
				rt.Fatalf("repeated Seal reused encapsulated key for %s", kind)
			}
			if bytes.Equal(sealed1[EncLen:], sealed2[EncLen:]) {
				rt.Fatalf("repeated Seal reused ciphertext for %s", kind)
			}
			genHits["plaintext:"+kind]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

var rapidInfoVariants = []string{"jarvis", "cutover", "empty", "padded", "case-mutated", "version-mutated", "random-bytes"}

func rapidInfoForVariant(rt *rapid.T, prefix, variant string) []byte {
	switch variant {
	case "jarvis":
		return []byte("jarvis push v1")
	case "cutover":
		return []byte("persona push v1")
	case "empty":
		return []byte{}
	case "padded":
		pads := []string{" ", "\x00", "  ", "\n", "\t"}
		bases := []string{"jarvis push v1", "persona push v1"}
		pad := rapidPickString(rt, prefix+"pad", pads)
		base := rapidPickString(rt, prefix+"padbase", bases)
		if rapid.Bool().Draw(rt, prefix+"padprefix") {
			return []byte(pad + base)
		}
		return []byte(base + pad)
	case "case-mutated":
		variants := []string{"Jarvis push v1", "jarvis Push v1", "jarvis push V1", "JARVIS PUSH V1", "Persona Push V1"}
		return []byte(rapidPickString(rt, prefix+"case", variants))
	case "version-mutated":
		variants := []string{"jarvis push v0", "jarvis push v2", "jarvis push v10", "persona push v0", "persona push v2", "jarvis push v1x"}
		return []byte(rapidPickString(rt, prefix+"version", variants))
	case "random-bytes":
		raw := rapidSeededBytes(rt, prefix+"info", 1, 64)
		for bytes.Equal(raw, []byte("jarvis push v1")) || bytes.Equal(raw, []byte("persona push v1")) {
			raw = append(raw, 0x00)
		}
		return raw
	default:
		rt.Fatalf("unknown info variant %q", variant)
		return nil
	}
}

func TestRapidPushCryptoDualInfoAndDomainSeparation(t *testing.T) {
	keys := rapidPushKeyPool(t, 4)
	required := make([]string, 0, len(rapidInfoVariants))
	for _, variant := range rapidInfoVariants {
		required = append(required, "info:"+variant)
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 16).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			priv := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, prefix+"key")]
			variant := rapidPickString(rt, prefix+"variant", rapidInfoVariants)
			info := rapidInfoForVariant(rt, prefix, variant)
			plaintext := rapidSeededBytes(rt, prefix+"plain", 0, 64)
			sealedByProd, err := Seal(priv.PublicKey(), plaintext)
			if err != nil {
				rt.Fatalf("Seal: %v", err)
			}
			stdGot, err := rapidStdOpen(rt, priv, []byte(compat.PushInfo), sealedByProd)
			if err != nil || !bytes.Equal(stdGot, plaintext) {
				rt.Fatalf("Seal output did not open under compat.PushInfo: %v", err)
			}
			if _, err := rapidStdOpen(rt, priv, []byte("persona push v1"), sealedByProd); err == nil {
				rt.Fatalf("Seal output opened under cutover info")
			}
			sealed := rapidStdSeal(rt, priv.PublicKey(), info, plaintext)
			got, err := Open(priv, sealed)
			accept := variant == "jarvis" || variant == "cutover"
			if accept {
				if err != nil || !bytes.Equal(got, plaintext) {
					rt.Fatalf("Open(%s) = %q, %v", variant, got, err)
				}
			} else {
				if err == nil {
					rt.Fatalf("Open accepted info variant %s (%x)", variant, info)
				}
				if got != nil {
					rt.Fatalf("Open returned plaintext for rejected info variant %s", variant)
				}
				stdPlain, stdErr := rapidStdOpen(rt, priv, info, sealed)
				if stdErr != nil || !bytes.Equal(stdPlain, plaintext) {
					rt.Fatalf("stdlib sanity open failed for %s: %v", variant, stdErr)
				}
			}
			genHits["info:"+variant]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

var rapidTamperAttacks = []string{"flip", "truncate-short", "truncate-partial", "append", "wrong-key"}
var rapidFlipRegions = []string{"enc", "ciphertext", "tag"}

func rapidFlipRegionBits(rt *rapid.T, prefix, region string, sealed []byte, flips int) []byte {
	mutated := append([]byte(nil), sealed...)
	var start, end int
	switch region {
	case "enc":
		start, end = 0, EncLen
	case "ciphertext":
		start, end = EncLen, len(sealed)-16
	case "tag":
		start, end = len(sealed)-16, len(sealed)
	default:
		rt.Fatalf("unknown flip region %q", region)
		return nil
	}
	if end <= start {
		rt.Fatalf("empty flip region %s (sealed length %d)", region, len(sealed))
	}
	totalBits := (end - start) * 8
	if flips > totalBits {
		rt.Fatalf("too many flips %d for region %s (%d bits)", flips, region, totalBits)
	}
	baseBit := rapid.IntRange(0, totalBits-1).Draw(rt, prefix+"flipbase")
	for j := 0; j < flips; j++ {
		bitIdx := (baseBit + j) % totalBits
		globalBit := start*8 + bitIdx
		mutated[globalBit/8] ^= byte(1 << uint(globalBit%8))
	}
	return mutated
}

func TestRapidPushCryptoTamperingAndKeyIsolation(t *testing.T) {
	keys := rapidPushKeyPool(t, 6)
	required := []string{
		"attack:flip-enc", "attack:flip-ciphertext", "attack:flip-tag",
		"bits:single", "bits:multi",
		"attack:truncate-short", "attack:truncate-partial", "attack:append", "attack:wrong-key",
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(16, 24).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			keyIdx := rapid.IntRange(0, len(keys)-1).Draw(rt, prefix+"key")
			priv := keys[keyIdx]
			plaintext := rapidSeededBytes(rt, prefix+"plain", 1, 64)
			sealed, err := Seal(priv.PublicKey(), plaintext)
			if err != nil {
				rt.Fatalf("Seal: %v", err)
			}
			attack := rapidPickString(rt, prefix+"attack", rapidTamperAttacks)
			switch attack {
			case "flip":
				region := rapidPickString(rt, prefix+"region", rapidFlipRegions)
				flips := rapid.IntRange(1, 4).Draw(rt, prefix+"flips")
				mutated := rapidFlipRegionBits(rt, prefix, region, sealed, flips)
				if _, err := Open(priv, mutated); err == nil {
					rt.Fatalf("Open accepted flipped %s region (flips=%d)", region, flips)
				}
				genHits["attack:flip-"+region]++
				if flips == 1 {
					genHits["bits:single"]++
				} else {
					genHits["bits:multi"]++
				}
			case "truncate-short":
				cut := rapid.IntRange(0, MinSealed-1).Draw(rt, prefix+"cut")
				mutated := append([]byte(nil), sealed[:cut]...)
				if _, err := Open(priv, mutated); err == nil {
					rt.Fatalf("Open accepted short truncation %d", cut)
				}
				genHits["attack:truncate-short"]++
			case "truncate-partial":
				cut := rapid.IntRange(MinSealed, len(sealed)-1).Draw(rt, prefix+"cut")
				mutated := append([]byte(nil), sealed[:cut]...)
				if _, err := Open(priv, mutated); err == nil {
					rt.Fatalf("Open accepted partial truncation %d", cut)
				}
				genHits["attack:truncate-partial"]++
			case "append":
				extra := rapidSeededBytes(rt, prefix+"extra", 1, 32)
				mutated := append(append([]byte(nil), sealed...), extra...)
				if _, err := Open(priv, mutated); err == nil {
					rt.Fatalf("Open accepted appended trailing bytes")
				}
				genHits["attack:append"]++
			case "wrong-key":
				otherIdx := (keyIdx + 1 + rapid.IntRange(0, len(keys)-2).Draw(rt, prefix+"other")) % len(keys)
				if otherIdx == keyIdx {
					rt.Fatalf("wrong-key selected the recipient key")
				}
				if _, err := Open(keys[otherIdx], sealed); err == nil {
					rt.Fatalf("Open accepted a distinct private key")
				}
				genHits["attack:wrong-key"]++
			default:
				rt.Fatalf("unknown attack %q", attack)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

var rapidPublicKeyCategories = []string{
	"valid", "invalid-base64", "url-safe", "unpadded", "url-safe-unpadded",
	"wrong-length", "compressed-02", "compressed-03", "invalid-prefix", "off-curve", "all-zero",
}

func TestRapidPushCryptoPublicKeyBoundaries(t *testing.T) {
	keys := rapidPushKeyPoolURLSafe(t, 8)
	required := make([]string, 0, len(rapidPublicKeyCategories))
	for _, category := range rapidPublicKeyCategories {
		required = append(required, "publickey:"+category)
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(12, 18).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			prefix := fmt.Sprintf("s%d_", i)
			category := rapidPickString(rt, prefix+"category", rapidPublicKeyCategories)
			priv := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, prefix+"key")]
			raw := priv.PublicKey().Bytes()
			switch category {
			case "valid":
				pub, err := PublicKey(base64.StdEncoding.EncodeToString(raw))
				if err != nil {
					rt.Fatalf("PublicKey(valid): %v", err)
				}
				if !bytes.Equal(pub.Bytes(), raw) {
					rt.Fatalf("PublicKey(valid) bytes differ")
				}
				msg := rapidSeededBytes(rt, prefix+"msg", 0, 32)
				sealed, err := Seal(pub, msg)
				if err != nil {
					rt.Fatalf("Seal(decoded): %v", err)
				}
				got, err := Open(priv, sealed)
				if err != nil || !bytes.Equal(got, msg) {
					rt.Fatalf("Open(decoded) = %q, %v", got, err)
				}
			case "invalid-base64":
				b := rapid.SliceOfN(rapid.SampledFrom([]byte("!@#$%^&*()-_")), 1, 32).Draw(rt, prefix+"b64")
				if _, err := PublicKey(string(b)); err == nil {
					rt.Fatalf("PublicKey accepted invalid base64 %q", b)
				}
			case "url-safe":
				s := base64.URLEncoding.EncodeToString(raw)
				if s == base64.StdEncoding.EncodeToString(raw) {
					rt.Fatalf("URL-safe encoding equals standard encoding")
				}
				if _, err := PublicKey(s); err == nil {
					rt.Fatalf("PublicKey accepted URL-safe base64")
				}
			case "unpadded":
				s := base64.RawStdEncoding.EncodeToString(raw)
				if s == base64.StdEncoding.EncodeToString(raw) {
					rt.Fatalf("unpadded encoding equals standard encoding")
				}
				if _, err := PublicKey(s); err == nil {
					rt.Fatalf("PublicKey accepted unpadded base64")
				}
			case "url-safe-unpadded":
				s := base64.RawURLEncoding.EncodeToString(raw)
				if s == base64.StdEncoding.EncodeToString(raw) {
					rt.Fatalf("URL-safe unpadded encoding equals standard encoding")
				}
				if _, err := PublicKey(s); err == nil {
					rt.Fatalf("PublicKey accepted URL-safe unpadded base64")
				}
			case "wrong-length":
				n := rapid.IntRange(0, 130).Draw(rt, prefix+"len")
				if n == len(raw) {
					n = (n + 1) % 131
				}
				buf := rapidSeededExact(rt, prefix+"wrong", n)
				if _, err := PublicKey(base64.StdEncoding.EncodeToString(buf)); err == nil {
					rt.Fatalf("PublicKey accepted wrong length %d", n)
				}
			case "compressed-02", "compressed-03":
				prefixByte := byte(0x02)
				if category == "compressed-03" {
					prefixByte = 0x03
				}
				compressed := make([]byte, 33)
				compressed[0] = prefixByte
				copy(compressed[1:], raw[1:33])
				if _, err := PublicKey(base64.StdEncoding.EncodeToString(compressed)); err == nil {
					rt.Fatalf("PublicKey accepted compressed point %s", category)
				}
			case "invalid-prefix":
				badPrefixes := []byte{0x00, 0x01, 0x05, 0x06, 0x07, 0xff}
				bad := append([]byte(nil), raw...)
				bad[0] = badPrefixes[rapid.IntRange(0, len(badPrefixes)-1).Draw(rt, prefix+"prefix")]
				if _, err := PublicKey(base64.StdEncoding.EncodeToString(bad)); err == nil {
					rt.Fatalf("PublicKey accepted invalid prefix %#x", bad[0])
				}
			case "off-curve":
				off := make([]byte, 65)
				off[0] = 0x04
				copy(off[1:], rapidSeededExact(rt, prefix+"off", 64))
				if _, err := PublicKey(base64.StdEncoding.EncodeToString(off)); err == nil {
					rt.Fatalf("PublicKey accepted random off-curve point")
				}
			case "all-zero":
				zeros := make([]byte, 65)
				if _, err := PublicKey(base64.StdEncoding.EncodeToString(zeros)); err == nil {
					rt.Fatalf("PublicKey accepted all-zero bytes")
				}
			default:
				rt.Fatalf("unknown PublicKey category %q", category)
			}
			genHits["publickey:"+category]++
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

const (
	rapidVectorPriv1        = "k3NIF1faUXeVep2OXHO31OOScPTQwm8v/Ki1mRZVGgM="
	rapidVectorPriv2        = "Nx02GYURCJVgV+sPzzF4S8AGzU+FBvFxDYg/o94K/QQ="
	rapidVectorEmpty        = "BJ1/DW2xH5iYRTIh2rcyAvk6FO56PCsz6vo3r/WTqzqhjT7++fnR5epkT+mcurOrhP0FVmkzit/WAuT/jIdGav/MsIUsbE9xn+A58BiABJil"
	rapidVectorCutover      = "BIolBFyCoXE4mcYjiQ+CedSpqRC4idR7+Cf/kJV1s3aUQtwjX4RFMI7k4eXRMz4KnypTIN11cB3gAY4JsRgCXnKSxdtQvsBUtKmDpiTezujhmHt25AS2tf5x4FxBEAU6wMHjxYwya7CP9DotgZS098QFFZ2KF8d4as6/dXO0s9/td7zM/Wj3JGN+mSI7Qgm1"
	rapidVectorUnicode      = "BBz6lVlfpyfUIL9nGttYvhzFBPgnx3rfWaN46mzuu1mSj9sLtp9nJZEc5+SYTQ6YPZEdGO33ufgthqYqgznDu6vggNbbKZRS8hXiCxo9Q5eIXi4AnhsLv9QBxosRzyLMKKsieYcH4/nHd9jXUY0af6kudLYL5EIHZlx7oMaHT3ez6IRLaVO7v7I3vwR0VQOdShN+fjRYO9sxNgQnrZ1klWbGv+Y9JvOHK6G0"
	rapidVectorSharedPriv   = "el2PlP5fa1q1OuNd1M8/leos7rSG4OzZEtfcyKlg6+c="
	rapidVectorSharedSealed = "BPiOTTGm5iJ8tQtSQqbHrovSzSW2yT+HV5ZEVWNfR5MxHcfJwmgfSpX9ObAWjgpGZDtRFUECe+QM3aLYLNx8tpxnkHQpRVbQB7BPH5sM3hC3TnI2ytruFlACROnZ5eckOeENMvMR95KJh7/d65/VCaK+zcafUX8sfqLHz8JCMfHOhPpFiBHMNej4OmTTkZ1ri6s81YWRb6PJ0D2gqe8PYnI9BE5vliK+hABGKhOQs+mUmXVhK2MbZerzwkFRCzYMJQEHd/NzaBHB78QCDQMy/hCRITH6EQyH8N2DX/79GZ1GKzqYC3f6oJYFZIZw/sKbbkmGlUnqOrN9gRCSERHyW+Lbc1fpeBqoDVV6F86z8xcTWygZ79I4ssqh2poGguuxeZWaMF6+hyE+xK3Ou9CVXLcGXiYSxCh9"
	rapidVectorSharedPlain  = "{\"aps\":{\"alert\":{\"title\":\"Claude \u5728\u95ee\u4f60\",\"subtitle\":\"\u91cd\u6784 \u00b7 \u7b14\u8bb0\u672c\",\"body\":\"\u8981\u7ee7\u7eed\u5417\uff1f\"},\"category\":\"INTERACTION_QUESTION\",\"thread-id\":\"s1\"},\"interaction_id\":\"ix1\",\"machine_id\":\"m1\",\"session_id\":\"s1\",\"iat\":1798000000}"
	rapidVectorCutoverPlain = "{\"aps\":{\"content-available\":1},\"jarvis_wake\":\"cutover-fixture\"}"
	rapidVectorUnicodePlain = "{\"aps\":{\"alert\":{\"title\":\"Persona \u4f60\u597d\",\"body\":\"\u6d88\u606f\"}},\"interaction_id\":\"ix-unicode\"}"
)

func rapidDecodePrivateKey(tb rapidTB, encoded string) *ecdh.PrivateKey {
	tb.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		tb.Fatalf("decode private key base64: %v", err)
	}
	priv, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		tb.Fatalf("decode private key: %v", err)
	}
	return priv
}

func rapidDecodeSealed(tb rapidTB, encoded string) []byte {
	tb.Helper()
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		tb.Fatalf("decode sealed base64: %v", err)
	}
	return sealed
}

func TestRapidPushCryptoCompatibilityVectors(t *testing.T) {
	witnessHits := map[string]int{}
	required := []string{
		"pin:info", "pin:lengths",
		"vector:shared-apple-go", "vector:empty-plaintext", "vector:cutover-info",
		"vector:unicode-apns", "vector:wrong-key", "vector:tag-flip",
		"vector:enc-flip", "vector:truncation", "vector:invalid-info",
		"publickey:valid", "publickey:invalid-base64", "publickey:url-safe",
		"publickey:unpadded", "publickey:url-safe-unpadded", "publickey:wrong-length-short",
		"publickey:wrong-length-empty", "publickey:compressed-02", "publickey:compressed-03",
		"publickey:invalid-prefix", "publickey:off-curve", "publickey:all-zero",
		"publickey:nil-seal",
	}
	if Info != "jarvis push v1" || compat.PushInfo != "jarvis push v1" {
		t.Fatalf("Info = %q, compat.PushInfo = %q, want jarvis push v1", Info, compat.PushInfo)
	}
	if cutoverInfo != "persona push v1" || cutoverInfo == Info {
		t.Fatalf("cutoverInfo = %q, want persona push v1", cutoverInfo)
	}
	witnessHits["pin:info"]++
	if EncLen != 65 || MinSealed != 81 || EncLen+16 != MinSealed {
		t.Fatalf("EncLen = %d, MinSealed = %d, want 65 and 81", EncLen, MinSealed)
	}
	witnessHits["pin:lengths"]++

	sharedPriv := rapidDecodePrivateKey(t, rapidVectorSharedPriv)
	sharedSealed := rapidDecodeSealed(t, rapidVectorSharedSealed)
	sharedPlain := []byte(rapidVectorSharedPlain)
	got, err := Open(sharedPriv, sharedSealed)
	if err != nil || !bytes.Equal(got, sharedPlain) {
		t.Fatalf("shared vector Open = %q, %v", got, err)
	}
	if len(sharedSealed) != EncLen+len(sharedPlain)+16 {
		t.Fatalf("shared vector length = %d, want %d", len(sharedSealed), EncLen+len(sharedPlain)+16)
	}
	stdGot, err := rapidStdOpen(t, sharedPriv, []byte(cutoverInfo), sharedSealed)
	if err != nil || !bytes.Equal(stdGot, sharedPlain) {
		t.Fatalf("shared vector stdlib Open = %q, %v", stdGot, err)
	}
	if _, err := rapidStdOpen(t, sharedPriv, []byte(compat.PushInfo), sharedSealed); err == nil {
		t.Fatalf("shared vector opened under jarvis info")
	}
	witnessHits["vector:shared-apple-go"]++

	p1 := rapidDecodePrivateKey(t, rapidVectorPriv1)
	p2 := rapidDecodePrivateKey(t, rapidVectorPriv2)

	emptySealed := rapidDecodeSealed(t, rapidVectorEmpty)
	if len(emptySealed) != MinSealed {
		t.Fatalf("empty vector length = %d, want %d", len(emptySealed), MinSealed)
	}
	got, err = Open(p1, emptySealed)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty vector Open = %q, %v", got, err)
	}
	stdGot, err = rapidStdOpen(t, p1, []byte(compat.PushInfo), emptySealed)
	if err != nil || len(stdGot) != 0 {
		t.Fatalf("empty vector stdlib Open = %q, %v", stdGot, err)
	}
	if _, err := rapidStdOpen(t, p1, []byte(cutoverInfo), emptySealed); err == nil {
		t.Fatalf("empty vector opened under cutover info")
	}
	witnessHits["vector:empty-plaintext"]++

	cutoverSealed := rapidDecodeSealed(t, rapidVectorCutover)
	cutoverPlain := []byte(rapidVectorCutoverPlain)
	got, err = Open(p1, cutoverSealed)
	if err != nil || !bytes.Equal(got, cutoverPlain) {
		t.Fatalf("cutover vector Open = %q, %v", got, err)
	}
	if _, err := rapidStdOpen(t, p1, []byte(compat.PushInfo), cutoverSealed); err == nil {
		t.Fatalf("cutover vector opened under jarvis info")
	}
	stdGot, err = rapidStdOpen(t, p1, []byte(cutoverInfo), cutoverSealed)
	if err != nil || !bytes.Equal(stdGot, cutoverPlain) {
		t.Fatalf("cutover vector stdlib Open = %q, %v", stdGot, err)
	}
	witnessHits["vector:cutover-info"]++

	unicodeSealed := rapidDecodeSealed(t, rapidVectorUnicode)
	unicodePlain := []byte(rapidVectorUnicodePlain)
	got, err = Open(p1, unicodeSealed)
	if err != nil || !bytes.Equal(got, unicodePlain) {
		t.Fatalf("unicode vector Open = %q, %v", got, err)
	}
	stdGot, err = rapidStdOpen(t, p1, []byte(compat.PushInfo), unicodeSealed)
	if err != nil || !bytes.Equal(stdGot, unicodePlain) {
		t.Fatalf("unicode vector stdlib Open = %q, %v", stdGot, err)
	}
	witnessHits["vector:unicode-apns"]++

	if _, err := Open(p2, unicodeSealed); err == nil {
		t.Fatalf("unicode vector opened with wrong key")
	}
	witnessHits["vector:wrong-key"]++

	tagFlipped := append([]byte(nil), unicodeSealed...)
	tagFlipped[len(tagFlipped)-1] ^= 1
	if _, err := Open(p1, tagFlipped); err == nil {
		t.Fatalf("tag-flipped vector opened")
	}
	witnessHits["vector:tag-flip"]++

	encFlipped := append([]byte(nil), unicodeSealed...)
	encFlipped[EncLen-1] ^= 1
	if _, err := Open(p1, encFlipped); err == nil {
		t.Fatalf("enc-flipped vector opened")
	}
	witnessHits["vector:enc-flip"]++

	for _, cut := range []int{0, MinSealed - 1, len(unicodeSealed) - 1} {
		truncated := append([]byte(nil), unicodeSealed[:cut]...)
		if _, err := Open(p1, truncated); err == nil {
			t.Fatalf("truncated vector (cut=%d) opened", cut)
		}
	}
	witnessHits["vector:truncation"]++

	invalidInfos := []struct {
		name string
		info []byte
	}{
		{"empty", []byte{}},
		{"padded", []byte("jarvis push v1 ")},
		{"case-mutated", []byte("Jarvis push v1")},
		{"version-mutated", []byte("jarvis push v2")},
		{"random", []byte{0x00, 0x01, 0x02, 0x03}},
	}
	for _, tc := range invalidInfos {
		sealed := rapidStdSeal(t, p1.PublicKey(), tc.info, unicodePlain)
		if _, err := Open(p1, sealed); err == nil {
			t.Fatalf("Open accepted invalid info %s", tc.name)
		}
		stdGot, err := rapidStdOpen(t, p1, tc.info, sealed)
		if err != nil || !bytes.Equal(stdGot, unicodePlain) {
			t.Fatalf("stdlib sanity open failed for info %s: %v", tc.name, err)
		}
	}
	witnessHits["vector:invalid-info"]++

	pubRaw := p1.PublicKey().Bytes()
	validB64 := base64.StdEncoding.EncodeToString(pubRaw)
	decoded, err := PublicKey(validB64)
	if err != nil || !bytes.Equal(decoded.Bytes(), pubRaw) {
		t.Fatalf("PublicKey(valid) = %v, %v", decoded, err)
	}
	witnessHits["publickey:valid"]++

	compressed02 := append([]byte{0x02}, pubRaw[1:33]...)
	compressed03 := append([]byte{0x03}, pubRaw[1:33]...)
	invalidPrefix := append([]byte{0x05}, pubRaw[1:]...)
	offCurve := make([]byte, 65)
	offCurve[0] = 0x04
	invalidCases := []struct {
		name string
		b64  string
	}{
		{"invalid-base64", "not base64!"},
		{"url-safe", base64.URLEncoding.EncodeToString(pubRaw)},
		{"unpadded", base64.RawStdEncoding.EncodeToString(pubRaw)},
		{"url-safe-unpadded", base64.RawURLEncoding.EncodeToString(pubRaw)},
		{"wrong-length-short", base64.StdEncoding.EncodeToString(pubRaw[:32])},
		{"wrong-length-empty", ""},
		{"compressed-02", base64.StdEncoding.EncodeToString(compressed02)},
		{"compressed-03", base64.StdEncoding.EncodeToString(compressed03)},
		{"invalid-prefix", base64.StdEncoding.EncodeToString(invalidPrefix)},
		{"off-curve", base64.StdEncoding.EncodeToString(offCurve)},
		{"all-zero", base64.StdEncoding.EncodeToString(make([]byte, 65))},
	}
	for _, tc := range invalidCases {
		if tc.name == "url-safe" || tc.name == "unpadded" || tc.name == "url-safe-unpadded" {
			if tc.b64 == validB64 {
				t.Fatalf("invalid variant %s equals valid encoding", tc.name)
			}
		}
		if _, err := PublicKey(tc.b64); err == nil {
			t.Fatalf("PublicKey accepted %s", tc.name)
		}
		witnessHits["publickey:"+tc.name]++
	}
	if _, err := Seal(nil, []byte("plaintext")); err == nil {
		t.Fatalf("Seal(nil) succeeded")
	}
	witnessHits["publickey:nil-seal"]++

	rapidRequireWitnessHits(t, witnessHits, required)
}
