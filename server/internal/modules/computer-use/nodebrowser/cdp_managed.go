package nodebrowser

// Opt-in Persona-managed Linux loopback Chromium CDP (RFC #51834 PR 3). With PERSONA_BROWSER_MANAGED=1 and no
// explicit PERSONA_BROWSER_CDP_URL / PERSONA_BROWSER_CDP_PORT, the node discovers a headless Chromium, starts it on an
// isolated 0700 profile with its traffic pinned to the authenticated loopback policy proxy, enforces a machine-wide
// tab ceiling, and shuts the browser down after an idle timeout. Explicit attach mode is unchanged.
//
// The managed mode is driven by browserOS (not runtime.GOOS) so tests can exercise the full lifecycle on macOS and
// Linux. When the opt-in is off no browser is discovered, probed, or started.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browserhost"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	managedProfileBase   = "managed-browser"
	managedProcessMarker = "persona-managed-browser.pid"
	managedOwnerLockDir  = "persona-managed-browser.owner"
	managedOwnerRecord   = "owner"
)

var managedProfileLockEntries = []string{"SingletonLock", "SingletonSocket", "SingletonCookie", "lockfile"}

var (
	// managedCDPIdle is how long a managed browser stays after its last call releases it.
	managedCDPIdle = 5 * time.Minute
	// managedTabsMax is the most session tabs (across all sessions) one managed browser keeps open.
	managedTabsMax = 4
	// managedFindBrowser discovers the browser binary; tests may swap it.
	managedFindBrowser = browserhost.FindBrowser
	// managedStartProcess spawns the prepared managed browser; tests may swap it.
	managedStartProcess = spawnManagedBrowser
	// managedStartBrowser starts one managed browser for a policy slot; tests replace it with a fake launcher.
	managedStartBrowser = startManagedCDPBrowser
	// managedAfterFunc schedules the managed idle shutdown timer; tests replace it with a deterministic clock.
	managedAfterFunc = func(d time.Duration, fn func()) managedTimer { return time.AfterFunc(d, fn) }
	// managedWatchExit waits for a running managed browser process to exit; tests replace it with a controlled event.
	managedWatchExit = func(s *managedSlot, b *managedBrowser) {
		go func() {
			<-b.exited
			s.onExit(b)
		}()
	}
)

// managedTimer is the idle shutdown timer used by managedSlot; *time.Timer and test clocks satisfy it.
type managedTimer interface {
	Stop() bool
}

// errManagedBrowserClosed is returned by acquireManagedCDP after CloseManagedCDPBrowsers or when Close raced an
// in-flight launch.
var errManagedBrowserClosed = errors.New("managed Linux Chromium CDP is shut down")

// managedSlot is the shared state of one private-network policy's managed browser.
type managedSlot struct {
	allowPrivate bool
	mu           sync.Mutex
	b            *managedBrowser
	refs         int
	starting     chan struct{}
	startCancel  context.CancelFunc
	idle         managedTimer
	idleSeq      uint64
	gen          uint64
	closed       bool
}

var managedSlots = map[bool]*managedSlot{
	false: {allowPrivate: false},
	true:  {allowPrivate: true},
}

func managedSlotFor(allowPrivate bool) *managedSlot {
	if allowPrivate {
		return managedSlots[true]
	}
	return managedSlots[false]
}

// managedBrowser is one running managed Chromium process and its policy proxy.
type managedBrowser struct {
	allowPrivate bool
	profile      browserhost.Profile
	proxy        *browserhost.Proxy
	cfg          cdpConfig
	ownerLock    *managedProfileOwnerLock
	stopProc     func()
	proxyClose   func()
	exited       chan struct{}
	stopOnce     sync.Once
	tabMu        sync.Mutex
	stderr       *osproc.TailBuffer
}

func (b *managedBrowser) alive() bool {
	if b == nil || b.exited == nil {
		return false
	}
	select {
	case <-b.exited:
		return false
	default:
		return true
	}
}

func (b *managedBrowser) stop() {
	if b == nil {
		return
	}
	b.stopOnce.Do(func() {
		if b.stopProc != nil {
			b.stopProc()
		}
		if b.ownerLock != nil {
			b.ownerLock.release()
		}
		if b.proxyClose != nil {
			b.proxyClose()
		} else if b.proxy != nil {
			b.proxy.Close()
		}
		invalidateCDPCache()
	})
}

// managedLease is one active reference to a managed browser; Release must be called once.
type managedLease struct {
	b    *managedBrowser
	slot *managedSlot
	once sync.Once
}

func (l *managedLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.slot != nil {
			l.slot.release(l.b)
		}
	})
}

