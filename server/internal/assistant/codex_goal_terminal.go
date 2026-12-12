package assistant

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Persistent suppression for Codex goal-sync failures that can never succeed until the terminal or
// thread is brought back: the terminal process ended, the thread is gone, or the goal row is missing.
//
// The ordinary generation dedupe in goalSyncBook is deliberately in memory: a manager restart does
// one machine reconciliation, and the blue/green hub switches many times a day, so the same dead
// session could be reported again from every new process generation. This document is the durable
// half of the dedupe (settings KV, no migration, same pattern as sentinel recovery): a terminal
// failure is recorded per machine/session and suppresses further RPCs and supervisor signals until
// the session incarnation changes (the terminal was reopened), a new task turn starts, or a sync
// succeeds again.

const codexGoalTerminalKey = "assistant.codex_goal_terminal_suppression"

// codexGoalTerminalDocLimit bounds the document: one small record per dead session, pruned oldest
// first when it grows past the cap.
const codexGoalTerminalDocLimit = 256

type codexGoalTerminalRecord struct {
	Code        assistantwire.GoalSyncErrorCode `json:"code"`
	Detail      string                          `json:"detail,omitempty"`
	Generation  string                          `json:"generation,omitempty"`
	Incarnation string                          `json:"incarnation,omitempty"`
	At          time.Time                       `json:"at"`
	Alerted     bool                            `json:"alerted,omitempty"`
}

// codexGoalTerminalDoc is keyed by machine + "\x00" + session id.
type codexGoalTerminalDoc map[string]codexGoalTerminalRecord

func codexGoalTerminalDocKey(ref SessionRef) string {
	return ref.MachineID + "\x00" + ref.SessionID
}

// codexGoalIncarnation is the stable identity of one live Codex session generation. A reopened
// terminal that resumes the same thread id starts a new incarnation (StartedAt); older nodes that
// do not report it leave it empty, in which case suppression stays conservative.
func codexGoalIncarnation(row proto.Session) string {
	if t := row.StartedAt(); !t.IsZero() {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// loadCodexGoalTerminalDocLocked returns the process-cached document, loading it from the settings
// store once. Callers must hold goalSync.terminalMu.
func (s *Service) loadCodexGoalTerminalDocLocked(ctx context.Context) codexGoalTerminalDoc {
	b := &s.goalSync
	if b.terminalDocLoaded {
		return b.terminalDoc
	}
	doc := codexGoalTerminalDoc{}
	st := s.store()
	if st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, codexGoalTerminalKey, &doc); err != nil {
			s.logf("codex goal terminal suppression: load: %v", err)
		}
	}
	if doc == nil {
		doc = codexGoalTerminalDoc{}
	}
	b.terminalDoc = doc
	b.terminalDocLoaded = true
	return doc
}

// loadCodexGoalTerminalDoc is the uncached entry used by tests/direct reads.
func (s *Service) loadCodexGoalTerminalDoc(ctx context.Context) codexGoalTerminalDoc {
	s.goalSync.terminalMu.Lock()
	defer s.goalSync.terminalMu.Unlock()
	return s.loadCodexGoalTerminalDocLocked(ctx)
}

func (s *Service) saveCodexGoalTerminalDocLocked(ctx context.Context, doc codexGoalTerminalDoc) {
	b := &s.goalSync
	b.terminalDoc = doc
	b.terminalDocLoaded = true
	st := s.store()
	if st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(cctx, codexGoalTerminalKey, doc); err != nil {
		s.logf("codex goal terminal suppression: save: %v", err)
	}
}

// mutateCodexGoalTerminalDoc serializes a read-modify-write of the shared document.
func (s *Service) mutateCodexGoalTerminalDoc(ctx context.Context, mutate func(doc codexGoalTerminalDoc) bool) {
	s.goalSync.terminalMu.Lock()
	defer s.goalSync.terminalMu.Unlock()
	doc := s.loadCodexGoalTerminalDocLocked(ctx)
	if !mutate(doc) {
		return
	}
	pruneCodexGoalTerminalDoc(doc)
	s.saveCodexGoalTerminalDocLocked(ctx, doc)
}

