package node

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/node/workspace/codehandoff"
	"github.com/nwverse/persona/server/internal/proto"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What an Agent's file transfer reads on the computer it sends from (file.pack, docs/protocol/file-transfer.md
// "Agents and the assistant"): a file as it is, or a folder zipped into a temporary file, each with the SHA-256 of
// the bytes the manager will stream (file.chunk) to the other computer, which checks it before the file gets its
// name (upload.go). Both go through the read guard (pathguard.go) and, on top of it, refuse credentials by name
// wherever they are (identity.TransferSecretName): a named one is refused, one inside a folder is left out and
// counted. Links inside a folder are not carried (they would lead elsewhere on the other computer, or nowhere).

// packSkippedNamed is how many of the entries a folder's zip left out are named in the answer.
const packSkippedNamed = 10

// packBase is where file.pack keeps the folders' zips, one temporary folder each (p-*).
func packBase() string { return filepath.Join(os.TempDir(), "persona-transfers") }

// errTransferSecret refuses a credential by its name.
func errTransferSecret(shown string) error {
	return &rpc.Error{Code: proto.CodeTransferSecret, Message: fmt.Sprintf("%s looks like a credential (by its name) and is not sent between computers", shown)}
}

// The methods, from the node's method table (node_methods.go): neither is bound to a session.
func init() {
	nodeRPC(proto.MethodFilePack, (*Node).filePack)
	nodeRPC(proto.MethodFilePackDone, (*Node).filePackDone)
	bindHandoff(wire.MethodCodeHandoffPack, (*codehandoff.Keeper).Pack)
	bindHandoff(wire.MethodCodeHandoffApply, (*codehandoff.Keeper).Apply)
	bindHandoff(wire.MethodCodeHandoffOpen, (*codehandoff.Keeper).Open)
	bindHandoff(wire.MethodCodeHandoffCollect, (*codehandoff.Keeper).Collect)
	bindHandoff(wire.MethodCodeHandoffReopen, (*codehandoff.Keeper).Reopen)
	bindHandoff(wire.MethodCodeHandoffSeal, (*codehandoff.Keeper).Shut)
	bindHandoff(wire.MethodCodeHandoffRead, (*codehandoff.Keeper).Read)
	bindHandoff(wire.MethodCodeHandoffReceive, (*codehandoff.Keeper).Receive)
	bindHandoff(wire.MethodCodeHandoffPurge, (*codehandoff.Keeper).Purge)
	bindHandoff(wire.MethodCodeHandoffStatus, (*codehandoff.Keeper).Status)
}

// bindHandoff serves one step of a code handoff (docs/server/code-handoff.md).
func bindHandoff[P, R any](method string, step func(*codehandoff.Keeper, context.Context, P) (*R, error)) {
	nodeRPC(methodName(method), func(n *Node, ctx context.Context, p P) (*R, error) { return step(n.codeHandoffs(), ctx, p) })
}

// codeHandoffs is this data folder's handoffs. Their state is on the disk, so there is nothing to keep here.
func (n *Node) codeHandoffs() *codehandoff.Keeper { return codehandoff.New(n.dir, handoffDeps{n}) }

// startedSessionID is the session a session.start answered with; none says that surely none runs.
func startedSessionID(result any, err error) (id string, none bool) {
	if out, ok := result.(map[string]any); ok && err == nil {
		if s, ok := out["session"].(*proto.Session); ok && s != nil {
			return s.SessionID, false
		}
	}
	return "", err != nil && startFailedForSure(err)
}

type handoffDeps struct{ n *Node }

func (d handoffDeps) MayRead(path string) error { return d.n.offLimitsResolved(path) }
func (d handoffDeps) Expand(path string) string {
	return proto.ExpandHome(strings.TrimSpace(path), d.n.home)
}
func (d handoffDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }
func (d handoffDeps) StopSession(ctx context.Context, id string, onlyIdle bool) error {
	_, err := d.n.stopWithGuard(ctx, d.n.resolveAlias(cmp.Or(d.n.codexAttachedThread(id), id)), false, proto.StopUser, onlyIdle)
	return err
}

