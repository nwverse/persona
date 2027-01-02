package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"golang.org/x/sync/singleflight"
)

const (
	// ProfileProbeFresh is the maximum age of a cached launcher probe before a
	// caller takes a fresh probe.
	ProfileProbeFresh = 10 * time.Minute
	// ProfileProbeSettle is the quiet window required after a startup file edit
	// before trusting its size/mtime stamp.
	ProfileProbeSettle = 2 * time.Second
	// ProfileProbeRenew is the lead time before ProfileProbeFresh when an
	// active probe becomes due for background renewal.
	ProfileProbeRenew = 2 * time.Minute
	// ProfileProbeKeep is how long an idle probe stays eligible for background
	// renewal after its last caller read.
	ProfileProbeKeep = time.Hour
	// ProfileProbeTick is how often background renewal scans for due probes.
	ProfileProbeTick = time.Minute
	// ProfileProbeCacheCap bounds the number of cached launcher probes before
	// the map resets.
	ProfileProbeCacheCap = 256
)

type profileProbeEntry struct {
	at       time.Time
	stamp    string
	val      any
	err      error
	used     time.Time
	home     string
	launcher string
	args     []string
}

// ProfileProbeCache caches launcher probes keyed by home, launcher, and args,
// deduplicating concurrent probes with the same shell stamp.
type ProfileProbeCache struct {
	mu     sync.Mutex
	got    map[string]profileProbeEntry
	flight singleflight.Group
	nowFn  func() time.Time
}

var defaultProfileProbes = NewProfileProbeCache()

// NewProfileProbeCache constructs an empty launcher probe cache.
func NewProfileProbeCache() *ProfileProbeCache {
	return NewProfileProbeCacheWithClock(time.Now)
}

// NewProfileProbeCacheWithClock constructs a probe cache with an injected clock
// for deterministic testing.
func NewProfileProbeCacheWithClock(nowFn func() time.Time) *ProfileProbeCache {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ProfileProbeCache{got: map[string]profileProbeEntry{}, nowFn: nowFn}
}

// DefaultProfileProbeCache returns the process-wide launcher probe cache shared
// by Node instances in the same process.
func DefaultProfileProbeCache() *ProfileProbeCache {
	return defaultProfileProbes
}

// ProfileProbeKey builds the cache key for one home, launcher, and argument list.
func ProfileProbeKey(home, launcher string, args []string) string {
	key := home + "\x00" + launcher
	for _, a := range args {
		key += "\x00" + a
	}
	return key
}

// ProfileProbeDueForRenewal reports whether a cached probe entry belonging to
// home is valid, within ProfileProbeRenew of aging out, and was read within
// ProfileProbeKeep.
func ProfileProbeDueForRenewal(home, entryHome string, at, used, now time.Time, hasErr bool) bool {
	age := now.Sub(at)
	return entryHome == home && !hasErr && age >= ProfileProbeFresh-ProfileProbeRenew && age < ProfileProbeFresh &&
		now.Sub(used) < ProfileProbeKeep
}

// Get returns a fresh cached probe value or runs take once for all concurrent
// callers observing the same shell stamp. Context cancellation unblocks only
// the waiting caller; the shared probe finishes so subsequent callers see it.
func (c *ProfileProbeCache) Get(
	ctx context.Context,
	home, launcher string,
	args []string,
	stamp string,
	settled bool,
	take func(context.Context) (val any, accept bool, err error),
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := ProfileProbeKey(home, launcher, args)
	now := c.nowFn()
	c.mu.Lock()
	entry, hit := c.got[key]
	if hit && settled && entry.stamp == stamp && entry.err == nil && now.Sub(entry.at) < ProfileProbeFresh {
		entry.used = now
		c.got[key] = entry
		c.mu.Unlock()
		return entry.val, nil
	}
	// Register this miss before a concurrent probe can publish its answer
	// and leave the flight. DoChan starts the probe asynchronously.
	got := c.flight.DoChan(key+"\x00"+stamp, func() (any, error) {
		return c.take(context.WithoutCancel(ctx), key, stamp, home, launcher, args, false, take), nil
	})
	c.mu.Unlock()
	select {
	case r := <-got:
		k := r.Val.(profileProbeEntry)
		return k.val, k.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *ProfileProbeCache) take(
	ctx context.Context,
	key, stamp, home, launcher string,
	args []string,
	renewal bool,
	take func(context.Context) (val any, accept bool, err error),
) profileProbeEntry {
	val, accept, err := take(ctx)
	now := c.nowFn()
	k := profileProbeEntry{
		at: now, stamp: stamp, val: val, err: err, used: now,
		home: home, launcher: launcher, args: slices.Clone(args),
	}
	if err != nil || !accept {
		return k
	}
	c.mu.Lock()
	if old, ok := c.got[key]; ok && renewal {
		k.used = old.used
	}
	if len(c.got) > ProfileProbeCacheCap {
		c.got = map[string]profileProbeEntry{}
	}
	c.got[key] = k
	c.mu.Unlock()
	return k
}

// RunRenewLoop runs renew on every ProfileProbeTick until ctx is cancelled.
func RunProfileProbeRenewLoop(ctx context.Context, renew func(context.Context) int) {
	t := time.NewTicker(ProfileProbeTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			renew(ctx)
		}
	}
}

