// Package cookiesync holds the cross-machine browser cookie sync rules extracted from the extension manager root:
// the ephemeral in-memory AES-256-GCM relay, strict site and exported-cookie verification reusing
// internal/browsercookies, and the profile capability gating rules. It owns no persistence and logs nothing.
//
//persona:layer library
package cookiesync

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookies"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxTTL bounds one relay entry's lifetime.
	MaxTTL = 10 * time.Minute
	// MaxEntries bounds concurrent relay entries.
	MaxEntries = 64
	// MaxBytes bounds total sealed bytes held in memory.
	MaxBytes = 32 << 20
	// MaxSites bounds one sync request's site list.
	MaxSites = 100
	// MaxCount bounds one export/import cookie count.
	MaxCount = browsercookies.MaxImport
	// MaxValueBytes bounds one cookie value.
	MaxValueBytes = browsercookies.MaxCookieValueBytes
)

// ErrCapabilityUnsupported reports a remote-profile call to a node that does not advertise
// nodeproto.RemoteBrowserCookiesV1.
var ErrCapabilityUnsupported = errors.New("node does not advertise remote_browser_cookies_v1")

type entry struct {
	nonce      []byte
	ciphertext []byte
	expiresAt  time.Time
}

type aad struct {
	Token         string                     `json:"t"`
	Source        string                     `json:"s"`
	Target        string                     `json:"d"`
	SourceProfile proto.BrowserCookieProfile `json:"sp,omitempty"`
	TargetProfile proto.BrowserCookieProfile `json:"tp,omitempty"`
	Sites         []string                   `json:"sites"`
}

func buildAAD(tok, src, dst string, srcProfile, dstProfile proto.BrowserCookieProfile, sites []string) []byte {
	raw, _ := json.Marshal(aad{
		Token: tok, Source: src, Target: dst,
		SourceProfile: srcProfile, TargetProfile: dstProfile, Sites: sites,
	})
	return raw
}

// Vault is an ephemeral in-memory AES-256-GCM relay with a random per-Vault 256-bit key and a fresh 12-byte nonce
// per transfer. Entries are zeroized when dropped. The zero Vault is ready to use.
type Vault struct {
	mu         sync.Mutex
	key        []byte
	entries    map[string]*entry
	totalBytes int
	now        func() time.Time
}

func (v *Vault) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *Vault) ensureKeyLocked() error {
	if len(v.key) == 32 {
		return nil
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return fmt.Errorf("init cookie sync key: %w", err)
	}
	v.key = k
	if v.entries == nil {
		v.entries = map[string]*entry{}
	}
	return nil
}

func (v *Vault) purgeExpiredLocked(now time.Time) {
	for tok, e := range v.entries {
		if !now.Before(e.expiresAt) {
			v.dropLocked(tok, e)
		}
	}
}

func (v *Vault) dropLocked(tok string, e *entry) {
	if e != nil {
		v.totalBytes -= len(e.ciphertext) + len(e.nonce)
		if v.totalBytes < 0 {
			v.totalBytes = 0
		}
		clear(e.nonce)
		clear(e.ciphertext)
	}
	delete(v.entries, tok)
}

// Put encrypts plaintext into a new relay entry bound by AAD to token, source/target machine and profile, and sites.
func (v *Vault) Put(plaintext []byte, src, dst string, srcProfile, dstProfile proto.BrowserCookieProfile, sites []string, ttl time.Duration) (string, error) {
	if ttl <= 0 || ttl > MaxTTL {
		ttl = MaxTTL
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock()
	v.purgeExpiredLocked(now)
	if err := v.ensureKeyLocked(); err != nil {
		return "", err
	}
	if len(v.entries) >= MaxEntries {
		return "", errors.New("too many concurrent browser cookie sync transfers; try again shortly")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	need := len(plaintext) + gcm.Overhead() + gcm.NonceSize()
	if need < 0 || v.totalBytes+need > MaxBytes {
		return "", errors.New("browser cookie sync buffer is full; try again shortly")
	}
	tokBytes := make([]byte, 16)
	if _, err := rand.Read(tokBytes); err != nil {
		return "", fmt.Errorf("generate cookie sync token: %w", err)
	}
	tok := hex.EncodeToString(tokBytes)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate cookie sync nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, plaintext, buildAAD(tok, src, dst, srcProfile, dstProfile, sites))
	v.entries[tok] = &entry{nonce: nonce, ciphertext: ct, expiresAt: now.Add(ttl)}
	v.totalBytes += len(ct) + len(nonce)
	return tok, nil
}

// Take authenticates and decrypts the relay entry bound to the same machines, profiles and sites.
func (v *Vault) Take(tok, src, dst string, srcProfile, dstProfile proto.BrowserCookieProfile, sites []string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock()
	v.purgeExpiredLocked(now)
	e, ok := v.entries[tok]
	if !ok {
		return nil, errors.New("cookie sync payload expired or unavailable")
	}
	if !now.Before(e.expiresAt) {
		v.dropLocked(tok, e)
		return nil, errors.New("cookie sync payload expired")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, e.nonce, e.ciphertext, buildAAD(tok, src, dst, srcProfile, dstProfile, sites))
	if err != nil {
		return nil, errors.New("cookie sync decryption failed")
	}
	return plain, nil
}

// Delete drops and zeroizes one relay entry.
func (v *Vault) Delete(tok string) {
	if tok == "" {
		return
	}
	v.mu.Lock()
	if e, ok := v.entries[tok]; ok {
		v.dropLocked(tok, e)
	}
	v.mu.Unlock()
}

// Size reports how many relay entries are held.
func (v *Vault) Size() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.entries)
}