// Terminal reports whether a start goes to a terminal Agent, whose permission modes and environment this node sets itself.
func (d handoffDeps) Terminal(ctx context.Context, kind, launcher, agentType string) bool {
	_, engine := engineRuntimes[cmp.Or(kind, d.n.defaultKind())]
	runtime, _ := d.n.startRuntimeIn(withStartHost(ctx, kind), launcher)
	return !engine && runtime == nil && d.n.startAgentType(launcher, agentType) != cursorAgent && launcherAgentType(launcher) != cursorAgent && !isDesktopLauncher(launcher) && !isCodexAppLauncher(launcher) && !proto.IsExternalLauncher(launcher)
}

// CurrentID follows an earlier id as a message to it is: a Codex row that waited to its thread, a cleared session to
// the one after it, a pane's address to the Agent in it.
func (d handoffDeps) CurrentID(id string) string {
	if pane, ok := strings.CutPrefix(id, panePrefix); ok {
		d.n.mu.Lock()
		defer d.n.mu.Unlock()
		for session, a := range d.n.agents {
			if a.PaneID == pane {
				return session
			}
		}
		return id
	}
	return d.n.resolveSessionAlias("session.send", cmp.Or(d.n.codexAttachedThread(id), id))
}

// SessionFolder is the folder a session was started in, also one that has another id since, or the one a pane is in.
func (d handoffDeps) SessionFolder(id string) string {
	if pane, ok := strings.CutPrefix(id, panePrefix); ok {
		return d.n.paneFolder(pane)
	}
	st, _ := d.n.state.get(d.CurrentID(id))
	return st.Cwd
}

// RunsIn is the folder of a session's own program: some hosts keep naming the folder its terminal was opened in.
func (d handoffDeps) RunsIn(id string) string {
	if a, ok := d.n.agent(id); ok {
		return cmp.Or(a.ForegroundCwd, a.Cwd)
	}
	return d.Live()[id]
}

// lateResult keeps a tool's result from an Agent whose handoff ended while the tool ran. After a return the Agent may
// finish its turn, and what it asked of its own handoff is always answered.
func (n *Node) lateResult(session, tool string, res proto.ToolResult) proto.ToolResult {
	if tool == "code_handoff" || !n.codeHandoffs().Ended(session) {
		return res
	}
	return proto.TextResult("The tool ran, but the code handoff ended before its answer came, so the answer is withheld. Stop here.", true)
}

// paneFolder is the folder of a pane in the layouts at hand: it asks no host, as it is called for each key typed.
func (n *Node) paneFolder(pane string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, l := range n.layouts {
		for _, p := range l.panes {
			if p.PaneID == pane {
				return paneDir(p)
			}
		}
	}
	return ""
}

// Live are the running sessions with their folders.
func (d handoffDeps) Live() map[string]string {
	out := map[string]string{}
	if d.n.runtimes != nil {
		for _, row := range d.n.runtimes.appendSessions(nil) {
			if row.Status != proto.StatusOffline && row.ReadOnlyReason != stoppedReason {
				out[row.SessionID] = row.Cwd
			}
		}
	}
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	for id, a := range d.n.agents {
		if a.AgentStatus != proto.StatusOffline {
			out[id] = cmp.Or(a.Cwd, a.ForegroundCwd)
		}
	}
	return out
}

// filePackDoneParams is file.pack.done's request: the zip file.pack answered.
type filePackDoneParams struct {
	Path string `json:"path"`
}

// filePackDone removes a folder's zip once it was sent (or not).
func (n *Node) filePackDone(_ context.Context, p filePackDoneParams) (map[string]any, error) {
	if err := workspace.RemovePack(packBase(), p.Path); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// filePack prepares the file or folder p names for sending.
func (n *Node) filePack(ctx context.Context, p proto.FilePackRequest) (*proto.FilePack, error) {
	shown := p.Path
	asked := n.resolvePath(shown, p.Cwd)
	if asked == "" {
		return nil, errors.New("the path must be absolute or start with ~/")
	}
	if identity.TransferSecretPath(filepath.ToSlash(asked)) {
		return nil, errTransferSecret(shown)
	}
	real, err := n.realPath(absPath(asked))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errNotFound(shown)
		}
		return nil, explainDenied(asked, n.home, err)
	}
	if err := n.offLimitsResolved(real); err != nil {
		return nil, err
	}
	if n.codeHandoffs().Contains(real) {
		return nil, &rpc.Error{Code: wire.CodeHandoffDenied, Message: shown + " belongs to a code handoff, which is not passed on"}
	}
	if identity.TransferSecretPath(filepath.ToSlash(real)) { // a link with an innocent name to a key
		return nil, errTransferSecret(shown)
	}
	st, err := os.Stat(real)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errNotFound(shown)
		}
		return nil, explainDenied(asked, n.home, err)
	}
	switch {
	case st.Mode().IsRegular():
		return n.packFile(ctx, asked, real)
	case st.IsDir() && (isHome(fold(real), n.home) || filepath.Dir(real) == real || n.home != "" && isHomeUnder(real, n.home)):
		return nil, fmt.Errorf("%s holds the whole home folder: name a folder in it", shown)
	case st.IsDir():
		return n.packDir(ctx, asked, real)
	}
	return nil, fmt.Errorf("%s is neither a file nor a folder", shown)
}

