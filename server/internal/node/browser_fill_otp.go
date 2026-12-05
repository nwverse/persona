package node

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The one-time code a fill with otp puts in (browser_fill.go): computed here at the moment of the fill (RFC 6238) from
// the field's secret as the provider gave it, so a code is never older than the fill. The secret itself never goes
// into a page.

// errNotOTP: the value is neither a one-time password's secret nor a code.
var errNotOTP = errors.New("this field is not a one-time password: give otp only for a 1Password one-time password field (or an otpauth:// secret)")

// currentCode is the code value stands for at now: the code itself when the provider already gave one (6 to 8
// digits, as op's ?attribute=otp answers), else the TOTP of an otpauth://totp/ URI or of a bare base32 secret
// (SHA-1, 6 digits, 30 seconds).
func currentCode(value []byte, now time.Time) (string, error) {
	v := strings.TrimSpace(string(value))
	if n := len(v); n >= 6 && n <= 8 && strings.Trim(v, "0123456789") == "" {
		return v, nil
	}
	secret, algo, digits, period := v, "SHA1", 6, 30
	if strings.HasPrefix(strings.ToLower(v), "otpauth://") {
		u, err := url.Parse(v)
		if err != nil || !strings.EqualFold(u.Host, "totp") {
			return "", errNotOTP
		}
		q := u.Query()
		secret = q.Get("secret")
		if a := q.Get("algorithm"); a != "" {
			algo = strings.ToUpper(a)
		}
		if d := q.Get("digits"); d != "" {
			if digits, err = strconv.Atoi(d); err != nil {
				return "", errNotOTP
			}
		}
		if p := q.Get("period"); p != "" {
			if period, err = strconv.Atoi(p); err != nil {
				return "", errNotOTP
			}
		}
	}
	key, err := base32Secret(secret)
	if err != nil {
		return "", err
	}
	defer clear(key)
	if digits < 6 || digits > 8 || period < 1 || period > 300 {
		return "", errNotOTP
	}
	var mac func() hash.Hash
	switch algo {
	case "SHA1":
		mac = sha1.New
	case "SHA256":
		mac = sha256.New
	case "SHA512":
		mac = sha512.New
	default:
		return "", errNotOTP
	}
	return totp(key, mac, now.Unix()/int64(period), digits), nil
}

// base32Secret decodes a TOTP secret as 1Password and authenticator apps write it: base32, any case, with spaces or
// padding or none. At least 80 bits, so ordinary words do not pass for one.
func base32Secret(s string) ([]byte, error) {
	s = strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "=", "").Replace(s))
	if len(s) < 16 || strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return nil, errNotOTP
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	if err != nil {
		return nil, errNotOTP
	}
	return key, nil
}

// totp is RFC 4226's HOTP of counter with key, digits long.
func totp(key []byte, mac func() hash.Hash, counter int64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	h := hmac.New(mac, key)
	h.Write(msg[:])
	sum := h.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", digits, bin%mod)
}
