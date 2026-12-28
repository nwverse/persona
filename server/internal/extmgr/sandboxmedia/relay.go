// Package sandboxmedia relays the single file an owner approves on a confirmation
// card from the host filesystem into an extension's own data directory, which the
// Linux sandbox bind-mounts at the same path. The sandbox has its own tmpfs on
// /tmp and does not mount the host home, so a sandboxed extension cannot read a
// host path directly. Only the approved file is copied; no directory is mounted.
//
//persona:layer library
package sandboxmedia

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
)

const (
	// RelayDir is the hub-managed directory inside an extension's data dir. It is
	// not a secret location: it holds a copy the hub created for one approved send.
	RelayDir = ".persona-media-relay"
	// relayTTL bounds a copy whose call never reached do (card expired, manager
	// restarted); the hub sweeps older directories at startup.
	relayTTL = time.Hour

	imageMost = 10 << 20
	fileMost  = 30 << 20
)

var secretDirs = map[string]bool{
	".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true,
	".docker": true, ".password-store": true, ".persona": true, ".larkx": true,
	".lark-cli": true, ".claude": true, ".codex": true,
}

var systemRoots = []string{
	"/proc", "/sys", "/dev", "/run", "/etc", "/private/etc", "/var/run", "/private/var/run",
}

var secretNames = map[string]bool{
	".netrc": true, "_netrc": true, ".git-credentials": true, ".npmrc": true,
	".pypirc": true, ".pgpass": true, ".boto": true, ".s3cfg": true,
	".dockercfg": true, "credentials": true, "credentials.json": true,
	"hub.json": true, "secrets.env": true, "authorized_keys": true, "known_hosts": true,
	"shadow": true, "id_rsa": true, "id_dsa": true, "id_ecdsa": true,
	"id_ed25519": true, "larkx.db": true,
}

var secretSuffixes = []string{
	".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".keychain",
	".keychain-db", ".gpg", ".asc", ".ppk", ".ovpn",
}

var controlChar = regexp.MustCompile(`[\x00-\x1f\x7f]`)

// ErrRefused is a host path that must never be relayed.
type ErrRefused struct{ reason string }

func (e *ErrRefused) Error() string { return e.reason }

// Reason returns the user-facing refusal reason.
func (e *ErrRefused) Reason() string { return e.reason }

// Relay is one prepared call's rewritten arguments and per-file commitments.
type Relay struct {
	dataDir string
	args    json.RawMessage
	dir     string
}

// Args returns the rewritten arguments sent to actions.describe and actions.do.
func (r *Relay) Args() json.RawMessage { return r.args }

// Dir returns the per-call directory holding the copies.
func (r *Relay) Dir() string { return r.dir }

