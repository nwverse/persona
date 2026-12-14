package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Grant is what the owner lets one extension's macOS sandbox read beyond its own directories (#31778): folders or
// files it may read (Read) and helper programs it may run (Exec). It comes only from the manager's machine config
// (`extension_sandbox_grants`), never from an extension's manifest or settings, and it never adds write access or
// network reach. An empty Grant changes nothing: the default profile stays exactly as it was.
type Grant struct {
	Read []string `json:"read,omitempty"`
	Exec []string `json:"exec,omitempty"`
}

// GrantedPath is one checked grant: the path as the owner wrote it (its symlinks are allowed on their own, as the
// extension's own directories' are) and the real path the profile names.
type GrantedPath struct {
	Path, Real string
	Exec       bool
}

// Limits on one extension's grant: a few helpers and folders, not a way to re-open the home directory piece by piece.
const (
	maxGrantRead = 16
	maxGrantExec = 8
)

// grantSecretDirs are folders under the home directory a grant may neither name, sit inside nor contain: credentials,
// and Persona's own state (its token is in ~/.persona/hub.json).
var grantSecretDirs = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".password-store",
	"Library/Keychains", ".local/share/keyrings", ".config/gcloud", ".config/gh",
	".persona", ".config/persona",
}

// grantSecretFiles are credential files under the home directory a grant may neither name nor contain.
var grantSecretFiles = []string{
	".netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass",
	".claude/.credentials.json", ".codex/auth.json", ".claude.json",
}

// ErrGrant is every refused grant; the wrapped message names the path and the rule.
var ErrGrant = errors.New("extension sandbox grant refused")

// ResolveGrant checks every path in g against home and returns them resolved, or the first refusal. It fails closed:
// one bad path refuses the whole grant (the caller does not start the extension), so a typo never turns into a
// silently smaller or larger sandbox. A path must be absolute and already clean (no "..", ".", "//" or trailing "/"),
// carry no glob or control characters, exist, and neither it nor its real path may be "/", the home directory, a
// folder above it, or a credential folder or file (inside, equal or containing). A helper must be a regular file with
// an execute bit that neither it nor its folder lets group or others write.
func ResolveGrant(home string, g Grant) ([]GrantedPath, error) {
	if len(g.Read) == 0 && len(g.Exec) == 0 {
		return nil, nil
	}
	if len(g.Read) > maxGrantRead || len(g.Exec) > maxGrantExec {
		return nil, fmt.Errorf("%w: at most %d read paths and %d programs", ErrGrant, maxGrantRead, maxGrantExec)
	}
	if home == "" || !filepath.IsAbs(home) {
		return nil, fmt.Errorf("%w: no home directory to check against", ErrGrant)
	}
	homes := []string{filepath.Clean(home)}
	if r, err := filepath.EvalSymlinks(home); err == nil && r != homes[0] {
		homes = append(homes, r)
	}
	var out []GrantedPath
	seen := map[string]bool{}
	add := func(p string, exec bool) error {
		real, err := checkGrantPath(homes, p, exec)
		if err != nil {
			return err
		}
		if key := fold(real) + map[bool]string{true: "\x00x"}[exec]; !seen[key] {
			seen[key] = true
			out = append(out, GrantedPath{Path: p, Real: real, Exec: exec})
		}
		return nil
	}
	for _, p := range g.Read {
		if err := add(p, false); err != nil {
			return nil, err
		}
	}
	for _, p := range g.Exec {
		if err := add(p, true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func checkGrantPath(homes []string, p string, exec bool) (string, error) {
	refuse := func(why string) (string, error) { return "", fmt.Errorf("%w: %q %s", ErrGrant, p, why) }
	if p == "" {
		return refuse("is empty")
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return refuse("has control characters")
	}
	if strings.ContainsAny(p, "*?[]{}") {
		return refuse("has glob characters; name exact paths")
	}
	if !filepath.IsAbs(p) {
		return refuse("is not an absolute path")
	}
	if filepath.Clean(p) != p {
		return refuse("is not clean (no \"..\", \".\", \"//\" or trailing \"/\")")
	}
	if why := grantOffLimits(homes, p); why != "" {
		return refuse(why)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return refuse("does not exist")
	}
	if why := grantOffLimits(homes, real); why != "" {
		return refuse("leads to " + real + ", which " + why)
	}
	fi, err := os.Stat(real)
	if err != nil {
		return refuse("cannot be read")
	}
	if !exec {
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return refuse("is neither a folder nor a regular file")
		}
		return real, nil
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return refuse("is not an executable regular file")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return refuse("is writable by group or others")
	}
	if di, err := os.Stat(filepath.Dir(real)); err != nil || di.Mode().Perm()&0o022 != 0 {
		return refuse("is in a folder writable by group or others")
	}
	return real, nil
}

// grantOffLimits is why p may not be granted, or "".
func grantOffLimits(homes []string, p string) string {
	fp := fold(p)
	if fp == "/" {
		return "is the root folder"
	}
	within := func(child, parent string) bool { return child == parent || strings.HasPrefix(child, parent+"/") }
	for _, h := range homes {
		fh := fold(h)
		if within(fh, fp) {
			return "is the home directory or a folder above it"
		}
		for _, s := range grantSecretDirs {
			fs := fold(filepath.Join(h, s))
			if within(fp, fs) || within(fs, fp) {
				return "holds or is inside a credential or Persona state folder"
			}
		}
		for _, s := range grantSecretFiles {
			if within(fold(filepath.Join(h, s)), fp) {
				return "is or holds a credential file"
			}
		}
	}
	return ""
}

// grantRules are the profile's rules for checked grants: read-only access to each path (a folder whole, a file or a
// program alone), and each symlink on the way to it as written, as linksOn allows the extension's own paths.
func grantRules(grants []GrantedPath) []string {
	q := func(s string) string { return fmt.Sprintf("%q", s) }
	var rules []string
	for _, g := range grants {
		match := "(literal " + q(g.Real) + ")"
		if fi, err := os.Stat(g.Real); err == nil && fi.IsDir() && !g.Exec {
			match = "(subpath " + q(g.Real) + ")"
		}
		rules = append(rules, "(allow file-read* "+match+")")
		if g.Exec {
			rules = append(rules, "(allow process-exec "+match+")")
		}
	}
	return rules
}

// fold compares paths as macOS's default file system does, case-insensitively, so ~/.SSH is refused as ~/.ssh is.
func fold(p string) string { return strings.ToLower(filepath.ToSlash(p)) }