func (s *managedSlot) stopIdleLocked() {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.idleSeq++
}

func (s *managedSlot) release(b *managedBrowser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.b != b {
		return
	}
	if s.refs > 0 {
		s.refs--
	}
	if s.refs > 0 {
		return
	}
	s.stopIdleLocked()
	seq := s.idleSeq
	gen := s.gen
	s.idle = managedAfterFunc(managedCDPIdle, func() { s.onIdle(b, gen, seq) })
}

// onIdle stops the instance an idle timer belongs to. A stale callback from an earlier generation, an already
// stopped timer or an instance released after reuse must never stop the current browser.
func (s *managedSlot) onIdle(b *managedBrowser, gen, seq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.gen != gen || s.idleSeq != seq || s.b != b || s.refs != 0 {
		return
	}
	s.b = nil
	s.gen++
	s.idle = nil
	s.idleSeq++
	// Stop while holding the slot lock so a concurrent acquire cannot start a replacement on the same profile
	// before the old Chromium has released its SingleInstanceLock.
	b.stop()
}

// onExit reaps an instance whose process exited unexpectedly, closing its probe state and policy proxy without
// waiting for the idle timer.
func (s *managedSlot) onExit(b *managedBrowser) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.b != b {
		return
	}
	s.b = nil
	s.refs = 0
	s.gen++
	s.stopIdleLocked()
	b.stop()
}

