package node

import (
	"archive/zip"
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

// startedSessionID is the session a session.start answered with, "" when it started none.
func startedSessionID(result any, err error) string {
	if out, ok := result.(map[string]any); ok && err == nil {
		if s, ok := out["session"].(*proto.Session); ok && s != nil {
			return s.SessionID
		}
	}
	return ""
}

type handoffDeps struct{ n *Node }

func (d handoffDeps) MayRead(path string) error       { return d.n.offLimitsResolved(path) }
func (d handoffDeps) Logf(format string, args ...any) { d.n.logf(format, args...) }
func (d handoffDeps) StopSession(ctx context.Context, id string) error {
	_, err := d.n.stopWithGuard(ctx, id, false, proto.StopUser, false)
	return err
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
	top := cleanName(name)
	walkErr := filepath.WalkDir(real, func(path string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, _ := filepath.Rel(real, path)
		if err != nil {
			if path == real {
				return err
			}
			skip(rel)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != real && (n.offLimitsResolved(path) != nil || identity.TransferSecretPath(filepath.ToSlash(rel))) {
			skip(rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			skip(rel)
			return nil
		}
		inZip := top
		if path != real {
			inZip = top + "/" + filepath.ToSlash(rel)
		}
		switch {
		case info.IsDir():
			hd, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			hd.Name, hd.Method = inZip+"/", zip.Store
			_, err = zw.CreateHeader(hd)
			return err
		case !info.Mode().IsRegular(): // links, sockets, devices, pipes
			skip(rel)
			return nil
		}
		if pack.Files++; pack.Files > maxZipFiles {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to send", maxZipFiles)}
		}
		if pack.Bytes += info.Size(); pack.Bytes > maxZipBytes {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to send", maxZipBytes>>30)}
		}
		f, err := os.Open(path)
		if err != nil {
			pack.Files--
			pack.Bytes -= info.Size()
			skip(rel)
			return nil
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !os.SameFile(st, info) { // replaced by something else since it was listed
			pack.Files--
			pack.Bytes -= info.Size()
			skip(rel)
			return nil
		}
		hd, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hd.Name, hd.Method = inZip, zip.Deflate
		w, err := zw.CreateHeader(hd)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, workspace.ContextReader(ctx, f))
		return err
	})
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