// fileMeta is the hub-only commitment stored next to the rewritten args. The
// extension ignores the unknown field; payload hashes and durable approval cover it.
type fileMeta struct {
	Source string `json:"source"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Kind   string `json:"kind"`
}

const metaKey = "__persona_media_relay"

// Prepare validates every declared path arg on the host, copies each approved file
// into a fresh directory under DataDir/RelayDir and rewrites those args. It returns
// nil when no declared arg is present, so non-media calls are untouched.
func Prepare(ctx context.Context, dataDir string, args json.RawMessage, declared map[string]bool) (*Relay, error) {
	_ = ctx
	if len(args) == 0 || len(declared) == 0 || dataDir == "" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return nil, nil // the extension validates the shape; relay only handles strings
	}
	type plan struct {
		arg  string
		meta fileMeta
	}
	var plans []plan
	for arg := range declared {
		raw, ok := fields[arg]
		if !ok {
			continue
		}
		var path string
		if err := json.Unmarshal(raw, &path); err != nil || strings.TrimSpace(path) == "" {
			continue
		}
		kind := "file"
		if arg == "image" {
			kind = "image"
		}
		meta, err := inspectHostFile(path, kind)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan{arg: arg, meta: meta})
	}
	if len(plans) == 0 {
		return nil, nil
	}
	relayRoot := filepath.Join(dataDir, RelayDir)
	if err := os.MkdirAll(relayRoot, 0o700); err != nil {
		return nil, &ErrRefused{reason: "media relay directory unavailable"}
	}
	sweepOld(relayRoot, time.Now())
	dir := filepath.Join(relayRoot, randomHex(12))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, &ErrRefused{reason: "media relay directory unavailable"}
	}
	metas := map[string]fileMeta{}
	usedNames := map[string]bool{}
	for _, p := range plans {
		name := safeName(p.meta.Source)
		// image and file args may name different files with the same basename;
		// keep both distinct inside the per-call directory.
		if usedNames[name] {
			name = p.arg + "-" + name
		}
		usedNames[name] = true
		target := filepath.Join(dir, name)
		if err := copyFile(p.meta.Source, target, p.meta.Size); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		fields[p.arg], _ = json.Marshal(target)
		metas[p.arg] = p.meta
	}
	metaRaw, _ := json.Marshal(metas)
	fields[metaKey] = metaRaw
	out, err := json.Marshal(fields)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &Relay{dataDir: dataDir, args: out, dir: dir}, nil
}

// Verify re-checks the host files against the commitments frozen in the args and
// ensures the relay copies still match. It runs immediately before actions.do.
func Verify(args json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return err
	}
	raw, ok := fields[metaKey]
	if !ok {
		return nil
	}
	var metas map[string]fileMeta
	if err := json.Unmarshal(raw, &metas); err != nil {
		return &ErrRefused{reason: "media commitment missing"}
	}
	for arg, m := range metas {
		got, err := inspectHostFile(m.Source, m.Kind)
		if err != nil {
			return err
		}
		if got.SHA256 != m.SHA256 || got.Size != m.Size {
			return &ErrRefused{reason: "the file changed after confirmation; ask for a new card"}
		}
		var staged string
		if rawPath, ok := fields[arg]; ok && json.Unmarshal(rawPath, &staged) == nil {
			if err := verifyCopy(staged, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// Cleanup removes the single per-call relay directory named by the args. It is
// safe after a send, decline or expiry and never removes the shared relay root.
func Cleanup(args json.RawMessage) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return
	}
	for _, arg := range []string{"image", "file"} {
		var p string
		if rawPath, ok := fields[arg]; ok && json.Unmarshal(rawPath, &p) == nil && p != "" {
			if d, ok := relayDirOf(p); ok {
				_ = os.RemoveAll(d)
			}
			return
		}
	}
}

// Sweep removes relay directories older than the TTL; call at manager start.
func Sweep(dataDir string) { sweepOld(filepath.Join(dataDir, RelayDir), time.Now()) }

func relayDirOf(p string) (string, bool) {
	clean := filepath.Clean(p)
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == RelayDir {
			// Rejoin the absolute prefix and the relay root + id components.
			return "/" + filepath.Join(parts[1:i+2]...), true
		}
	}
	return "", false
}

// inspectHostFile applies the extension's host-side rules to the real path and
// returns its size and digest. O_NOFOLLOW ensures a symlink is never followed.
func inspectHostFile(path, kind string) (fileMeta, error) {
	full, err := checkedPath(path)
	if err != nil {
		return fileMeta{}, err
	}
	if reason := refuseSecret(full); reason != "" {
		return fileMeta{}, &ErrRefused{reason: reason}
	}
	fd, err := unix.Open(full, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errorsIsNotExist(err) {
			return fileMeta{}, &ErrRefused{reason: "file not found on the hub machine"}
		}
		if errorsIsLink(err) {
			return fileMeta{}, &ErrRefused{reason: "symbolic links are not allowed; give the file itself"}
		}
		return fileMeta{}, &ErrRefused{reason: "cannot read the file"}
	}
	f := os.NewFile(uintptr(fd), full)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fileMeta{}, &ErrRefused{reason: "cannot stat the file"}
	}
	if !st.Mode().IsRegular() {
		return fileMeta{}, &ErrRefused{reason: "only regular files can be sent"}
	}
	if st.Size() <= 0 {
		return fileMeta{}, &ErrRefused{reason: "the file is empty"}
	}
	most := int64(fileMost)
	if kind == "image" {
		most = imageMost
	}
	if st.Size() > most {
		return fileMeta{}, &ErrRefused{reason: "file is too large"}
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fileMeta{}, &ErrRefused{reason: "cannot read the file"}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if kind == "image" && !imageMagicAt(full) {
		return fileMeta{}, &ErrRefused{reason: "unsupported image format; send it as a file"}
	}
	return fileMeta{Source: full, SHA256: sum, Size: st.Size(), Kind: kind}, nil
}

func checkedPath(path string) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", &ErrRefused{reason: "an absolute path is required"}
	}
	if len(path) > 4096 || controlChar.MatchString(path) {
		return "", &ErrRefused{reason: "invalid path"}
	}
	full := filepath.Clean(path)
	name := filepath.Base(full)
	if name == "" || len(name) > 255 {
		return "", &ErrRefused{reason: "invalid file name"}
	}
	return full, nil
}

func refuseSecret(full string) string {
	low := strings.ToLower(filepath.ToSlash(full))
	for _, root := range systemRoots {
		if low == root || strings.HasPrefix(low, root+"/") {
			return "system directories cannot be sent"
		}
	}
	parts := strings.Split(strings.Trim(low, "/"), "/")
	name := parts[len(parts)-1]
	for _, part := range parts[:len(parts)-1] {
		if secretDirs[part] {
			return "credential or private directories cannot be sent"
		}
	}
	if secretNames[name] || strings.HasPrefix(name, ".env") || strings.HasSuffix(name, ".env") ||
		hasSecretSuffix(name) ||
		strings.HasPrefix(name, "id_rsa.") || strings.HasPrefix(name, "id_dsa.") ||
		strings.HasPrefix(name, "id_ecdsa.") || strings.HasPrefix(name, "id_ed25519.") {
		return "credentials or key files cannot be sent"
	}
	return ""
}

func hasSecretSuffix(name string) bool {
	for _, s := range secretSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

func safeName(path string) string {
	name := filepath.Base(filepath.Clean(path))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	if len(name) > 200 {
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		if len(stem) > 180 {
			stem = stem[:180]
		}
		name = stem + ext
	}
	return name
}

func copyFile(src, dst string, size int64) error {
	in, err := unix.Open(src, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return &ErrRefused{reason: "cannot read the file"}
	}
	inFile := os.NewFile(uintptr(in), src)
	defer inFile.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return &ErrRefused{reason: "cannot stage the file"}
	}
	defer out.Close()
	n, err := io.Copy(out, io.LimitReader(inFile, size+1))
	if err != nil || n != size {
		_ = os.Remove(dst)
		return &ErrRefused{reason: "file changed while copying"}
	}
	if err := out.Chmod(0o600); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func verifyCopy(path string, m fileMeta) error {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		// The copy may have been removed by a previous cleanup after an unknown
		// outcome; do not silently recreate it: the do call would then read a
		// path the card did not promise. Fail closed and ask for a new card.
		return &ErrRefused{reason: "staged file is missing; ask for a new confirmation"}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() != m.Size {
		return &ErrRefused{reason: "the staged file changed after confirmation"}
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return &ErrRefused{reason: "cannot verify the staged file"}
	}
	if hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
		return &ErrRefused{reason: "the staged file changed after confirmation"}
	}
	return nil
}

func imageMagicAt(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 12)
	n, _ := io.ReadFull(f, buf)
	return isImageMagic(buf[:n])
}

func isImageMagic(b []byte) bool {
	return hasPrefix(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) ||
		hasPrefix(b, []byte{0xff, 0xd8, 0xff}) ||
		hasPrefix(b, []byte("GIF87a")) || hasPrefix(b, []byte("GIF89a")) ||
		hasPrefix(b, []byte("BM")) ||
		(len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP")
}

func hasPrefix(b, p []byte) bool { return len(b) >= len(p) && string(b[:len(p)]) == string(p) }

func sweepOld(root string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > relayTTL {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

func errorsIsNotExist(err error) bool { return os.IsNotExist(err) }

func errorsIsLink(err error) bool {
	return os.IsExist(err) || strings.Contains(err.Error(), "symbolic link") ||
		strings.Contains(err.Error(), "too many levels of symbolic links")
}
