package local

// BrowserGuard and BrowserShortcuts are the node-side filesystem/guard seams
// the machine file browser engine needs. The engine owns path expansion,
// canonical resolution, symlink-boundary checks, atomic edit transactions, CAS
// decisions and RPC response assembly; the Node owns the one-component-at-a-time
// security guard kernel (realPath/offLimits/protected descendants), the
// explanatory denied errors, and workspace/recent-directory shortcuts. Keeping
// those behind narrow ports lets the leaf run the exact same orchestration
// without importing the node package (the execution-domain guard forbids it).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// BrowserGuard ports the stateful path-guard kernel and platform exclusive
// rename primitive that the browser engine needs.
type BrowserGuard interface {
	// Home is the node home the operator paths expand against.
	Home() string
	// RealPath resolves every symlink component while enforcing off-limits,
	// iCloud and symlink-loop guards.
	RealPath(path string) (string, error)
	// IsPathGuardError reports whether err is one of the off-limits, iCloud
	// or symlink-loop guard sentinels RealPath can return (wrapped matches too).
	IsPathGuardError(err error) bool
	// OffLimitsResolved reports whether a canonically resolved path is a
	// secret/manager/protected location.
	OffLimitsResolved(real string) error
	// ExplainDenied turns a permission error into the node's platform-specific
	// Full Disk Access guidance; other errors pass through unchanged.
	ExplainDenied(path string, err error) error
	// IsManagerDir reports whether dir holds a manager.json marker.
	IsManagerDir(dir string) bool
	// HasProtectedDescendant reports whether real contains a protected state
	// or manager descendant.
	HasProtectedDescendant(real string) bool
	// InDataDirs returns the Persona data directories containing a folded p.
	InDataDirs(p string) []string
	// SecretBehind reports whether a symlink at next stands in a secret path.
	SecretBehind(next string) bool
	// RenameExclusive renames without replacing an existing destination.
	RenameExclusive(from, to string) error
}

// BrowserShortcuts supplies the node-owned workspace and recent-directory
// shortcuts shown in machine file roots.
type BrowserShortcuts interface {
	// ListWorkspaces returns the terminal/runtime workspace shortcuts.
	ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error)
	// RecentDirs returns the recently used agent directories.
	RecentDirs() []proto.RecentDir
}

// BrowserOption configures optional browser engine hooks or overrides.
type BrowserOption func(*BrowserEngine)

// WithBrowserPreviewAfterRead registers the optional white-box hook fired after
// a preview read and before the post-read consistency verification.
func WithBrowserPreviewAfterRead(fn func()) BrowserOption {
	return func(e *BrowserEngine) { e.previewAfterRead = fn }
}

// WithBrowserWriteBeforeVerify registers the optional white-box hook fired
// before the pre-rename re-verification of an atomic edit.
func WithBrowserWriteBeforeVerify(fn func()) BrowserOption {
	return func(e *BrowserEngine) { e.writeBeforeVerify = fn }
}

// WithBrowserLogicalDriveRoots overrides drive root enumeration (tests).
func WithBrowserLogicalDriveRoots(fn func() []string) BrowserOption {
	return func(e *BrowserEngine) { e.logicalDriveRoots = fn }
}

// WithBrowserPastRevision overrides the post-write mtime revision nudge (tests).
func WithBrowserPastRevision(fn func(real string, old os.FileInfo)) BrowserOption {
	return func(e *BrowserEngine) { e.pastRevision = fn }
}

// BrowserEngine runs the machine file browser read/write orchestration against
// narrow BrowserGuard and BrowserShortcuts ports. It is safe for concurrent
// use; each operation resolves and validates independently. Streaming upload
// sessions live in a caller-owned UploadRegistry so the node can keep its
// long-lived Node field and shutdown hook without the leaf importing the node
// package.
type BrowserEngine struct {
	guard             BrowserGuard
	shortcuts         BrowserShortcuts
	previewAfterRead  func()
	writeBeforeVerify func()
	logicalDriveRoots func() []string
	pastRevision      func(real string, old os.FileInfo)
}