func pruneCodexGoalTerminalDoc(doc codexGoalTerminalDoc) {
	if len(doc) <= codexGoalTerminalDocLimit {
		return
	}
	type entry struct {
		key string
		at  time.Time
	}
	entries := make([]entry, 0, len(doc))
	for k, rec := range doc {
		entries = append(entries, entry{k, rec.At})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for _, e := range entries[:len(entries)-codexGoalTerminalDocLimit] {
		delete(doc, e.key)
	}
}

// codexGoalTerminalSuppressed reports whether ref is currently durably suppressed. A changed
// incarnation means the terminal/session was reopened: the stale record is dropped and the caller
// may sync again.
func (s *Service) codexGoalTerminalSuppressed(ctx context.Context, ref SessionRef, row proto.Session) (codexGoalTerminalRecord, bool) {
	s.goalSync.terminalMu.Lock()
	doc := s.loadCodexGoalTerminalDocLocked(ctx)
	key := codexGoalTerminalDocKey(ref)
	rec, ok := doc[key]
	s.goalSync.terminalMu.Unlock()
	if !ok {
		return codexGoalTerminalRecord{}, false
	}
	incarnation := codexGoalIncarnation(row)
	if rec.Incarnation != "" && incarnation != "" && rec.Incarnation != incarnation {
		s.mutateCodexGoalTerminalDoc(ctx, func(d codexGoalTerminalDoc) bool {
			cur, ok := d[key]
			if !ok || cur.Incarnation != rec.Incarnation {
				return false
			}
			delete(d, key)
			return true
		})
		return codexGoalTerminalRecord{}, false
	}
	return rec, true
}

// rememberCodexGoalTerminalFailure records a terminal failure and returns whether this is the first
// alertable episode for the session (new record or a changed terminal class).
func (s *Service) rememberCodexGoalTerminalFailure(ctx context.Context, ref SessionRef, code assistantwire.GoalSyncErrorCode, detail, generation, incarnation string) bool {
	alert := false
	s.mutateCodexGoalTerminalDoc(ctx, func(doc codexGoalTerminalDoc) bool {
		key := codexGoalTerminalDocKey(ref)
		cur, ok := doc[key]
		if ok && cur.Code == code && cur.Alerted {
			cur.Detail = detail
			cur.Generation = generation
			doc[key] = cur
			return true
		}
		doc[key] = codexGoalTerminalRecord{
			Code:        code,
			Detail:      detail,
			Generation:  generation,
			Incarnation: incarnation,
			At:          time.Now().UTC(),
			Alerted:     true,
		}
		alert = true
		return true
	})
	return alert
}

// clearCodexGoalTerminalSuppression drops the record for a session after evidence it is usable
// again (a successful sync or a new task turn).
func (s *Service) clearCodexGoalTerminalSuppression(ctx context.Context, ref SessionRef) {
	s.mutateCodexGoalTerminalDoc(ctx, func(doc codexGoalTerminalDoc) bool {
		key := codexGoalTerminalDocKey(ref)
		if _, ok := doc[key]; !ok {
			return false
		}
		delete(doc, key)
		return true
	})
}

// classifyCodexGoalFailureCode derives a terminal code from a wire reply or an error that reached
// the manager without a node-coded reply (older nodes or manager-side call errors). Manager-side
// transport/timeout errors stay transient.
func classifyCodexGoalFailureCode(reply assistantwire.GoalSyncReply, callErr error) assistantwire.GoalSyncErrorCode {
	if reply.Code != "" {
		return reply.Code
	}
	if callErr != nil {
		return classifyCodexGoalErrorText(callErr.Error())
	}
	return classifyCodexGoalErrorText(string(reply.Error))
}

func classifyCodexGoalErrorText(msg string) assistantwire.GoalSyncErrorCode {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "terminal finished"), strings.Contains(msg, "终端已经结束"), strings.Contains(msg, "终端已结束"): // i18n-ignore: the runtime's own error text, matched as it arrives
		return assistantwire.GoalSyncErrorTerminalFinished
	case strings.Contains(lower, "no goal exists"):
		return assistantwire.GoalSyncErrorNoGoal
	case strings.Contains(lower, "not found") && strings.Contains(lower, "thread"):
		// The thread id may sit between "thread" and "not found".
		return assistantwire.GoalSyncErrorThreadMissing
	default:
		return ""
	}
}