// Renew refreshes every due cached probe belonging to home one at a time,
// preserving each entry's last-used time and skipping unsettled startup files.
func (c *ProfileProbeCache) Renew(
	ctx context.Context,
	home string,
	stampFn func(launcher string) (string, bool),
	takeFn func(ctx context.Context, launcher string, args []string) (val any, accept bool, err error),
) int {
	now := c.nowFn()
	var keys []string
	c.mu.Lock()
	for key, entry := range c.got {
		if ProfileProbeDueForRenewal(home, entry.home, entry.at, entry.used, now, entry.err != nil) {
			keys = append(keys, key)
		}
	}
	c.mu.Unlock()
	slices.Sort(keys)
	renewed := 0
	for _, key := range keys {
		if ctx.Err() != nil {
			break
		}
		c.mu.Lock()
		entry, ok := c.got[key]
		c.mu.Unlock()
		if !ok || !ProfileProbeDueForRenewal(home, entry.home, entry.at, entry.used, c.nowFn(), entry.err != nil) {
			continue
		}
		stamp, settled := stampFn(entry.launcher)
		if !settled {
			continue
		}
		c.flight.Do(key+"\x00"+stamp, func() (any, error) {
			return c.take(context.WithoutCancel(ctx), key, stamp, home, entry.launcher, entry.args, true, func(ctx context.Context) (any, bool, error) {
				return takeFn(ctx, entry.launcher, entry.args)
			}), nil
		})
		renewed++
	}
	return renewed
}

// AgeEntry shifts one cached entry's creation timestamp back by d.
func (c *ProfileProbeCache) AgeEntry(key string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.got[key]; ok {
		entry.at = entry.at.Add(-d)
		c.got[key] = entry
	}
}

// AgeHome shifts both creation and last-used timestamps back by d for every
// cached probe belonging to home.
func (c *ProfileProbeCache) AgeHome(home string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.got {
		if entry.home == home {
			entry.at = entry.at.Add(-d)
			entry.used = entry.used.Add(-d)
			c.got[key] = entry
		}
	}
}

// EntryTimes returns the creation and last-used timestamps for key.
func (c *ProfileProbeCache) EntryTimes(key string) (at, used time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.got[key]
	return entry.at, entry.used, ok
}

// SetHomeTimes sets creation and last-used timestamps for every cached entry
// belonging to home.
func (c *ProfileProbeCache) SetHomeTimes(home string, at, used time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.got {
		if entry.home == home {
			entry.at = at
			entry.used = used
			c.got[key] = entry
		}
	}
}

// ShellStampWithDiscovery hashes the node environment, shell startup files, and discovered launcher wrapper scripts.
func ShellStampWithDiscovery(home, launcher string, fingerprint func(string) string) (string, bool) {
	return ShellStamp(home, launcher, mprobe.DefaultDiscovery.StampScriptPaths(launcher), fingerprint)
}

// TakeProbe executes either a login-shell env probe (empty launcher) or a launcher probe and verifies that any
// wrapper script did not change during the probe.
func TakeProbe(
	ctx context.Context,
	launcher string,
	args []string,
	runShell func(context.Context, string) (string, error),
	runLauncher func(context.Context, string, ...string) (mprobe.Probe, error),
	fingerprint func(string) string,
) (mprobe.Probe, bool, error) {
	var p mprobe.Probe
	var err error
	if launcher == "" {
		p, err = mprobe.ShellEnvProbe(ctx, runShell)
	} else {
		p, err = runLauncher(ctx, launcher, args...)
	}
	if err != nil {
		return p, false, err
	}
	accept := p.File == "" || (p.FileFP != "" && fingerprint(p.File) == p.FileFP)
	return p, accept, nil
}