// acquireManagedCDP returns a lease on the policy's running managed browser, starting it when needed. Concurrent
// callers share one browser process; the idle timer starts only after the last lease is released. Once
// CloseManagedCDPBrowsers has marked the slot closed, acquire fails without starting a browser.
func acquireManagedCDP(ctx context.Context, allowPrivate bool) (*managedLease, error) {
	slot := managedSlotFor(allowPrivate)
	for {
		slot.mu.Lock()
		if slot.closed {
			slot.mu.Unlock()
			return nil, errManagedBrowserClosed
		}
		if b := slot.b; b != nil && b.alive() {
			slot.refs++
			slot.stopIdleLocked()
			slot.mu.Unlock()
			return &managedLease{b: b, slot: slot}, nil
		}
		if wait := slot.starting; wait != nil {
			slot.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		stale := slot.b
		slot.b = nil
		slot.refs = 0
		if stale != nil {
			slot.gen++
		}
		slot.stopIdleLocked()
		done := make(chan struct{})
		startCtx, cancel := context.WithCancel(ctx)
		slot.starting = done
		slot.startCancel = cancel
		startGen := slot.gen
		slot.mu.Unlock()
		if stale != nil {
			stale.stop()
		}
		b, err := managedStartBrowser(startCtx, allowPrivate)
		cancel()
		var discard *managedBrowser
		slot.mu.Lock()
		if err == nil {
			if slot.closed || slot.gen != startGen {
				discard = b
				err = errManagedBrowserClosed
			} else {
				slot.b = b
				slot.refs = 1
				slot.gen++
			}
		}
		if discard != nil {
			// Stop the late process group and close its proxy while still holding the slot lock so Close waits
			// for the cleanup before it returns.
			discard.stop()
		}
		if slot.starting == done {
			slot.starting = nil
			slot.startCancel = nil
		}
		slot.mu.Unlock()
		if err == nil {
			managedWatchExit(slot, b)
		}
		close(done)
		if err != nil {
			return nil, err
		}
		return &managedLease{b: b, slot: slot}, nil
	}
}

// beginClose marks one slot closed and stops its running browser. It returns the in-flight launch's cancel and wait
// channel so CloseManagedCDPBrowsers can mark every slot closed before cancelling and waiting for launch cleanup.
func (s *managedSlot) beginClose() (context.CancelFunc, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.gen++
	s.stopIdleLocked()
	b := s.b
	s.b = nil
	s.refs = 0
	if b != nil {
		b.stop()
	}
	return s.startCancel, s.starting
}

// CloseManagedCDPBrowsers stops every managed Linux Chromium process and loopback policy proxy synchronously and
// idempotently. It cancels in-flight launches and waits for their cleanup, so no process group or listener survives
// its return. The node composition root registers it as the browser shutdown hook.
func CloseManagedCDPBrowsers() {
	var cancels []context.CancelFunc
	var waits []<-chan struct{}
	for _, s := range []*managedSlot{managedSlots[false], managedSlots[true]} {
		cancel, wait := s.beginClose()
		if cancel != nil {
			cancels = append(cancels, cancel)
		}
		if wait != nil {
			waits = append(waits, wait)
		}
	}
	for _, cancel := range cancels {
		cancel()
	}
	for _, wait := range waits {
		<-wait
	}
}

// managedLaunch is the prepared input for starting one managed browser process.
type managedLaunch struct {
	bin          browserhost.BrowserBin
	profile      browserhost.Profile
	proxy        *browserhost.Proxy
	args         []string
	allowPrivate bool
}

func startManagedCDPBrowser(ctx context.Context, allowPrivate bool) (*managedBrowser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	profile, err := browserhost.EnsureProfile(managedProfileBase, allowPrivate, nil)
	if err != nil {
		return nil, fmt.Errorf("the managed browser's profile folder: %w", err)
	}
	proxy, err := browserhost.StartProxy(allowPrivate)
	if err != nil {
		return nil, fmt.Errorf("could not start the managed browser's network filter: %w", err)
	}
	if err := ctx.Err(); err != nil {
		proxy.Close()
		return nil, err
	}
	bin, err := managedFindBrowser()
	if err != nil {
		proxy.Close()
		return nil, fmt.Errorf("managed Linux Chromium CDP could not find a browser: %w", err)
	}
	args := managedBrowserArgs(profile.Dir(), proxy.Addr())
	b, err := managedStartProcess(ctx, managedLaunch{
		bin:          bin,
		profile:      profile,
		proxy:        proxy,
		args:         args,
		allowPrivate: allowPrivate,
	})
	if err != nil {
		proxy.Close()
		return nil, err
	}
	b.allowPrivate = allowPrivate
	b.profile = profile
	b.proxy = proxy
	return b, nil
}

// managedBrowserArgs are the Chromium switches for the managed loopback CDP browser: headless, loopback-only
// debugging on an ephemeral port, its isolated policy profile, no first-run/sync/extensions, and the loopback
// policy proxy for every connection (including loopback and WebRTC/QUIC). The proxy credential never appears here.
func managedBrowserArgs(profile, proxyAddr string) []string {
	args := []string{
		"--headless=new",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
		"--window-size=1280,800",
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update",
		"--disable-default-apps", "--disable-sync", "--disable-extensions", "--metrics-recording-only", "--mute-audio",
		"--password-store=basic", "--use-mock-keychain", "--force-color-profile=srgb",
		"--force-device-scale-factor=2",
		"--disable-features=Translate,MediaRouter,OptimizationHints,DialMediaRouteProvider",
		"--disable-background-timer-throttling", "--disable-renderer-backgrounding", "--disable-backgrounding-occluded-windows",
	}
	if browserOS == "linux" && os.Geteuid() == 0 { // Chrome's sandbox refuses root (a container)
		args = append(args, "--no-sandbox")
	}
	args = append(args, browserhost.ProxyFlags(proxyAddr)...)
	return append(args, "about:blank")
}

// managedProcessError is a managed Chromium that failed to start, with the browser's own words.
type managedProcessError struct {
	err    error
	stderr string
}

func (e *managedProcessError) Error() string {
	if e.stderr == "" {
		return e.err.Error()
	}
	return e.err.Error() + ": " + osproc.LastLines(e.stderr, 4)
}

func (e *managedProcessError) Unwrap() error { return e.err }

func noUsableManagedSandbox(err error) bool {
	var pe *managedProcessError
	return errors.As(err, &pe) && strings.Contains(pe.stderr, "No usable sandbox")
}

// spawnManagedBrowser launches Chromium, retrying once with --no-sandbox when Linux refuses its sandbox, and waits
// for its loopback /json/version endpoint to answer.
func spawnManagedBrowser(ctx context.Context, launch managedLaunch) (*managedBrowser, error) {
	args := launch.args
	for attempt := 0; attempt < 2; attempt++ {
		b, err := startManagedProcessOnce(ctx, launch.bin, args, launch.profile.Dir())
		if err == nil {
			return b, nil
		}
		if attempt == 0 && noUsableManagedSandbox(err) && !slices.Contains(args, "--no-sandbox") {
			args = append([]string{"--no-sandbox"}, args...)
			continue
		}
		return nil, err
	}
	return nil, errors.New("managed Chromium did not start")
}

// managedProcessIdentityLive reports whether pid is still the exact process instance. A known start identity is
// required; without one the process is never treated as safe to stop or wait on.
func managedProcessIdentityLive(pid int, id osproc.ProcIdentity) bool {
	canonical := id.Canonical()
	if pid <= 1 || canonical.Start == "" {
		return false
	}
	return canonical.StillIs(pid) && osproc.AliveMine(pid)
}

type managedProcessMarkerRecord struct {
	ownerPID   int
	ownerID    osproc.ProcIdentity
	ownerKnown bool
	browserPID int
	browserID  osproc.ProcIdentity
}

// managedProfileOwnerLock serializes managed profile ownership across node processes for the browser's lifetime. The
// lock directory records the owning node's pid and exact process-start identity, so a later node recovers only after
// that owner is gone instead of stopping a live node's browser.
type managedProfileOwnerLock struct {
	dir  string
	pid  int
	id   osproc.ProcIdentity
	once sync.Once
}

func writeManagedOwnerRecord(dir string, pid int, id osproc.ProcIdentity) error {
	canonical := id.Canonical()
	if pid <= 1 || canonical.Start == "" {
		return fmt.Errorf("managed profile owner process %d has no verified start identity", pid)
	}
	path := filepath.Join(dir, managedOwnerRecord)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%d %s\n", pid, canonical.Start)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readManagedOwnerRecord(dir string) (int, osproc.ProcIdentity, error) {
	data, err := os.ReadFile(filepath.Join(dir, managedOwnerRecord))
	if err != nil {
		return 0, osproc.ProcIdentity{}, err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return 0, osproc.ProcIdentity{}, fmt.Errorf("invalid managed profile owner record")
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 1 {
		return 0, osproc.ProcIdentity{}, fmt.Errorf("invalid managed profile owner pid %q", fields[0])
	}
	id := osproc.ProcIdentity{Start: fields[1]}.Canonical()
	if id.Start == "" {
		return 0, osproc.ProcIdentity{}, fmt.Errorf("invalid managed profile owner start identity")
	}
	return pid, id, nil
}

func acquireManagedProfileOwnerLock(profileDir string) (*managedProfileOwnerLock, error) {
	selfPID := os.Getpid()
	selfID := osproc.Identify(selfPID).Canonical()
	if selfID.Start == "" {
		return nil, fmt.Errorf("cannot verify the current node process %d start identity", selfPID)
	}
	dir := filepath.Join(profileDir, managedOwnerLockDir)
	for attempt := 0; attempt < 20; attempt++ {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			lock := &managedProfileOwnerLock{dir: dir, pid: selfPID, id: selfID}
			if err := writeManagedOwnerRecord(dir, selfPID, selfID); err != nil {
				_ = os.RemoveAll(dir)
				return nil, fmt.Errorf("record managed profile owner: %w", err)
			}
			return lock, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("claim managed profile ownership: %w", err)
		}
		ownerPID, ownerID, err := readManagedOwnerRecord(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			return nil, fmt.Errorf("managed browser profile %s ownership lock: %w; refusing to stop or replace it", profileDir, err)
		}
		if ownerID.StillIs(ownerPID) {
			return nil, fmt.Errorf("managed browser profile %s is owned by live node process %d; refusing to stop or replace it", profileDir, ownerPID)
		}
		stale := fmt.Sprintf("%s.stale.%d.%d", dir, selfPID, time.Now().UnixNano())
		if err := os.Rename(dir, stale); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("recover stale managed browser profile ownership: %w", err)
		}
		_ = os.RemoveAll(stale)
	}
	return nil, fmt.Errorf("managed browser profile %s ownership is busy; refusing to stop or replace it", profileDir)
}

