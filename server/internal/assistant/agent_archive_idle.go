package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

func (svc *Service) idleCloseFenceFor(mid string, sessionIDs ...string) chan struct{} {
	canon := ""
	if mid != "" {
		canon = svc.canonical(mid)
	}
	return svc.idleCloseFences.For(canon, sessionIDs...)
}

func (svc *Service) idleCloseFenceForSessions(sessions [][2]string) chan struct{} {
	if len(sessions) == 0 {
		return nil
	}
	canonPairs := make([][2]string, 0, len(sessions))
	for _, ref := range sessions {
		if ref[1] == "" {
			continue
		}
		mid := ref[0]
		if mid != "" {
			mid = svc.canonical(mid)
		}
		canonPairs = append(canonPairs, [2]string{mid, ref[1]})
	}
	return svc.idleCloseFences.ForSessions(canonPairs)
}

func (svc *Service) idleCloseFenceActive(mid, sid string) bool {
	return svc.idleCloseFenceFor(mid, sid) != nil
}

func (svc *Service) waitIdleCloseFence(ctx context.Context, mid string, sessionIDs ...string) error {
	canon := ""
	if mid != "" {
		canon = svc.canonical(mid)
	}
	return svc.idleCloseFences.Wait(ctx, canon, sessionIDs...)
}

func (svc *Service) lockTodoWritingWithIdleFence(ctx context.Context, mid string, sessionIDs ...string) error {
	for {
		svc.todos.writing.Lock()
		if ch := svc.idleCloseFenceFor(mid, sessionIDs...); ch != nil {
			svc.todos.writing.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}

func (svc *Service) lockTodoWritingForSessions(ctx context.Context, sessions [][2]string) error {
	for {
		svc.todos.writing.Lock()
		if ch := svc.idleCloseFenceForSessions(sessions); ch != nil {
			svc.todos.writing.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}

func todoProtectedSessions(t Todo, nextResp *db.TodoResponsible) [][2]string {
	var out [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && a.SessionID != "" {
			out = append(out, [2]string{a.MachineID, a.SessionID})
		}
	}
	if t.Responsible != nil && t.Responsible.Kind == db.ResponsibleSession && t.Responsible.SessionID != "" {
		out = append(out, [2]string{t.Responsible.MachineID, t.Responsible.SessionID})
	}
	if nextResp != nil && nextResp.Kind == db.ResponsibleSession && nextResp.SessionID != "" {
		out = append(out, [2]string{nextResp.MachineID, nextResp.SessionID})
	}
	return out
}

// The task side alone serializes a final link check with fence installation.
// The returned release owns a fence only. No task lock crosses the port.
func (s *Service) reserveIdleClose(mid string, ids []string) (func(), string, bool) {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	return s.acquireIdleCloseFenceLocked(mid, ids)
}

func (s *Service) checkOpenForArchive(mid string, ids []string) string {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	return s.idleArchives().OpenReason(mid, ids)
}

func (svc *Service) acquireIdleCloseFenceLocked(mid string, candidates []string) (func(), string, bool) {
	if msg := svc.idleArchives().OpenReason(mid, candidates); msg != "" {
		return nil, msg, false
	}
	canon := svc.canonical(mid)
	keys := make([][2]string, 0, len(candidates))
	for _, id := range candidates {
		if id != "" {
			keys = append(keys, [2]string{canon, id})
		}
	}
	return svc.idleCloseFences.Acquire(keys), "", true
}
