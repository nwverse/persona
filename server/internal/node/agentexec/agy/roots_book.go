package agy

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// RootBook owns the extra Antigravity data directories learned beside the
// default root and throttles the scans that look for more. The node keeps only
// this value handle; all locking stays inside the owner, and no directory or
// process is read under its lock.
type RootBook struct {
	mu    sync.Mutex
	extra []string
	// scanned and scanning throttle and coalesce the scans of panes and runtime PIDs.
	scanned  map[string]time.Time
	scanning map[string]chan struct{}
}

// Extra returns a copy of the remembered roots.
func (b *RootBook) Extra() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.extra)
}

// known checks the remembered roots from start on for the first one holding
// conversation, outside the lock, and returns how many there are.
func (b *RootBook) known(conversation string, start int) (string, int) {
	b.mu.Lock()
	total := len(b.extra)
	var roots []string
	if total > start {
		roots = slices.Clone(b.extra[start:])
	}
	b.mu.Unlock()
	for _, root := range roots {
		if HasConversation(root, conversation) {
			return root, total
		}
	}
	return "", total
}

// addLocked remembers root once.
func (b *RootBook) addLocked(root string) {
	if !slices.Contains(b.extra, root) {
		b.extra = append(b.extra, root)
	}
}

// Remember records dir if it is a clean non-default root with a brain directory.
func (b *RootBook) Remember(def, dir string) {
	dir = CleanRootDir(dir)
	if dir == "" || dir == filepath.Clean(def) || !HasBrainDir(dir) {
		return
	}
	b.mu.Lock()
	b.addLocked(dir)
	b.mu.Unlock()
}

func (b *RootBook) recordScanLocked(key string, at time.Time, rescan time.Duration) {
	if b.scanned == nil {
		b.scanned = map[string]time.Time{}
	} else if len(b.scanned) >= 64 {
		maps.DeleteFunc(b.scanned, func(_ string, t time.Time) bool {
			elapsed := at.Sub(t)
			return elapsed < 0 || elapsed >= rescan
		})
		if len(b.scanned) >= 64 {
			var oldestKey string
			var oldestAt time.Time
			for k, t := range b.scanned {
				if oldestKey == "" || t.Before(oldestAt) || t.Equal(oldestAt) && k < oldestKey {
					oldestKey, oldestAt = k, t
				}
			}
			delete(b.scanned, oldestKey)
		}
	}
	b.scanned[key] = at
}

// ScanPID probes pid's process environment at most once per rescan interval and remembers any valid root.
func (b *RootBook) ScanPID(def string, pid int, now func() time.Time, rescan time.Duration, rootOfPID func(int) string) {
	if pid <= 0 {
		return
	}
	key := fmt.Sprintf("runtime-pid:%d", pid)
	at := now()
	b.mu.Lock()
	if last, seen := b.scanned[key]; seen {
		if elapsed := at.Sub(last); elapsed >= 0 && elapsed < rescan {
			b.mu.Unlock()
			return
		}
	}
	b.recordScanLocked(key, at, rescan)
	b.mu.Unlock()
	if root := CleanRootDir(rootOfPID(pid)); root != "" && root != filepath.Clean(def) && HasBrainDir(root) {
		b.mu.Lock()
		b.addLocked(root)
		b.mu.Unlock()
	}
}

// ScanPane coalesces concurrent scans for pane and throttles rescans to once per rescan duration.
func (b *RootBook) ScanPane(
	ctx context.Context,
	def, pane string,
	now func() time.Time,
	rescan time.Duration,
	readPane func(context.Context, string) []string,
) bool {
	if pane == "" || ctx.Err() != nil {
		return false
	}
	at := now()
	b.mu.Lock()
	if inFlight, ok := b.scanning[pane]; ok {
		b.mu.Unlock()
		select {
		case <-inFlight:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if last, ok := b.scanned[pane]; ok {
		if elapsed := at.Sub(last); elapsed >= 0 && elapsed < rescan {
			b.mu.Unlock()
			return false
		}
	}
	if b.scanning == nil {
		b.scanning = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	b.scanning[pane] = done
	known := slices.Clone(b.extra)
	b.mu.Unlock()

	var found []string
	completed := false
	defer func() {
		end := now()
		b.mu.Lock()
		for _, root := range found {
			b.addLocked(root)
		}
		if completed {
			b.recordScanLocked(pane, end, rescan)
		}
		delete(b.scanning, pane)
		b.mu.Unlock()
		close(done)
	}()

	def = filepath.Clean(def)
	for _, root := range readPane(ctx, pane) {
		root = CleanRootDir(root)
		if root == "" || root == def || slices.Contains(known, root) || slices.Contains(found, root) || !HasBrainDir(root) {
			continue
		}
		found = append(found, root)
	}
	completed = ctx.Err() == nil
	return len(found) > 0
}

// ResolveKnown resolves conversation from def or already-remembered extra roots without scanning.
func (b *RootBook) ResolveKnown(def, conversation string, validID func(string) bool) string {
	if (validID != nil && !validID(conversation)) || HasConversation(def, conversation) {
		return def
	}
	root, _ := b.known(conversation, 0)
	return cmp.Or(root, def)
}

// Resolve locates conversation's data root across def, remembered roots,
// candidate dirs, runtime PIDs, and live panes, falling back to def.
func (b *RootBook) Resolve(
	def, conversation string,
	validID func(string) bool,
	candidates func() []string,
	scanRuntimes func(),
	scanPanes func() bool,
) string {
	if (validID != nil && !validID(conversation)) || HasConversation(def, conversation) {
		return def
	}
	root, knownLen := b.known(conversation, 0)
	if root != "" {
		return root
	}
	if candidates != nil {
		for _, dir := range candidates() {
			if HasConversation(dir, conversation) {
				b.Remember(def, dir)
				return dir
			}
		}
	}
	if scanRuntimes != nil {
		scanRuntimes()
	}
	if scanPanes != nil {
		scanPanes()
	}
	if root, _ := b.known(conversation, knownLen); root != "" {
		return root
	}
	return def
}

// ScanReported scans only panes whose reported conversation is not yet
// found under def or any already-known extra root.
func (b *RootBook) ScanReported(
	ctx context.Context,
	def string,
	reported []ReportedPane,
	scanPane func(context.Context, string) bool,
) bool {
	if len(reported) == 0 || scanPane == nil {
		return false
	}
	b.mu.Lock()
	known := slices.Clone(b.extra)
	b.mu.Unlock()
	var panes []ReportedPane
	seenPane := make(map[string]bool, len(reported))
	for _, r := range reported {
		if seenPane[r.pane] || HasConversation(def, r.conversation) ||
			slices.ContainsFunc(known, func(root string) bool { return HasConversation(root, r.conversation) }) {
			continue
		}
		seenPane[r.pane] = true
		panes = append(panes, r)
	}
	if len(panes) == 0 {
		return false
	}
	scanned := false
	for _, p := range panes {
		if ctx.Err() != nil {
			break
		}
		if r, _ := b.known(p.conversation, len(known)); r != "" {
			continue
		}
		if scanPane(ctx, p.pane) {
			scanned = true
		}
	}
	return scanned
}