func (l *managedProfileOwnerLock) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		pid, id, err := readManagedOwnerRecord(l.dir)
		if err != nil || pid != l.pid || !id.Matches(l.id) {
			return
		}
		_ = os.RemoveAll(l.dir)
	})
}

func writeManagedProcessMarker(profileDir string, pid, ownerPID int, ownerID osproc.ProcIdentity) error {
	start := osproc.Identify(pid).Canonical().Start
	if start == "" {
		return fmt.Errorf("managed browser process %d has no verifiable start identity", pid)
	}
	ownerCanonical := ownerID.Canonical()
	if ownerPID <= 1 || ownerCanonical.Start == "" {
		return fmt.Errorf("managed browser owner process %d has no verified start identity", ownerPID)
	}
	path := filepath.Join(profileDir, managedProcessMarker)
	tmp := path + ".tmp"
	line := fmt.Sprintf("%d %s %d %s\n", ownerPID, ownerCanonical.Start, pid, start)
	if err := os.WriteFile(tmp, []byte(line), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readManagedProcessMarker(profileDir string) (managedProcessMarkerRecord, bool, error) {
	path := filepath.Join(profileDir, managedProcessMarker)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return managedProcessMarkerRecord{}, false, nil
	}
	if err != nil {
		return managedProcessMarkerRecord{}, true, err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 2 {
		// Legacy marker without an owner lifetime: only a dead browser instance may be cleared.
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 1 {
			return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser process marker pid %q", fields[0])
		}
		id := osproc.ProcIdentity{}
		if fields[1] != "-" {
			id = osproc.ProcIdentity{Start: fields[1]}.Canonical()
		}
		return managedProcessMarkerRecord{ownerKnown: false, browserPID: pid, browserID: id}, true, nil
	}
	if len(fields) != 4 {
		return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser process marker")
	}
	ownerPID, err := strconv.Atoi(fields[0])
	if err != nil || ownerPID <= 1 {
		return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser owner pid %q", fields[0])
	}
	ownerID := osproc.ProcIdentity{Start: fields[1]}.Canonical()
	if ownerID.Start == "" {
		return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser owner start identity")
	}
	pid, err := strconv.Atoi(fields[2])
	if err != nil || pid <= 1 {
		return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser process marker pid %q", fields[2])
	}
	if fields[3] == "-" {
		return managedProcessMarkerRecord{ownerPID: ownerPID, ownerID: ownerID, ownerKnown: true, browserPID: pid}, true, nil
	}
	id := osproc.ProcIdentity{Start: fields[3]}.Canonical()
	if id.Start == "" {
		return managedProcessMarkerRecord{}, true, fmt.Errorf("invalid managed browser process start identity")
	}
	return managedProcessMarkerRecord{ownerPID: ownerPID, ownerID: ownerID, ownerKnown: true, browserPID: pid, browserID: id}, true, nil
}

func removeManagedProcessMarker(profileDir string) {
	_ = os.Remove(filepath.Join(profileDir, managedProcessMarker))
	_ = os.Remove(filepath.Join(profileDir, managedProcessMarker+".tmp"))
}

func managedChromiumLockPID(profileDir string) (int, bool) {
	target, err := os.Readlink(filepath.Join(profileDir, "SingletonLock"))
	if err != nil {
		return 0, false
	}
	i := strings.LastIndexByte(target, '-')
	if i <= 0 || i == len(target)-1 {
		return 0, false
	}
	host := target[:i]
	local, err := os.Hostname()
	if err != nil || local == "" || host != local {
		return 0, false
	}
	pid, err := strconv.Atoi(target[i+1:])
	if err != nil || pid <= 1 {
		return 0, false
	}
	return pid, true
}

// managedReadProcessCmdline reads a process command line as separate arguments. Tests replace the seam on platforms
// without /proc; production Linux reads the exact NUL-separated /proc/<pid>/cmdline entries.
var managedProcessCmdline = func(pid int) ([]string, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("process command line is unavailable on %s", runtime.GOOS)
	}
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSuffix(string(data), "\x00")
	if trimmed == "" {
		return nil, errors.New("empty process command line")
	}
	args := strings.Split(trimmed, "\x00")
	if args[0] == "" {
		return nil, errors.New("empty process command line")
	}
	return args, nil
}

// managedCmdlineOwnsProfile reports whether the last --user-data-dir switch in args names exactly profileDir. Both
// Chromium's "--user-data-dir=<dir>" and "--user-data-dir", "<dir>" forms are accepted.
func managedCmdlineOwnsProfile(args []string, profileDir string) bool {
	want := filepath.Clean(profileDir)
	value := ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--user-data-dir":
			if i+1 >= len(args) {
				return false
			}
			value = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--user-data-dir="):
			value = strings.TrimPrefix(args[i], "--user-data-dir=")
		}
	}
	return value != "" && filepath.Clean(value) == want
}