// NewBrowserEngine builds the browser engine for a path guard, optional root
// shortcuts source, and optional hooks/overrides.
func NewBrowserEngine(guard BrowserGuard, shortcuts BrowserShortcuts, opts ...BrowserOption) *BrowserEngine {
	e := &BrowserEngine{
		guard:     guard,
		shortcuts: shortcuts,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// browserIsLinkLoopError reports whether err is the symlink-loop bound sentinel.
func browserIsLinkLoopError(err error) bool {
	return errors.Is(err, localpath.ErrTooManyLinks)
}

// browserIsHome reports whether a folded path p is the home directory itself,
// either as written or with its links followed (matching secgate/paths.isHome).
func browserIsHome(p, home string) bool {
	if home == "" {
		return false
	}
	home = filepath.Clean(home)
	if p == machinefile.Fold(home) {
		return true
	}
	real, err := localpath.EvalPathLinks(home)
	return err == nil && p == machinefile.Fold(real)
}

// statSafe stats a path through BrowserGuard.RealPath and returns the resolved
// path, matching secgate/paths.Guard.StatSafe.
func (e *BrowserEngine) statSafe(path string) (string, os.FileInfo, error) {
	real, err := e.guard.RealPath(AbsLocal(path))
	if err != nil {
		return "", nil, err
	}
	st, err := os.Stat(real)
	return real, st, err
}

// driveRoots returns the enumerated logical drive roots (or the test override).
func (e *BrowserEngine) driveRoots() []string {
	if e.logicalDriveRoots != nil {
		return e.logicalDriveRoots()
	}
	return machinefile.EnumerateLogicalDriveRoots()
}

// nudgePastRevision moves a new save's mtime past old when they share a
// revision fingerprint, using the test override when set.
func (e *BrowserEngine) nudgePastRevision(real string, old os.FileInfo) {
	if e.pastRevision != nil {
		e.pastRevision(real, old)
		return
	}
	PastRevision(real, old)
}

// BrowserPathOptions is the construction alias for browserPathOptions.
type BrowserPathOptions = browserPathOptions

// BrowserPathResolution is the construction alias for browserPathResolution.
type BrowserPathResolution = browserPathResolution

// BrowserLeafResolution is the construction alias for browserLeafResolution.
type BrowserLeafResolution = browserLeafResolution

// BrowserFileChangedMarker is the exported drift marker the node shell maps to
// its root sentinel.
var BrowserFileChangedMarker = browserFileChangedMarker

// ResolvePath exposes the canonical path/boundary resolver to the node shell.
func (e *BrowserEngine) ResolvePath(asked, boundaryRoot string, opts BrowserPathOptions) (*BrowserPathResolution, error) {
	return e.resolvePath(asked, boundaryRoot, opts)
}

// ResolveEntryNoFollow exposes the no-follow leaf resolver to the node shell.
func (e *BrowserEngine) ResolveEntryNoFollow(asked, boundaryRoot string) (*BrowserLeafResolution, error) {
	return e.resolveEntryNoFollow(asked, boundaryRoot)
}

// BuildEntry exposes the wire-entry projection to the node shell.
func (e *BrowserEngine) BuildEntry(displayPath, canonicalPath, rootPath string, info os.FileInfo) proto.MachineFileEntry {
	return e.buildEntry(displayPath, canonicalPath, rootPath, info)
}

// ProtectedEntry exposes the protected-path classifier to the node shells/tests.
func (e *BrowserEngine) ProtectedEntry(canonical string) bool {
	return e.machineProtectedEntry(canonical)
}

// UploadRegistry is the zero-record alias for the open-upload session registry.
// The concrete registry has only unexported fields, so the alias adds no
// app-exported-record.
type UploadRegistry = browserUploadsRegistry

// browserAbsPath makes a path absolute against the process working directory
// and spells Windows short/extended names out. It mirrors the node absPath
// helper so every engine path goes through the same canonicalization.
func browserAbsPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return localpath.LongPath(a)
	}
	return p
}

// browserLongPath applies the platform extended-length prefix.
func browserLongPath(p string) string { return localpath.LongPath(p) }

// sameFileRead compares two stat snapshots the way the node safe-open guard
// does: identity plus mode, size and modification time.
func sameFileRead(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// fileRevision fingerprints a stat the same way the node revision token does.
func fileRevision(st os.FileInfo) string {
	return fmt.Sprintf("%x-%x", st.Size(), st.ModTime().UnixNano())
}
