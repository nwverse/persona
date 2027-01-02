package assistant

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

func isDesktopLauncher(name string) bool {
	list := mprobe.DefaultDiscovery.List()
	names := runtimeextras.ShellLauncherNames(len(list), func(i int) (string, bool) {
		return list[i].Name, list[i].RuntimeFallback
	})
	return desktop.IsLauncher(name, names)
}

const (
	resumeSignedInKeep = 10 * time.Minute
	resumeOtherKeep    = time.Minute
)

// AssistantProfileHeld reports whether a live process holds a conversation so signed-in resume must not copy its
// transcript or move it to another profile.
func AssistantProfileHeld(running, alive, working, releaseCompaction, subagentBusy bool) bool {
	return running || alive && (working || releaseCompaction || subagentBusy)
}

// IsManagedCustomClaudeProfile reports whether profile matches a literal CLAUDE_CONFIG_DIR configured on any
// catalogued managed Claude launcher.
func IsManagedCustomClaudeProfile(
	profile string,
	entries []proto.ManagedLauncher,
	resolvedConfigDir func(proto.ManagedLauncher) string,
	samePath func(a, b string) bool,
) bool {
	if profile == "" {
		return false
	}
	for _, l := range entries {
		if a := l.AgentType(); a != "" && a != "claude" {
			continue
		}
		if dir := resolvedConfigDir(l); dir != "" && samePath(profile, dir) {
			return true
		}
	}
	return false
}

func isOtherShellLauncherProfile(
	home, profilesRoot, launcher, selected, profile string,
	privateProfile bool,
	defaultClaudeDir, userClaudeDir string,
	recordedLauncher string,
	legacyProfile func() (string, error),
	samePath, withinPath, sameProfile func(a, b string) bool,
	configPath func(string) string,
	isManagedCatalog, isDesktopLauncher func(string) bool,
	isManagedCustomProfile func(string) bool,
	launcherOwnProfile func(name string) (string, error),
	shellLaunchers func() ([]proto.Launcher, error),
	probeFunctions func() bool,
) bool {
	if selected == "default" || profile == "" || samePath(profile, filepath.Join(home, ".claude")) {
		return false
	}
	if recordedLauncher != "" && recordedLauncher != launcher && isManagedCatalog(recordedLauncher) {
		return false
	}
	if isManagedCustomProfile(profile) {
		return false
	}
	if privateProfile {
		owner := filepath.Base(profile)
		if owner == launcher || !samePath(profile, filepath.Join(profilesRoot, owner)) {
			return false
		}
		if isManagedCatalog(owner) {
			return false
		}
		return true
	}
	if profilesRoot != "" && withinPath(profilesRoot, profile) {
		return false
	}
	if samePath(profile, defaultClaudeDir) || samePath(profile, userClaudeDir) {
		return false
	}
	legacy, legacyErr := legacyProfile()
	if legacyErr != nil {
		return false
	}
	if legacy != "" && (sameProfile(selected, legacy) || samePath(profile, configPath(legacy))) {
		return false
	}
	if recordedLauncher != "" && recordedLauncher != launcher && !proto.IsExternalLauncher(recordedLauncher) {
		if prevOwn, err := launcherOwnProfile(recordedLauncher); err == nil && prevOwn != "" && prevOwn != "default" && samePath(profile, configPath(prevOwn)) {
			return true
		}
	}
	list, err := shellLaunchers()
	if err != nil {
		return false
	}
	var fnLaunchers []string
	for _, l := range list {
		if l.Name == "" || l.Name == launcher || isDesktopLauncher(l.Name) {
			continue
		}
		if l.Agent != "" && l.Agent != "claude" {
			continue
		}
		if isManagedCatalog(l.Name) {
			continue
		}
		if l.ConfigDir != "" {
			if samePath(profile, configPath(l.ConfigDir)) {
				return true
			}
			continue
		}
		if l.ShellKind == proto.LauncherShellFunction && l.Name != recordedLauncher {
			fnLaunchers = append(fnLaunchers, l.Name)
		}
	}
	if len(fnLaunchers) > 0 && (probeFunctions == nil || probeFunctions()) {
		for _, name := range fnLaunchers {
			if otherOwn, err := launcherOwnProfile(name); err == nil && otherOwn != "" && otherOwn != "default" && samePath(profile, configPath(otherOwn)) {
				return true
			}
		}
	}
	return false
}

