package startflow

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func FailureReason(err error) string {
	if err == nil {
		return ""
	}
	var re *rpc.Error
	code := ""
	if errors.As(err, &re) {
		code = re.Code
	}
	return devicewire.ClassifyCreationFailureCode(
		code,
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, context.Canceled),
		errors.Is(err, rpc.ErrClosed) || errors.Is(err, rpc.ErrDropped),
	)
}

// Result persists an opaque sharing creation receipt and/or an
// assistant to-do correlation ID in one atomic state update. It covers synchronous
// terminal, async registration, launcher runtimes and engine runtimes. Resume never
// establishes new ownership or to-do correlation.
func (n Commit) Result(s *proto.Session, err error, resume, creation, incarnation, todoCreationID string, spaces ...*inputwire.StartWorkspace) (*inputwire.StartReply, error) {
	if err == nil && s != nil && !s.Starting && s.PaneID != "" && !s.Assistant {
		n.branches.Running(s.SessionID)
	}
	out := &inputwire.StartReply{Session: s}
	if len(spaces) > 0 {
		out.Workspace = spaces[0]
	}
	result, id := "start_failed", ""
	if s != nil {
		id = s.SessionID
	}
	wantReceipt := creation != "" && incarnation != ""
	wantTodo := todoCreationID != ""
	if err != nil || s == nil || resume != "" || (!wantReceipt && !wantTodo) {
		if err == nil && s != nil {
			result = "identity_missing"
			switch {
			case resume != "":
				result = "resume_skipped"
			case creation == "" && incarnation == "":
				result = "receipt_not_requested"
			}
		}
		devicewire.ShareCreationLogWithReason(n.logf, id, "node_receipt", result, FailureReason(err))
		return out, err
	}
	shown, persistAvailable, agreed := n.state.ConfirmCreation(s, n.effects.ResolveAlias, creation, incarnation, todoCreationID)
	if !agreed {
		devicewire.ShareCreationLog(n.logf, id, "node_receipt", "identity_conflict")
		return out, err
	}
	s.SetCreationID(shown)
	if !wantReceipt {
		result = "identity_missing"
		if creation == "" && incarnation == "" {
			result = "receipt_not_requested"
		}
		devicewire.ShareCreationLogWithReason(n.logf, id, "node_receipt", result, "")
		return out, nil
	}
	result = "state_updated"
	if !persistAvailable {
		result = "persist_unavailable"
	}
	devicewire.ShareCreationLog(n.logf, id, "node_receipt", result)
	out.Creation, out.Incarnation = creation, incarnation
	return out, nil
}

// Binding applies the session-specific effects of a confirmed terminal start.
type Binding interface {
	ResolveAlias(string) string
}

// TaskBinder checks the terminal the launcher actually opened.
type TaskBinder interface {
	TaskReceipt(context.Context, *proto.Session, string, string) *devicewire.TaskTerminal
}

type Commit struct {
	state    *record.Store
	effects  Binding
	branches Branches
	terminal TaskBinder
	logf     func(string, ...any)
}

func NewCommit(branches Branches, effects Binding, terminal TaskBinder, logf func(string, ...any)) Commit {
	return Commit{branches.state, effects, branches, terminal, logf}
}

// Only a resident reservation's holder can transfer its completion after
// a review. Waiting calls still follow the same receipt.
type startOwnerKey struct{}
type Handover struct{ owner *Commit }

func HandoverFrom(ctx context.Context) *Handover {
	ref, _ := ctx.Value(startOwnerKey{}).(*Handover)
	return ref
}
func (h *Handover) Transfer(to Commit) { h.owner = &to }
func (c Commit) current(ctx context.Context) Commit {
	if h := HandoverFrom(ctx); h != nil && h.owner != nil {
		return *h.owner
	}
	return c
}

type taskTerminalStartKey struct{}

type TaskTerminal struct {
	token, pane string
}

func MarkTask(ctx context.Context, token string) (context.Context, *TaskTerminal) {
	mark := &TaskTerminal{token: token}
	return context.WithValue(ctx, taskTerminalStartKey{}, mark), mark
}
func TaskFrom(ctx context.Context) *TaskTerminal {
	m, _ := ctx.Value(taskTerminalStartKey{}).(*TaskTerminal)
	return m
}
func (m *TaskTerminal) Token() string     { return m.token }
func (m *TaskTerminal) Pane() string      { return m.pane }
func (m *TaskTerminal) Bound(pane string) { m.pane = pane }

func (n Commit) IdentifyStart(ctx context.Context, s *proto.Session, id string) {
	owner := n.current(ctx)
	owner.state.IdentifyStart(s, owner.effects.ResolveAlias, id)
}

// TerminalResult settles the launch on the connection that owns the terminal after review.
func (c Commit) TerminalResult(ctx context.Context, s *proto.Session, err error, resume, creation, incarnation, todo string, space *inputwire.StartWorkspace, mark *TaskTerminal) (*inputwire.StartReply, error) {
	owner := c.current(ctx)
	if err == nil && resume != "" {
		owner.branches.Started(resume)
	}
	result, err := owner.Result(s, err, resume, creation, incarnation, todo, space)
	if err == nil && s != nil && mark != nil && mark.pane != "" {
		result.TaskTerminal = owner.terminal.TaskReceipt(ctx, s, mark.pane, mark.token)
	}
	return result, err
}