// TotalBytes reports the sealed bytes currently held.
func (v *Vault) TotalBytes() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.totalBytes
}

// ValidateSites strictly validates every requested site through the shared browsercookies rules, failing closed on
// empty, wildcard, control-char, malformed-label, or bare public-suffix entries.
func ValidateSites(in []string) ([]string, error) {
	if len(in) > MaxSites {
		return nil, fmt.Errorf("at most %d sites may be synced at once", MaxSites)
	}
	return browsercookies.ValidateExportSites(in)
}

// VerifyExportedCookies enforces fail-closed Hub-side verification of every cookie returned by the source node
// before sealing or forwarding to the target machine, reusing browsercookies for domain and value validation.
func VerifyExportedCookies(cookies []proto.BrowserCookie, allowedSites []string) error {
	if len(cookies) > MaxCount {
		return fmt.Errorf("source machine returned more than %d cookies", MaxCount)
	}
	allowed := make(map[string]bool, len(allowedSites))
	for _, s := range allowedSites {
		allowed[s] = true
	}
	for _, c := range cookies {
		if c.Name == "" || len(c.Value) > MaxValueBytes {
			return errors.New("source machine returned an invalid or oversized cookie")
		}
		regs, err := browsercookies.ValidateExportSites([]string{c.Domain})
		if err != nil || len(regs) != 1 || !allowed[regs[0]] {
			return errors.New("source machine returned a cookie outside the requested sites")
		}
	}
	return nil
}

// WipeCookies overwrites every cookie value before dropping the slice.
func WipeCookies(cs []proto.BrowserCookie) {
	for i := range cs {
		cs[i] = proto.BrowserCookie{}
	}
}

// ValidateProfile validates a browser.cookies.* profile name through the shared browsercookies rules.
func ValidateProfile(profile string) (proto.BrowserCookieProfile, error) {
	return browsercookies.ValidateCookieProfile(profile)
}

// RequiresRemoteCapability reports whether profile selects a sidebar remote browser profile.
func RequiresRemoteCapability(profile proto.BrowserCookieProfile) bool {
	return browsercookies.IsRemoteCookieProfile(profile)
}

// CheckCapability rejects a remote profile when the target node does not advertise remote_browser_cookies_v1.
func CheckCapability(profile proto.BrowserCookieProfile, capable bool) error {
	if RequiresRemoteCapability(profile) && !capable {
		return ErrCapabilityUnsupported
	}
	return nil
}

// SameEndpoint reports whether source and target name the same machine and the same profile. Syncing a profile onto
// itself is refused; the same machine with two different profiles is allowed.
func SameEndpoint(srcID, dstID string, srcProfile, dstProfile proto.BrowserCookieProfile) bool {
	return srcID == dstID && srcProfile == dstProfile
}

// AddProfileParam forwards a non-assistant profile to the node; the assistant browser omits the field so older
// nodes keep their unchanged wire shape.
func AddProfileParam(params map[string]any, profile proto.BrowserCookieProfile) {
	if profile != proto.BrowserCookieProfileAssistant {
		params["profile"] = string(profile)
	}
}

// ProfileNote formats the audit log suffix naming a non-assistant profile, never a cookie value.
func ProfileNote(profile proto.BrowserCookieProfile) string {
	if profile == proto.BrowserCookieProfileAssistant {
		return ""
	}
	return " profile=" + string(profile)
}

// SyncProfileNote formats the audit log suffix naming source and target profiles.
func SyncProfileNote(src, dst proto.BrowserCookieProfile) string {
	if src == proto.BrowserCookieProfileAssistant && dst == proto.BrowserCookieProfileAssistant {
		return ""
	}
	return fmt.Sprintf(" profiles=%s->%s", profileLabel(src), profileLabel(dst))
}

func profileLabel(profile proto.BrowserCookieProfile) string {
	switch profile {
	case proto.BrowserCookieProfileAssistant:
		return "assistant"
	case proto.BrowserCookieProfileRemoteStrict, proto.BrowserCookieProfileRemotePrivateAllowed:
		return string(profile)
	default:
		return string(profile)
	}
}

// CallError maps a node's unknown-method reply to the outdated-node message.
func CallError(err error) error {
	if strings.Contains(err.Error(), "unknown method") {
		return i18n.Err("hub-browser_cookies.err_outdated")
	}
	return err
}

// CookieSites names the sites of an import for the log: at most 10, then how many more.
func CookieSites(cs []proto.BrowserCookie) string {
	seen := map[string]bool{}
	for _, c := range cs {
		seen[strings.TrimPrefix(strings.ToLower(c.Domain), ".")] = true
	}
	list := make([]string, 0, len(seen))
	for d := range seen {
		list = append(list, d)
	}
	sort.Strings(list)
	if len(list) > 10 {
		return strings.Join(list[:10], ",") + fmt.Sprintf(" +%d", len(list)-10)
	}
	return strings.Join(list, ",")
}