func managedProcessOwnsProfile(pid int, profileDir string) error {
	args, err := managedProcessCmdline(pid)
	if err != nil {
		return fmt.Errorf("read process command line: %w", err)
	}
	if !managedCmdlineOwnsProfile(args, profileDir) {
		return fmt.Errorf("process command line does not own profile %s", filepath.Clean(profileDir))
	}
	return nil
}

// managedProcessPGID reads a process group id. Tests replace the seam to exercise group guards on every platform.
var managedProcessPGID = func(pid int) (int, bool) {
	if pid <= 1 || runtime.GOOS == "windows" {
		return 0, false
	}
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err == nil {
			if pgid, ok := managedProcStatPGID(string(data)); ok {
				return pgid, true
			}
		}
	}
	out, err := exec.Command("ps", "-o", "pgid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, false
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pgid <= 1 {
		return 0, false
	}
	return pgid, true
}

func managedProcStatPGID(stat string) (int, bool) {
	closeParen := strings.LastIndexByte(stat, ')')
	if closeParen < 0 || closeParen+1 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(stat[closeParen+1:])
	// After the command name: state, ppid, pgrp.
	if len(fields) < 3 {
		return 0, false
	}
	pgid, err := strconv.Atoi(fields[2])
	if err != nil || pgid <= 1 {
		return 0, false
	}
	return pgid, true
}