// GetProbe returns a cached launcher or login-shell probe for home, taking a fresh one when missing, expired, or
// invalidated by startup-file or wrapper edits.
func (c *ProfileProbeCache) GetProbe(
	ctx context.Context,
	home, launcher string,
	args []string,
	fingerprint func(string) string,
	take func(context.Context, string, []string) (mprobe.Probe, bool, error),
) (mprobe.Probe, error) {
	if err := ctx.Err(); err != nil {
		return mprobe.Probe{}, err
	}
	stamp, settled := ShellStampWithDiscovery(home, launcher, fingerprint)
	val, err := c.Get(ctx, home, launcher, args, stamp, settled, func(probeCtx context.Context) (any, bool, error) {
		return take(probeCtx, launcher, args)
	})
	p, _ := val.(mprobe.Probe)
	return p, err
}

// RenewHome refreshes every due cached probe belonging to home and returns how many were renewed.
func (c *ProfileProbeCache) RenewHome(
	ctx context.Context,
	home string,
	fingerprint func(string) string,
	take func(context.Context, string, []string) (mprobe.Probe, bool, error),
) int {
	return c.Renew(
		ctx,
		home,
		func(launcher string) (string, bool) { return ShellStampWithDiscovery(home, launcher, fingerprint) },
		func(probeCtx context.Context, launcher string, args []string) (any, bool, error) {
			return take(probeCtx, launcher, args)
		},
	)
}

// LauncherProfileEnv returns the probed environment map for launcher or a contextual error refusing profile selection.
func (c *ProfileProbeCache) LauncherProfileEnv(
	ctx context.Context,
	home, launcher string,
	fingerprint func(string) string,
	take func(context.Context, string, []string) (mprobe.Probe, bool, error),
) (map[string]string, error) {
	p, err := c.GetProbe(ctx, home, launcher, nil, fingerprint, take)
	if err != nil {
		return nil, fmt.Errorf("launcher %q probe did not answer; refusing to select a profile or start a session: %w", launcher, err)
	}
	return p.Env, nil
}

// ShellStamp hashes the node environment, interactive shell startup files, and
// launcher wrapper scripts so edits invalidate cached probes immediately.
func ShellStamp(home, launcher string, extraScripts []string, fingerprint func(string) string) (string, bool) {
	var scriptPaths []string
	if launcher != "" {
		if p, err := exec.LookPath(launcher); err == nil {
			scriptPaths = append(scriptPaths, p)
		}
	}
	scriptPaths = append(scriptPaths, extraScripts...)
	return ShellStampAt(home, os.Environ(), os.Getenv("ZDOTDIR"), scriptPaths, fingerprint, time.Now)
}

// ShellStampAt computes ShellStamp with explicit environment, ZDOTDIR, script
// paths, fingerprinter, and clock for deterministic unit tests.
func ShellStampAt(
	home string,
	environ []string,
	zdotdir string,
	scriptPaths []string,
	fingerprint func(string) string,
	nowFn func() time.Time,
) (stamp string, settled bool) {
	h := sha256.New()
	env := slices.Clone(environ)
	slices.Sort(env)
	for _, kv := range env {
		h.Write([]byte(kv))
		h.Write([]byte{0})
	}
	zdot := cmp.Or(zdotdir, home)
	files := []string{
		filepath.Join(zdot, ".zshenv"), filepath.Join(zdot, ".zshrc"),
		filepath.Join(zdot, ".zprofile"), filepath.Join(zdot, ".zlogin"),
		filepath.Join(home, ".bashrc"), filepath.Join(home, ".bash_profile"), filepath.Join(home, ".bash_login"), filepath.Join(home, ".profile"),
		"/etc/zshenv", "/etc/zshrc", "/etc/zsh/zshenv", "/etc/zsh/zshrc", "/etc/bash.bashrc",
	}
	files = append(files, scriptPaths...)
	now := nowFn()
	settled = true
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\n", f, st.Size(), st.ModTime().UnixNano())
			if now.Sub(st.ModTime()) < ProfileProbeSettle {
				settled = false
			}
		}
	}
	if fingerprint != nil {
		for _, p := range scriptPaths {
			fmt.Fprintf(h, "script-fp:%s\x00%s\n", p, fingerprint(p))
		}
	}
	return hex.EncodeToString(h.Sum(nil)), settled
}
