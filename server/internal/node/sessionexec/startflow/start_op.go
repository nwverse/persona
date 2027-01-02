package startflow

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Receipts ties the resident store to the session records on one connection.
type Receipts struct {
	log     *State
	store   *startreceipt.Store
	dir     string
	records *record.Store
	binding Commit
}

func NewReceipts(log *State, store *startreceipt.Store, dir string, records *record.Store, binding Commit) Receipts {
	return Receipts{log, store, dir, records, binding}
}

func workspacePath(path string) string { return localpath.ResolveExisting(path, filepath.EvalSymlinks) }

const StoppedReason = "Agent 已停止：对话和终端可以看，它不再收消息；要它接着做，在终端页点「恢复」"

// beginStartOp guards a new-Agent start carrying opID against duplicates on this node (#10674). If a session for opID
// already exists (in memory or loaded from state.load), existing is returned and no new start should run. Otherwise finish
// must be called with the started session (or nil if the start failed, which releases opID for retry).
func (n Receipts) Begin(ctx context.Context, opID string) (existing *proto.Session, finish func(*proto.Session), err error) {
	if err := n.records.Loaded(ctx); err != nil {
		return nil, nil, err
	}
	existing, end, err := n.log.ops.Begin(ctx, opID, func() (proto.Session, bool) {
		sid, st, ok := n.records.ByStartOp(opID)
		if !ok {
			return proto.Session{}, false
		}
		return n.reconciledSession(sid, st), true
	})
	if end == nil {
		return existing, nil, err
	}
	return nil, func(s *proto.Session) {
		n.binding.IdentifyStart(ctx, s, opID) // before a waiting call or start.status reads the end
		end(s)
	}, nil
}

func (n Receipts) reconciledSession(sid string, st record.View) proto.Session {
	if rec, ok := n.log.Session(sid); ok && rec.SessionID != "" {
		return rec
	}
	return proto.Session{
		SessionID: sid,
		Launcher:  st.Launcher(),
		Cwd:       st.Cwd(),
		Status:    proto.StatusIdle,
	}
}

// RequestStatus is what the start receipts say of key, with the session this node's state says a start with key
// opened.
func (n Receipts) RequestStatus(ctx context.Context, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	return n.store.Status(ctx, n.dir, key, func(ctx context.Context) (string, bool, error) {
		if err := n.records.Loaded(ctx); err != nil {
			return "", false, err
		}
		sid, _, ok := n.records.ByStartOp(string(key))
		return sid, ok, nil
	})
}

// startStatus answers proto.MethodStartStatus ("start.status"): whether a new-Agent start carrying op_id already
// started, is currently in flight, or is unknown on this node.
func (n Receipts) Status(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.StartStatusParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: " + err.Error()}
		}
	}
	if p.IdempotencyKey != "" {
		return n.RequestStatus(ctx, p.IdempotencyKey)
	}
	opID := strings.TrimSpace(p.OpID.String())
	if opID == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: op_id is required"}
	}
	key := proto.StartIdempotencyKey(opID)
	if issued, err := key.IssuedAt(); err == nil {
		status, err := n.RequestStatus(ctx, key)
		if err != nil || status.State == proto.StartStatusUnknown && time.Since(issued) >= proto.StartIdempotencyKeep {
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		return status, nil
	}
	if err := n.records.Loaded(ctx); err != nil {
		return nil, err
	}
	sid, running := n.log.ops.State(opID)
	if running {
		return proto.StartStatus{State: proto.StartStatusPending}, nil
	}
	if sid == "" {
		sid, _, _ = n.records.ByStartOp(opID)
	}
	if sid != "" {
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
	}
	return proto.StartStatus{State: proto.StartStatusUnknown}, nil
}

// beginWorkspaceStart prevents two concurrent exclusive task starts from entering runtime/terminal launch simultaneously
// for the same normalized workspace directory (#21106). release is called once.
func (n *State) beginWorkspaceStart(cwd string) (release func(), ok bool) {
	if cwd = strings.TrimSpace(cwd); cwd == "" {
		return func() {}, true
	}
	return n.workspaces.TryTake(workspacePath(filepath.Clean(cwd)))
}

// LiveSessionInWorkspace reports whether a live non-assistant session already
// runs in the exact normalized workspace directory cwd (#21106).
func LiveSessionInWorkspace(cwd string, runtimes RuntimeRows, book *panes.PaneBook) (proto.Session, bool) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return proto.Session{}, false
	}
	key := workspacePath(filepath.Clean(cwd))
	if runtimes != nil {
		for _, row := range runtimes.AppendSessions(nil) {
			if row.Assistant || row.Archived || row.StartError != "" ||
				row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted ||
				row.ReadOnlyReason == StoppedReason || strings.TrimSpace(row.Cwd) == "" {
				continue
			}
			if workspacePath(filepath.Clean(row.Cwd)) == key {
				return row, true
			}
		}
	}
	for sid, a := range book.View().Agents() {
		if a.AgentStatus == proto.StatusOffline {
			continue
		}
		for _, dir := range []string{a.ForegroundCwd, a.Cwd} {
			if strings.TrimSpace(dir) != "" && workspacePath(filepath.Clean(dir)) == key {
				return proto.Session{
					SessionID: sid,
					Cwd:       cmp.Or(a.ForegroundCwd, a.Cwd),
					Agent:     a.Agent,
					Status:    a.AgentStatus,
				}, true
			}
		}
	}
	return proto.Session{}, false
}

type RuntimeRows interface {
	AppendSessions([]proto.Session) []proto.Session
}