func managedProfileLockLive(profileDir string) (bool, error) {
	path := filepath.Join(profileDir, "SingletonLock")
	target, err := os.Readlink(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return false, nil
		}
		return true, nil
	}
	i := strings.LastIndexByte(target, '-')
	if i <= 0 || i == len(target)-1 {
		return true, nil
	}
	host := target[:i]
	pid, err := strconv.Atoi(target[i+1:])
	if err != nil || pid <= 1 {
		return true, nil
	}
	local, err := os.Hostname()
	if err != nil || local == "" || host != local {
		return true, nil
	}
	return osproc.Alive(pid), nil
}

func waitManagedProcessExit(pid int, id osproc.ProcIdentity, within time.Duration) bool {
	if !managedProcessIdentityLive(pid, id) {
		return true
	}
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			return !managedProcessIdentityLive(pid, id)
		case <-tick.C:
			if !managedProcessIdentityLive(pid, id) {
				return true
			}
		}
	}
}

// validateManagedSignalTarget refuses to signal the node itself, its process group, or any process whose exact start
// identity cannot be verified. Every check runs before a signal is sent.
func validateManagedSignalTarget(pid int, id osproc.ProcIdentity) error {
	if pid <= 1 {
		return fmt.Errorf("invalid managed browser process id %d", pid)
	}
	selfPID := os.Getpid()
	if pid == selfPID {
		return fmt.Errorf("refusing to signal the node's own process %d", pid)
	}
	selfPGID, ok := managedProcessPGID(selfPID)
	if !ok || selfPGID <= 1 {
		return fmt.Errorf("cannot determine the node's own process group; refusing to signal process %d", pid)
	}
	if pid == selfPGID {
		return fmt.Errorf("refusing to signal pid %d which is the node's own process group", pid)
	}
	targetPGID, ok := managedProcessPGID(pid)
	if !ok || targetPGID <= 1 {
		return fmt.Errorf("cannot determine process group of %d; refusing to signal it", pid)
	}
	if targetPGID == selfPGID {
		return fmt.Errorf("refusing to signal process %d in the node's own process group %d", pid, selfPGID)
	}
	canonical := id.Canonical()
	if canonical.Start == "" {
		return fmt.Errorf("cannot verify managed browser process %d: process start identity unavailable; refusing to signal it", pid)
	}
	if !canonical.StillIs(pid) {
		return fmt.Errorf("cannot verify managed browser process %d: process start identity does not match; refusing to signal it", pid)
	}
	if !osproc.AliveMine(pid) {
		return fmt.Errorf("cannot verify managed browser process %d belongs to this user; refusing to signal it", pid)
	}
	return nil
}

func stopManagedOrphanProcessGroup(pid int, id osproc.ProcIdentity) error {
	if err := validateManagedSignalTarget(pid, id); err != nil {
		return err
	}
	if !managedProcessIdentityLive(pid, id) {
		return nil
	}
	_ = osproc.StopGroup(pid, false)
	if waitManagedProcessExit(pid, id, 2*time.Second) {
		return nil
	}
	if !managedProcessIdentityLive(pid, id) {
		return nil
	}
	if err := validateManagedSignalTarget(pid, id); err != nil {
		return err
	}
	_ = osproc.StopGroup(pid, true)
	if waitManagedProcessExit(pid, id, 2*time.Second) {
		return nil
	}
	if !managedProcessIdentityLive(pid, id) {
		return nil
	}
	return fmt.Errorf("could not stop orphaned managed browser process %d", pid)
}