// isHomeUnder: dir is a folder above the home (the home is in it).
func isHomeUnder(dir, home string) bool {
	for _, h := range []string{home, realHome(home)} {
		if h != "" && strings.HasPrefix(fold(filepath.Clean(h)), fold(filepath.Clean(dir))+"/") {
			return true
		}
	}
	return false
}

// packFile hashes a file to send as it is; a file that changes while it is read is refused (try again).
func (n *Node) packFile(ctx context.Context, asked, real string) (*proto.FilePack, error) {
	if inICloud(real) {
		return nil, errICloud
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, explainDenied(asked, n.home, err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if before.Size() > proto.MaxAgentTransferBytes {
		return nil, tooLargeToSend(before.Size())
	}
	h := sha256.New()
	if _, err := io.Copy(h, workspace.ContextReader(ctx, f)); err != nil {
		return nil, err
	}
	after, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !sameFileRead(before, after) || fileRevision(before) != fileRevision(after) {
		return nil, errFileChanged
	}
	return &proto.FilePack{Kind: proto.FilePackFile, Path: real, Name: filepath.Base(asked), Source: asked, Size: before.Size(),
		Revision: fileRevision(before), SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func tooLargeToSend(size int64) error {
	return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("%d MB is over the %d MB a transfer takes", size>>20, proto.MaxAgentTransferBytes>>20)}
}

// packDir zips the folder real into a temporary file, every entry under the folder's own name: its files and
// folders, never through a link, and without what the read guard refuses or what is a credential by its name (left
// out and counted, as are links, special files and what cannot be read). At most maxZipFiles files and maxZipBytes
// before packing.
func (n *Node) packDir(ctx context.Context, asked, real string) (pack *proto.FilePack, err error) {
	base := packBase()
	workspace.CleanOldPacks(base, time.Now())
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(base, "p-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	name := filepath.Base(asked)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "folder"
	}
	out, err := os.OpenFile(filepath.Join(dir, cleanName(name)+".zip"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if out != nil {
			_ = out.Close()
		}
	}()
	h := sha256.New()
	zw := zip.NewWriter(workspace.HashingWriter(out, h))
	pack = &proto.FilePack{Kind: proto.FilePackDir, Name: name, Source: asked, Temp: true}
	skip := func(rel string) {
		pack.Skipped++
		if len(pack.SkippedNames) < packSkippedNamed {
			pack.SkippedNames = append(pack.SkippedNames, filepath.ToSlash(rel))
		}
	}
	blocked := func(path, rel string) bool {
		return n.offLimitsResolved(path) != nil || identity.TransferSecretPath(rel)
	}
	var walkErr error
	pack.Files, pack.Bytes, walkErr = workspace.ZipFolder(ctx, zw, real, cleanName(name), maxZipFiles, maxZipBytes, blocked, skip)
	if walkErr != nil {
		return nil, explainDenied(asked, n.home, walkErr)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if err := out.Close(); err != nil {
		out = nil
		return nil, err
	}
	zipPath := out.Name()
	out = nil
	st, err := os.Stat(zipPath)
	if err != nil {
		return nil, err
	}
	if st.Size() > proto.MaxAgentTransferBytes {
		return nil, tooLargeToSend(st.Size())
	}
	pack.Path, pack.Size, pack.Revision, pack.SHA256 = zipPath, st.Size(), fileRevision(st), hex.EncodeToString(h.Sum(nil))
	return pack, nil
}
