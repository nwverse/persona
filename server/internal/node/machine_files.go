package node

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/devicewire"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	pathgate "github.com/nwverse/persona/server/internal/node/secgate/paths"
	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// browserHost adapts the Node path-guard kernel and its filesystem primitives to
// the machineops/local BrowserHost port. The browser engine owns the
// orchestration; the embedded paths.Guard supplies all local path checks.
type browserHost struct {
	pathgate.Guard
	n *Node
}

var _ filelocal.BrowserHost = browserHost{}

func (h browserHost) ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	return h.n.listWorkspaces(ctx)
}

func (h browserHost) RecentDirs() []proto.RecentDir { return h.n.recentDirs() }

func (h browserHost) PreviewAfterRead() func() { return h.n.machineFilePreviewAfterRead }

func (h browserHost) WriteBeforeVerify() func() { return h.n.machineFileWriteBeforeVerify }

// These registrations bind methods whose state and engines live in the
// machineops/local owner. The root keeps decoding, the shared admission chain
// and path guard; machine.files run through the owner RPC entry.

func init() {
	nodeRequest("dirs.list", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
		}
		return filelocal.ListDirs(n.home, in.Path, n.recentDirs())
	})
	for _, name := range []string{
		methodFileUploadBegin, methodFileUploadChunk, methodFileUploadEnd, methodFileUploadAbort,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return filelocal.CallUpload(n.uploadRegistry(), n.home, n.dir, n.logger.Printf, n.filesHost(), name, raw)
		})
	}
	for _, name := range []string{
		proto.MethodMachineFilesRoots, proto.MethodMachineFilesList, proto.MethodMachineFilesPreview,
		proto.MethodMachineFilesTail, proto.MethodMachineFilesChunk,
		proto.MethodMachineFilesWrite, proto.MethodMachineFilesCreate,
		proto.MethodMachineFilesRename, proto.MethodMachineFilesDelete,
		proto.MethodMachineFilesUploadBegin, proto.MethodMachineFilesUploadChunk,
		proto.MethodMachineFilesUploadEnd, proto.MethodMachineFilesUploadAbort,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return filelocal.HandleMachineFiles(ctx, browserHost{Guard: n.pathGuard(), n: n}, &n.mfUploads, 0, name, raw)
		})
	}
	nodeRequest(methodFileRead, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fileReadParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		fc, err := n.filesService().ReadFile(in.Path, in.Cwd, in.Offset, in.Stream, n.fileReadDeps)
		return fc, workspace.ReadMissing(err)
	})
	nodeRequest(methodFileChunk, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var chunk proto.FileChunkRequest
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return nil, err
		}
		return n.filesService().ReadChunk(chunk)
	})
	nodeRequest(methodFsStat, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsStatParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return map[string]any{"stats": n.filesService().StatPaths(in.Paths, in.Cwd, in.Detail)}, nil
	})
	nodeRequest(methodFsList, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsListParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.filesService().ListDir(in.Path, in.Cwd)
		return res, workspace.ReadMissing(err)
	})
	nodeRequest(methodFsTaskList, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsListParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.filesService().ListTaskDir(in.Path, in.Cwd)
		return res, workspace.ReadMissing(err)
	})
	nodeRequest(methodFsFind, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in fsFindParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.filesService().FindFiles(ctx, in.Cwd, in.Limit)
	})
	nodeRequest(methodFsWatch, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		if err := n.filesService().WatchSet(raw); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})
	nodeRequest(devicewire.KnowledgeSearch, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in devicewire.KnowledgeSearchRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return n.filesService().SearchKnowledge(ctx, in)
	})
	nodeRequest(devicewire.KnowledgeRead, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var in devicewire.KnowledgeReadRequest
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		return n.filesService().ReadKnowledge(in)
	})
	for _, name := range []string{
		methodFileRename, methodFileMove, methodFileTrash, methodFileRestore,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.fileEditor().EditCall(name, raw)
		})
	}
	for _, name := range []string{
		methodFileMkdir, methodFileWrite, methodFileZip, methodFileCopy,
		methodFileChmod, methodFileOperation,
	} {
		nodeRequest(name, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
			return n.machineMaker.Call(ctx, name, raw)
		})
	}
	nodeRequest(methodFileConvert, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var c proto.FileConvertRequest
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		return n.filesService().ConvertFile(ctx, c)
	})
	nodeRequest(methodFileThumb, func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var t proto.FileThumbRequest
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, err
		}
		return n.filesService().FileThumb(ctx, t)
	})
}

// filesHost adapts the path guard to the machineops/local Files owner.
type filesHost struct {
	pathgate.Guard
	n *Node
}

func (n *Node) filesHost() filesHost {
	return filesHost{Guard: n.pathGuard(), n: n}
}

var (
	_ filelocal.UploadHost    = filesHost{}
	_ filelocal.PathGuard     = filesHost{}
	_ filelocal.FileMetaHost  = filesHost{}
	_ filelocal.ListingHost   = filesHost{}
	_ filelocal.WatchHost     = filesHost{}
	_ filelocal.EditHost      = filesHost{}
	_ filelocal.EditLogHost   = filesHost{}
	_ filelocal.MakeGuardHost = filesHost{}
	_ filelocal.MakeEnvHost   = filesHost{}
)

func (h filesHost) MarkIgnored(dir string, entries []filelocal.DirEntry) {
	markIgnored(dir, entries)
}
func (h filesHost) GitSignature(ctx context.Context, cwd string) string {
	return h.n.gitSignature(ctx, cwd)
}

// Shared edit/make guard surface (EditHost and MakeHost).
func (h filesHost) Logf(format string, args ...any) {
	if h.n.logger != nil {
		h.n.logger.Printf(format, args...)
	}
}
func (h filesHost) ResolvePath(path, cwd string) string { return h.n.resolvePath(path, cwd) }

func (h filesHost) BoundaryCheck(sessionID string, requested *proto.BoundaryConstraints, reqCwd string) (func(string) error, bool) {
	bc := proto.MergeBoundaryConstraints(h.n.sessionBoundaryConstraints(sessionID), requested)
	if !bc.Active() {
		return nil, false
	}
	cwd := strings.TrimSpace(reqCwd)
	if cwd == "" && strings.TrimSpace(sessionID) != "" {
		if st, ok := h.n.state.Get(strings.TrimSpace(sessionID)); ok {
			cwd = st.Cwd()
		}
	}
	return func(p string) error {
		if decision := taskboundary.CheckTransferPath(bc, h.n.home, cwd, p); decision.Denied() {
			return &rpc.Error{Code: proto.CodeReadOnly, Message: decision.Reason()}
		}
		return nil
	}, true
}

func (h filesHost) Logger() *log.Logger { return h.n.logger }
func (h filesHost) BeforeTree() func()  { return h.n.copyBeforeTreeHook }
func (h filesHost) ZipTempBase() string { return zipTempBase() }

// files is the connection-scoped Files owner.
func (n *Node) filesService() *filelocal.Files {
	n.machineFilesOnce.Do(func() {
		host := n.filesHost()
		n.machineFiles = filelocal.NewFiles(host, host, host, host)
	})
	return n.machineFiles
}