// recoverManagedProfile stops a managed Chromium left running on this profile by an abnormal node exit, and only then
// clears the stale port and singleton lock files before a new browser starts. The caller holds profile ownership for
// its node process lifetime. A recorded live owning node is never disturbed; a recorded dead owner is stopped only
// with a verified process-start identity and exact proof that its command line uses this profile directory. Any
// unprovable live owner fails closed and leaves the profile files untouched.
func recoverManagedProfile(ctx context.Context, profileDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stoppedPID := 0
	markerPresent := false
	rec, present, err := readManagedProcessMarker(profileDir)
	if err != nil {
		return fmt.Errorf("managed browser profile %s process marker: %w", profileDir, err)
	}
	if present {
		markerPresent = true
		if rec.ownerKnown && rec.ownerID.StillIs(rec.ownerPID) {
			return fmt.Errorf("managed browser profile %s is owned by live node process %d; refusing to stop or replace it", profileDir, rec.ownerPID)
		}
		canonical := rec.browserID.Canonical()
		if canonical.Start == "" {
			return fmt.Errorf("managed browser profile %s process marker pid %d has no verified process start identity; refusing to stop or replace it", profileDir, rec.browserPID)
		}
		if !rec.ownerKnown && canonical.StillIs(rec.browserPID) {
			return fmt.Errorf("managed browser profile %s legacy process marker pid %d has no owner lifetime; refusing to stop or replace it", profileDir, rec.browserPID)
		}
		if canonical.StillIs(rec.browserPID) {
			if err := validateManagedSignalTarget(rec.browserPID, canonical); err != nil {
				return err
			}
			if err := managedProcessOwnsProfile(rec.browserPID, profileDir); err != nil {
				return fmt.Errorf("managed browser profile %s process marker pid %d: %w; refusing to stop or replace it", profileDir, rec.browserPID, err)
			}
			if err := stopManagedOrphanProcessGroup(rec.browserPID, canonical); err != nil {
				return err
			}
			stoppedPID = rec.browserPID
		}
	}
	lockPID, lockKnown := managedChromiumLockPID(profileDir)
	if lockKnown && lockPID != stoppedPID && osproc.Alive(lockPID) {
		canonical := osproc.Identify(lockPID).Canonical()
		if canonical.Start == "" || !canonical.StillIs(lockPID) {
			return fmt.Errorf("managed browser profile %s singleton lock pid %d has no verified process start identity; refusing to stop or replace it", profileDir, lockPID)
		}
		if err := managedProcessOwnsProfile(lockPID, profileDir); err != nil {
			return fmt.Errorf("managed browser profile %s singleton lock pid %d: %w; refusing to stop or replace it", profileDir, lockPID, err)
		}
		if err := stopManagedOrphanProcessGroup(lockPID, canonical); err != nil {
			return fmt.Errorf("managed browser profile %s is held by live Chromium process %d: %w", profileDir, lockPID, err)
		}
		stoppedPID = lockPID
	}
	live, err := managedProfileLockLive(profileDir)
	if err != nil {
		return err
	}
	if live && lockKnown && lockPID == stoppedPID {
		live = false // the process that held this lock was just stopped
	}
	if live {
		return fmt.Errorf("managed browser profile %s is still locked by a live Chromium process", profileDir)
	}
	if markerPresent {
		removeManagedProcessMarker(profileDir)
	}
	for _, name := range append([]string{"DevToolsActivePort"}, managedProfileLockEntries...) {
		if err := os.Remove(filepath.Join(profileDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear stale managed browser profile file %s: %w", name, err)
		}
	}
	return nil
}

func managedProcessExited(exited <-chan struct{}) bool {
	select {
	case <-exited:
		return true
	default:
		return false
	}
}

func stopManagedChildProcess(pid int, procID osproc.ProcIdentity, exited <-chan struct{}, afterExit func()) {
	if !managedProcessExited(exited) {
		if validateManagedSignalTarget(pid, procID) == nil {
			_ = osproc.StopGroup(pid, false)
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}
	if !managedProcessExited(exited) {
		if validateManagedSignalTarget(pid, procID) == nil {
			_ = osproc.StopGroup(pid, true)
		}
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}
	// Only sweep while the exact child identity is still verified and its exit has not been observed. After Wait
	// reaps the leader, the PID and process-group ID may be reused, so never signal them again.
	if !managedProcessExited(exited) && validateManagedSignalTarget(pid, procID) == nil {
		_ = osproc.SweepGroup(pid, 2*time.Second)
	}
	if managedProcessExited(exited) && afterExit != nil {
		afterExit()
	}
}

func startManagedProcessOnce(ctx context.Context, bin browserhost.BrowserBin, args []string, profileDir string) (*managedBrowser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ownerLock, err := acquireManagedProfileOwnerLock(profileDir)
	if err != nil {
		return nil, &managedProcessError{err: fmt.Errorf("recover managed browser profile: %w", err)}
	}
	ownerHeld := true
	defer func() {
		if ownerHeld {
			ownerLock.release()
		}
	}()
	if err := recoverManagedProfile(ctx, profileDir); err != nil {
		return nil, fmt.Errorf("recover managed browser profile: %w", err)
	}
	portFile := filepath.Join(profileDir, "DevToolsActivePort")
	b := &managedBrowser{exited: make(chan struct{}), stderr: &osproc.TailBuffer{}, ownerLock: ownerLock}
	cmd := exec.Command(bin.Path(), args...)
	cmd.Stdout = b.stderr
	cmd.Stderr = b.stderr
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		return nil, &managedProcessError{err: fmt.Errorf("could not start %s: %w", bin.Name(), err)}
	}
	go func() {
		_ = cmd.Wait()
		close(b.exited)
	}()
	pid := cmd.Process.Pid
	procID := osproc.Identify(pid).Canonical()
	if err := writeManagedProcessMarker(profileDir, pid, ownerLock.pid, ownerLock.id); err != nil {
		if !managedProcessExited(b.exited) && validateManagedSignalTarget(pid, procID) == nil {
			_ = osproc.StopGroup(pid, true)
		}
		select {
		case <-b.exited:
		case <-time.After(2 * time.Second):
		}
		removeManagedProcessMarker(profileDir)
		return nil, &managedProcessError{err: fmt.Errorf("record %s managed browser process: %w", bin.Name(), err)}
	}
	var stopOnce sync.Once
	stopProc := func() {
		stopOnce.Do(func() {
			stopManagedChildProcess(pid, procID, b.exited, func() { removeManagedProcessMarker(profileDir) })
		})
	}
	b.stopProc = stopProc

	port, err := waitDevToolsActivePort(ctx, portFile, b.exited, b.stderr)
	if err == nil {
		cfg := cdpConfig{
			BaseURL: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
			Host:    "127.0.0.1",
			Port:    port,
		}
		if waitErr := waitManagedEndpoint(ctx, cfg, b.exited); waitErr == nil {
			b.cfg = cfg
			ownerHeld = false
			return b, nil
		} else {
			err = waitErr
		}
	}
	stopProc()
	return nil, &managedProcessError{err: fmt.Errorf("%s did not start managed loopback CDP: %w", bin.Name(), err), stderr: b.stderr.String()}
}

func waitDevToolsActivePort(ctx context.Context, path string, exited <-chan struct{}, stderr *osproc.TailBuffer) (int, error) {
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if data, err := os.ReadFile(path); err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) > 0 {
				if port, err := strconv.Atoi(strings.TrimSpace(lines[0])); err == nil && port >= 1 && port <= 65535 {
					return port, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-deadline.C:
			return 0, errors.New("timed out waiting for DevToolsActivePort")
		case <-exited:
			return 0, fmt.Errorf("browser exited before its debugging port was ready: %s", osproc.LastLines(stderr.String(), 2))
		case <-tick.C:
		}
	}
}

