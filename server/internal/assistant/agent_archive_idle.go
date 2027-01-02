package assistant

import "context"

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

// reserveIdleClose lets the task book check the links a last time and install the fence in one write. The returned release
// owns a fence only. No task lock crosses the port.
func (s *Service) reserveIdleClose(mid string, ids []string) (func(), string, bool) {
	return s.book().ReserveIdleClose(mid, ids, s.canonical, &s.idleCloseFences)
}

func (s *Service) checkOpenForArchive(mid string, ids []string) string {
	return s.book().ArchiveConflict(mid, ids, s.canonical)
}
