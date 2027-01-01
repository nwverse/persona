package local

// The Persona-managed remote URL browser (docs/web/preview.md "Remote URL browser", cross-machine link routing
// PR2). It is a browser instance and profile of its own, separate from the dev-server preview browser: its profile
// lives under localpath.PrivateStateDir("remote-browser"), durable per-user state kept out of cache cleanup, in one
// policy subfolder per private-network policy (strict and private-allowed, each 0700, symlinks and other users'
// folders refused, never the user's own browser profile). A profile left in the legacy
// localpath.PrivateCacheDir("remote-browser") location is migrated once, atomically, on first open
// (remote_browser_migrate.go). Downloads are denied, it has its own idle timeout and tab ceiling, and every request
// goes through the authenticated loopback policy proxy (remote_proxy.go).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
)

// remoteIdle: how long the remote browser stays after its last tab closed.
var remoteIdle = 5 * time.Minute

// remoteTabsMax: remote URL previews open at once on one computer for one private-network policy.
const remoteTabsMax = 4

// The remote browser's profile subfolder per private-network policy. Two separate profile directories keep the
// strict and private-allowed browser instances from fighting over Chromium's single-instance profile lock, and keep
// one policy's cookies, sign-ins and caches apart from the other's.
const (
	remoteProfileStrict         = "strict"
	remoteProfilePrivateAllowed = "private-allowed"
)

// remoteProfile is the remote browser's resolved profile folder for one private-network policy and whether that
// folder is ephemeral: a per-process temp folder created when no durable user state folder exists. API callers
// surface Ephemeral as `ephemeral_profile`.
type remoteProfile struct {
	Dir       string
	Ephemeral bool
}

// remoteProfileFor resolves the remote browser's profile folder for one private-network policy under the user's
// durable state folder. Both the parent (remote-browser) and the policy folder must be real directories owned by
// this user, private (0700), and not symlinks. It returns whether the folder is ephemeral (`ephemeral_profile`) so
// callers can surface that fallback instead of hiding it.
func remoteProfileFor(allowPrivate bool) (remoteProfile, error) {
	base, ephemeral, err := localpath.PrivateStateDirInfo("remote-browser")
	if err != nil {
		return remoteProfile{}, err
	}
	// PrivateStateDirInfo already checked base; re-check the parent chain and the policy folder by Lstat so a symlink
	// planted at either level cannot redirect the profile. The ephemeral fallback lives under the system temp folder,
	// whose parent may itself be a symlink (macOS /tmp -> /private/tmp), so only its own folders are checked there.
	if !ephemeral {
		if st, err := os.Lstat(filepath.Dir(base)); err != nil || !st.IsDir() {
			return remoteProfile{}, fmt.Errorf("%s is not a directory", filepath.Dir(base))
		}
	}
	if err := checkRemotePrivateDir(base); err != nil {
		return remoteProfile{}, err
	}
	sub := remoteProfileStrict
	if allowPrivate {
		sub = remoteProfilePrivateAllowed
	}
	dir := filepath.Join(base, sub)
	if !ephemeral {
		if err := migrateLegacyRemoteProfile(sub, base, dir); err != nil {
			return remoteProfile{}, err
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return remoteProfile{}, err
	}
	if err := checkRemotePrivateDir(dir); err != nil {
		return remoteProfile{}, err
	}
	return remoteProfile{Dir: dir, Ephemeral: ephemeral}, nil
}

// remoteProfileDir is the remote browser's own profile folder for one private-network policy.
var remoteProfileDir = func(allowPrivate bool) (string, error) {
	p, err := remoteProfileFor(allowPrivate)
	return p.Dir, err
}

// checkRemotePrivateDir refuses a path that is not a real directory owned by this user and readable only by them.
func checkRemotePrivateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if osproc.PosixFileMode && (st.Mode().Perm()&0o077 != 0 || !osproc.OwnedByMe(st)) {
		return fmt.Errorf("%s is not private to this user (mode %v)", dir, st.Mode().Perm())
	}
	return nil
}

// startRemoteBrowserFn launches the remote browser for a Host; tests swap it.
var startRemoteBrowserFn = startRemotePreviewBrowser

// startRemoteBrowserProcessFn launches the configured remote browser process; tests swap it to avoid starting a real
// browser.
var startRemoteBrowserProcessFn = startBrowserProcess

// remoteBrowserEphemeral records, for each running remote browser, whether its profile folder is ephemeral.
// previewBrowser is shared with the dev-server preview browser, so the profile metadata is attached to the running
// remote browser here and removed when it stops.
var remoteBrowserEphemeral sync.Map // *previewBrowser -> bool

// remoteBrowserEphemeralProfile reports whether b is a running remote browser with an ephemeral profile folder.
func remoteBrowserEphemeralProfile(b *previewBrowser) bool {
	if b == nil {
		return false
	}
	v, ok := remoteBrowserEphemeral.Load(b)
	return ok && v == true
}

// remoteBrowserArgs adds the per-instance policy proxy switches to the headless browser's arguments. All traffic
// (including loopback, which Chromium would otherwise bypass) goes through the loopback proxy, QUIC is off so UDP
// cannot bypass it, and the browser's own resolver maps hostnames to NOTFOUND so only the proxy resolves and checks
// the destination.
func remoteBrowserArgs(profile, proxyAddr string) []string {
	base := browserArgs(profile)
	if len(base) > 0 && base[len(base)-1] == "about:blank" {
		base = base[:len(base)-1]
	}
	out := append([]string{}, base...)
	out = append(out,
		"--proxy-server=http://"+proxyAddr,
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	)
	return append(out, "about:blank")
}

// prepareRemoteBrowser makes the policy's profile folder, loopback policy proxy and browser arguments. The proxy
// credential stays out of the arguments: --proxy-server names only the loopback address, and the tab answers the
// proxy's Basic challenge over CDP.
func prepareRemoteBrowser(allowPrivate bool) (remoteProfile, *remoteProxy, []string, error) {
	profile, err := remoteProfileFor(allowPrivate)
	if err != nil {
		return remoteProfile{}, nil, nil, fmt.Errorf("the remote browser's profile folder: %w", err)
	}
	proxy, err := startRemoteProxy(allowPrivate)
	if err != nil {
		return remoteProfile{}, nil, nil, fmt.Errorf("could not start the remote browser's network filter: %w", err)
	}
	return profile, proxy, remoteBrowserArgs(profile.Dir, proxy.addr()), nil
}

// startRemotePreviewBrowser starts a browser instance of its own with the policy proxy for allowPrivate.
func startRemotePreviewBrowser(ctx context.Context, allowPrivate bool) (*previewBrowser, error) {
	bin, err := findBrowser()
	if err != nil {
		return nil, err
	}
	profile, proxy, args, err := prepareRemoteBrowser(allowPrivate)
	if err != nil {
		return nil, err
	}
	b, err := startRemoteBrowserProcessFn(ctx, bin, args, proxy.close)
	if err != nil {
		return nil, err
	}
	// Downloads are already denied by startBrowserProcess for every preview browser instance.
	b.proxyAuth = proxy.auth
	if profile.Ephemeral {
		remoteBrowserEphemeral.Store(b, true)
		// The exit goroutine may already have called b.stop before this line (a browser that exits during startup);
		// addStopHook runs the cleanup now in that case and on stop otherwise, without overwriting b.stop.
		b.addStopHook(func() { remoteBrowserEphemeral.Delete(b) })
	}
	return b, nil
}
