package cursor

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Local owns the Cursor terminal driver's process-local state: disk history and its watchers, pane binding reports,
// approval-card occurrences, hook installation serialization, pre-compaction facts and assistant root recovery.
// The node keeps one value and passes the machine facts each operation needs; it never reaches into these stores.
type Local struct {
	historyOn atomic.Bool

	history HistoryStore
	panes   PaneStore
	ask     AskTracker

	watchMu sync.Mutex
	watches map[string]*localWatch

	hooksMu sync.Mutex

	preCompact PreCompactStore
	roots      AssistantRootStore
}

type localWatch struct {
	cancel context.CancelFunc
	stored bool
}

// LauncherCatalog is the managed-launcher inventory Cursor asks whether a Cursor launcher is configured.
type LauncherCatalog interface {
	CatalogEntries() []proto.ManagedLauncher
}

// HooksSettings is the node and launcher facts used to decide whether Cursor's hooks may be installed. StableBin is
// the node's same-build program resolver; it is the only function field in this struct.
type HooksSettings struct {
	home      string
	dir       string
	bin       string
	scoped    bool
	launchers LauncherCatalog
	stableBin func(bin, dir, home string) string
}

// NewHooksSettings assembles the node facts for hook installation. stableBin resolves the same-build node program;
// nil keeps bin unchanged.
func NewHooksSettings(home, dir, bin string, scoped bool, launchers LauncherCatalog, stableBin func(bin, dir, home string) string) HooksSettings {
	return HooksSettings{home: home, dir: dir, bin: bin, scoped: scoped, launchers: launchers, stableBin: stableBin}
}

func (s HooksSettings) hasCursorLauncher() bool {
	if s.launchers == nil {
		return false
	}
	for _, l := range s.launchers.CatalogEntries() {
		if l.AgentType() == cursorAgent {
			return true
		}
	}
	return false
}

func (s HooksSettings) enabled(history bool) bool {
	return history || s.hasCursorLauncher()
}

// HistoryEnabled reports whether the manager turned Cursor's disk history on.
func (c *Local) HistoryEnabled() bool { return c.historyOn.Load() }

// SetHistoryEnabled changes the disk-history switch and clears the parsed cache when it turns off. The caller owns
// session-list notification and the asynchronous hook installation that follows enabling it.
func (c *Local) SetHistoryEnabled(on bool) (changed bool) {
	if c.historyOn.Swap(on) == on {
		return false
	}
	if !on {
		c.history.Clear()
		c.watchMu.Lock()
		for id, w := range c.watches {
			if w.stored { // a pane's watch is the pane's, even when its session id is cursor-cli-<uuid>
				w.cancel()
				delete(c.watches, id)
			}
		}
		c.watchMu.Unlock()
	}
	return true
}

// EnsureHooks installs the hooks when Cursor is enabled and installed.
func (c *Local) ensureHooks(s HooksSettings, logf func(string, ...any)) {
	if !s.enabled(c.HistoryEnabled()) || !Installed(s.home) {
		return
	}
	c.EnsureHooksForLaunch(s, logf)
}

// EnsureHooksAsync installs the hooks off the caller's path when enabled, except in a scoped node or without the
// program paths an installed hook needs.
func (c *Local) EnsureHooksAsync(s HooksSettings, logf func(string, ...any)) (wait func()) {
	if s.scoped || s.dir == "" || s.bin == "" || !s.enabled(c.HistoryEnabled()) || !Installed(s.home) || HooksOptedOut(s.dir) {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.ensureHooks(s, logf)
	}()
	return func() { <-done }
}

// EnsureHooksForLaunch installs the hooks synchronously immediately before Cursor starts, even when history and a
// managed launcher are both off. The mutex serializes the check-and-edit across launches and background enables.
func (c *Local) EnsureHooksForLaunch(s HooksSettings, logf func(string, ...any)) {
	if s.scoped || s.dir == "" || s.bin == "" || HooksOptedOut(s.dir) {
		return
	}
	c.hooksMu.Lock()
	defer c.hooksMu.Unlock()
	if HooksOptedOut(s.dir) {
		return
	}
	path := HooksFile(s.home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	switch changed, err := EditHooks(path, HooksWanted(s.bin, s.dir, s.home, s.stableBin)); {
	case err != nil:
		if logf != nil {
			logf("cursor hooks (%s): %v", path, err)
		}
	case changed:
		if logf != nil {
			logf("cursor hooks installed in %s", path)
		}
	}
}

// NoteLaunch records a Persona-started launch so a stale transcript binding cannot attach to the new pane.
func (c *Local) NoteLaunch(pane, cwd string, at time.Time) { c.panes.NoteLaunch(pane, cwd, at) }

// LinkedPanes maps each listed Cursor conversation id to the live pane that runs it.
func (c *Local) LinkedPanes() map[string]bool { return c.panes.LinkedIDs() }

// SetLinkedPanes records the conversation-to-pane links found by a live-list rebuild.
func (c *Local) SetLinkedPanes(linked map[string]string) { c.panes.SetLinked(linked) }

// PreCompactStore exposes the existing bridge host's store without giving the node access to the other local state.
func (c *Local) PreCompactStore() *PreCompactStore { return &c.preCompact }

// AssistantRootStore exposes the existing bridge host's recovery store.
func (c *Local) AssistantRootStore() *AssistantRootStore { return &c.roots }

// SetRootsAuthorityReady marks the session records loaded and ready to authorize assistant root restoration.
func (c *Local) SetRootsAuthorityReady(ready bool) { c.roots.SetAuthorityReady(ready) }

// RestoreRoots restores persisted assistant worker bindings through the bridge host's authority checks.
func (c *Local) RestoreRoots(host AssistantRestoreHost) { c.roots.Restore(host) }

// CollectCallerRoots adds Cursor assistant workers whose MCP calls need their trusted cwd.
func (c *Local) CollectCallerRoots(enabled bool, fn func(pid int, sessionID, cwd, start string)) {
	c.roots.CollectCallerRoots(enabled, fn)
}