func waitManagedEndpoint(ctx context.Context, cfg cdpConfig, exited <-chan struct{}) error {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		if _, err := discoverCDP(ctx, cfg); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for loopback CDP: %w", lastErr)
		case <-exited:
			return errors.New("browser exited before loopback CDP answered")
		case <-tick.C:
		}
	}
}

// managedCDPStatus answers browser.status for managed Linux Chromium CDP. It discovers and starts the policy
// browser on demand and probes its loopback /json/version endpoint.
func managedCDPStatus(ctx context.Context) proto.Browser {
	lease, err := acquireManagedCDP(ctx, false)
	if err != nil {
		return proto.Browser{
			Backend:   cdpBackendName,
			Installed: true,
			SetUp:     true,
			Analytics: "off",
			Ready:     false,
			Note:      "Managed Linux Chromium CDP is unavailable: " + err.Error(),
		}
	}
	defer lease.Release()
	ok, info, note := probeCDP(ctx, lease.b.cfg)
	return proto.Browser{
		Backend:   cdpBackendName,
		Installed: true,
		SetUp:     true,
		Analytics: "off",
		Ready:     ok,
		Version:   info.Browser,
		Note:      note,
	}
}

// withTabSlot serializes persistent session-tab creation for this managed browser and refuses a new tab once the
// machine-wide ceiling is reached. Ephemeral runner and cookie tabs are not session tabs and do not take a slot.
func (b *managedBrowser) withTabSlot(ctx context.Context, client *cdpClient, fn func() error) error {
	b.tabMu.Lock()
	defer b.tabMu.Unlock()
	ids := cdpSessions.mappedTargetIDs()
	if len(ids) > 0 {
		var resp struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
			} `json:"targetInfos"`
		}
		if err := client.call(ctx, "", "Target.getTargets", map[string]any{}, &resp); err != nil {
			return fmt.Errorf("check managed browser tab ceiling: %w", err)
		}
		live := make(map[string]struct{}, len(resp.TargetInfos))
		for _, info := range resp.TargetInfos {
			if info.TargetID != "" {
				live[info.TargetID] = struct{}{}
			}
		}
		open := 0
		for id := range ids {
			if _, ok := live[id]; ok {
				open++
			}
		}
		if open >= managedTabsMax {
			return fmt.Errorf("managed Linux Chromium reached its tab ceiling of %d open tabs", managedTabsMax)
		}
	}
	return fn()
}
