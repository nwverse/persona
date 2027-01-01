package codexdialog

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n Questions) nativeQuestionRow(ctx context.Context, id string) (proto.Session, bool) {
	c := n.Main.CurrentMain(id)
	if c != nil {
		return proto.Session{SessionID: id, Cwd: c.Cwd()}, true
	}
	a, ok := n.Panes.View().AgentOK(id)
	if ok && a.Agent == "codex" && a.PaneID != "" {
		cwd := n.Rows.ReportedCwd(ctx, id, a)
		return proto.Session{SessionID: id, Cwd: cwd, PaneID: a.PaneID}, true
	}
	return n.Pool.LastRow(id)
}

func (n Questions) DesktopUnavailable(id string) bool {
	if n.Pool == nil {
		return false
	}
	return n.Pool.QuestionUnknown(id)
}

func (n Questions) nativeQuestionReadUnknown(ctx context.Context, id string) bool {
	if row, ok := n.nativeQuestionRow(ctx, id); ok && !n.Rows.Visibility()(row) {
		return false
	}
	if n.DesktopUnavailable(id) {
		return true
	}
	n.Book.mu.Lock()
	t := n.Book.tails[id]
	n.Book.mu.Unlock()
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.read()
}

func (n Questions) Facts(ctx context.Context) []proto.CodexQuestionFact {
	n.Book.mu.Lock()
	tails := make(map[string]*codexTail, len(n.Book.tails))
	for id, t := range n.Book.tails {
		tails[id] = t
	}
	n.Book.mu.Unlock()
	var facts []proto.CodexQuestionFact
	own := n.Rows.Visibility()
	for id, t := range tails {
		row, known := n.nativeQuestionRow(ctx, id)
		if !known || !own(row) || n.Pool.Blocked(id) {
			continue
		}
		t.mu.Lock()
		for _, f := range t.asks.Facts() {
			if f.CreatedAt.IsZero() || time.Since(f.CreatedAt) > codexask.AskMaxAge {
				continue
			}
			f.SessionID = proto.CodexSessionID(id)
			facts = append(facts, f)
		}
		t.mu.Unlock()
	}
	slices.SortFunc(facts, codexask.CompareQuestionFact)
	return facts
}