func signInCandidates(
	home, profilesRoot, launcher, selected, legacy string,
	sameProfile func(a, b string) bool,
	dirExists func(string) bool,
) []string {
	var out []string
	add := func(dir string) {
		if dir != "default" {
			dir = filepath.Clean(proto.ExpandHome(dir, home))
			if !filepath.IsAbs(dir) {
				return
			}
		}
		if sameProfile(dir, selected) || slices.ContainsFunc(out, func(c string) bool { return sameProfile(c, dir) }) {
			return
		}
		out = append(out, dir)
	}
	if profilesRoot != "" {
		if own := filepath.Join(profilesRoot, launcher); dirExists(own) {
			add(own)
		}
	}
	if legacy != "" {
		add(legacy)
	}
	return out
}

// otherShellLauncherProfile reports whether selected is either Persona's private profile of another non-managed
// launcher (<data dir>/profiles/<other>) or an external CLAUDE_CONFIG_DIR owned by another non-managed Claude shell
// launcher (PATH wrapper script, alias, or shell function). User-owned directories, managed connections (#10453), and
// arbitrary non-launcher paths return false. When probeFunctions is non-nil, it gates probing _claude_launchers
// functions without a static ConfigDir so non-signed-out profiles skip extra shell probes.
func (d Profiles) otherShellLauncherProfile(ctx context.Context, launcher, selected, recordedLauncher string, probeFunctions func() bool) bool {
	return isOtherShellLauncherProfile(
		d.home, d.Root(), launcher, selected, d.ConfigPath(selected), d.Private(d.ConfigPath(selected)),
		d.defaultDir, d.UserDir(), recordedLauncher,
		func() (string, error) { return d.Legacy(ctx, launcher) },
		SameScopePath, sessionScopeWithin, SameAssistantProfile, d.ConfigPath,
		func(name string) bool { entry, ok := d.managed.Catalog(name); return ok && !entry.Local },
		isDesktopLauncher, d.managedCustomProfile,
		func(name string) (string, error) { return d.Launcher(ctx, name) },
		func() ([]proto.Launcher, error) {
			if d.shell == nil {
				return nil, nil
			}
			return d.shell.List(ctx)
		},
		probeFunctions,
	)
}

// SignInCandidates returns the profiles signedInResume tries for launcher, in order, excluding selected: Persona's
// own profile of the launcher when it exists, then legacy (the user's own setup).
func (d Profiles) signInCandidates(ctx context.Context, launcher, selected string) []string {
	legacy, err := d.Legacy(ctx, launcher)
	if err != nil {
		legacy = ""
	}
	return signInCandidates(d.home, d.Root(), launcher, selected, legacy, SameAssistantProfile, profileDirExists)
}

func (d Profiles) managedCustomProfile(profile string) bool {
	entries := make([]proto.ManagedLauncher, 0)
	for _, entry := range d.managed.Entries() {
		if entry.Local {
			continue
		}
		entries = append(entries, entry)
	}
	return IsManagedCustomClaudeProfile(profile, entries, func(entry proto.ManagedLauncher) string {
		return shellcmd.LiteralPath(modelswitch.ProviderEnv(entry, "", "", false)["CLAUDE_CONFIG_DIR"], d.home)
	}, SameScopePath)
}

func profileDirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func sessionScopeWithin(root, path string) bool {
	if path == "" {
		return false
	}
	rel, err := filepath.Rel(ScopePath(root), ScopePath(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// resumeSignedIn moves a resume only when another shell profile is signed out
// and a candidate profile is signed in. It returns the copied transcript path.
func (d Profiles) resumeSignedIn(ctx context.Context, id, launcher, selected string, session ProfileSession, probe authProbe) (string, string) {
	if d.scope != nil || selected == "default" {
		return selected, ""
	}
	if entry, ok := d.managed.Launcher(launcher); ok && !entry.Local {
		return selected, ""
	}
	profile := d.ConfigPath(selected)
	newest := session.transcript
	if newest == "" || filepath.Base(newest) != id+".jsonl" {
		return selected, ""
	}
	project := filepath.Base(filepath.Dir(newest))
	src := filepath.Join(profile, "projects", project, id+".jsonl")
	if !HoldsNewestCopy(src, newest) {
		return selected, ""
	}
	signedOut := func() bool {
		return d.signInState(ctx, launcher, selected, probe) == proto.ClaudeNotLoggedIn
	}
	if !d.otherShellLauncherProfile(ctx, launcher, selected, session.recordedLauncher, signedOut) || !signedOut() {
		return selected, ""
	}
	for _, to := range d.signInCandidates(ctx, launcher, selected) {
		if d.signInState(ctx, launcher, to, probe) != proto.ClaudeLoggedIn {
			continue
		}
		dst := filepath.Join(d.ConfigPath(to), "projects", project)
		if err := CopyClaudeConversation(filepath.Dir(src), dst, id); err != nil {
			d.logf("assistant %s: %s is signed out of %s and signed in to %s, but the transcript could not be copied there: %v",
				shortProfileID(id), launcher, profile, d.ConfigPath(to), err)
			return selected, ""
		}
		path := filepath.Join(dst, id+".jsonl")
		d.logf("assistant %s: %s is signed out of %s: resumes in %s, where it is signed in (transcript copied)",
			shortProfileID(id), launcher, profile, d.ConfigPath(to))
		return to, path
	}
	return selected, ""
}

func (d Profiles) logf(format string, args ...any) {
	if d.logger != nil {
		d.logger.Printf(format, args...)
	}
}

func shortProfileID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// CopyClaudeConversation copies transcript <from>/<id>.jsonl and its directory <from>/<id> (subagents, tool results),
// when present, into project directory to. The transcript is written last and replaced whole (a temporary file
// renamed), so a copy that fails half way leaves no newer transcript there to resume, and the original stays intact.
func CopyClaudeConversation(from, to, id string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	dir := filepath.Join(from, id)
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(from, path)
			if err != nil {
				return err
			}
			target := filepath.Join(to, rel)
			switch {
			case d.IsDir():
				return os.MkdirAll(target, 0o700)
			case d.Type().IsRegular():
				return copyRegularFile(path, target)
			}
			return nil // a link or special file: not Claude Code's
		})
		if err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	src, err := os.Open(filepath.Join(from, id+".jsonl"))
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(to, "."+id+".jsonl.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing once renamed
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(to, id+".jsonl"))
}

func copyRegularFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}

type authProbe func(context.Context, string, string) (proto.ClaudeAuthStatus, error)

func (d Profiles) signInState(ctx context.Context, launcher, selected string, probe authProbe) string {
	key := [2]string{launcher, d.ConfigPath(selected)}
	if state, ok := d.owner.cachedResumeSignIn(key, time.Now()); ok {
		return state
	}
	state := proto.ClaudeAuthUnknown
	if st, err := probe(ctx, launcher, selected); err == nil && st.State != "" {
		state = st.State
	}
	d.owner.cacheResumeSignIn(key, state, time.Now())
	return state
}

// cachedResumeSignIn returns a fresh profile sign-in answer.
func (o *Owner) cachedResumeSignIn(key [2]string, now time.Time) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	answer, ok := o.resumeSignIn[key]
	if !ok {
		return "", false
	}
	keep := resumeOtherKeep
	if answer.state == proto.ClaudeLoggedIn {
		keep = resumeSignedInKeep
	}
	if now.Sub(answer.at) >= keep {
		return "", false
	}
	return answer.state, true
}

// cacheResumeSignIn stores one observed profile sign-in state.
func (o *Owner) cacheResumeSignIn(key [2]string, state string, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.resumeSignIn == nil {
		o.resumeSignIn = map[[2]string]resumeSignInAnswer{}
	}
	o.resumeSignIn[key] = resumeSignInAnswer{state: state, at: at}
}
