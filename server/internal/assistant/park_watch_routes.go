package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type watchControlAdapter struct {
	s  *Service
	st parkWatchStore
}

func (a watchControlAdapter) Lang(ctx context.Context) i18n.Lang  { return a.s.lang(ctx) }
func (a watchControlAdapter) IsFull(r *http.Request) bool         { return fullRole(r) }
func (a watchControlAdapter) LoadTodos(ctx context.Context) error { return a.s.ensureTodosLoaded(ctx) }
func (a watchControlAdapter) HasStore() bool                      { return a.st != nil }
func (a watchControlAdapter) Logf(f string, args ...any)          { a.s.logf(f, args...) }
func (a watchControlAdapter) StartSweep(c context.Context, t time.Time) {
	a.s.startParkWatchSweep(c, t)
}
func (a watchControlAdapter) LookupWatch(id string, parkAt time.Time) (string, *db.ParkWatchCondition, time.Time, bool) {
	t, ok := a.s.book().Now(id)
	p := t.ActiveWatch(parkAt)
	if !ok || p == nil {
		return "", nil, time.Time{}, false
	}
	return t.ID, p.Evidence.Watch, p.Until, true
}
func (a watchControlAdapter) AuthorizeCheck(ctx context.Context, id string, parkAt time.Time, w *db.ParkWatchCondition) (bool, string, string, error) {
	t, ok := a.s.book().Now(id)
	p := t.Supervision.Parking()
	if !ok || p == nil || !p.At.Equal(parkAt) {
		return false, "", "watch_inactive", nil
	}
	watch := *w
	watch.Risk, _ = parkwatch.FileRisk(watch.Command, a.s.repositoryConfig)
	allowed, reason, err := a.s.authorizeParkWatchExecution(ctx, a.st, t, p, &watch)
	return allowed, watch.Risk, reason, err
}
func (a watchControlAdapter) PutWatch(ctx context.Context, row db.ParkWatchRow) error {
	return a.st.PutParkWatch(ctx, row)
}
func (a watchControlAdapter) StopWatch(ctx context.Context, id string, parkAt, now time.Time) (bool, error) {
	stop, err := a.s.book().StopWatch(ctx, id, parkAt, now, a.st, a.s.supervisionDB(), a.s.todoDB() != nil)
	if err != nil {
		return false, err
	}
	a.s.ledgerCommitEffects(ctx, id, stop.Ledger)
	a.s.notifyLedgerProgress(stop.Ledger.Progress())
	if stop.CancelledWait {
		a.s.startAgentWaitSweep(ctx, time.Now())
	}
	if stop.JobErr != nil {
		a.s.logf("task %s: stop watch job: %v", id, stop.JobErr)
	}
	return stop.Active, nil
}
func (a watchControlAdapter) CheckWatch(ctx context.Context, id string, parkAt, now time.Time) (bool, error) {
	return a.st.ControlParkWatch(ctx, id, parkAt, false, now)
}

func (s *Service) parkWatchRoutes() {
	for _, action := range []string{"check", "stop"} {
		taskRoutesOf(s).HandleWave0S1("POST /api/v1/todos/{id}/watch/"+action, func(w http.ResponseWriter, r *http.Request) {
			st, _ := s.store().(parkWatchStore)
			routinecheck.ServeWatchControl(w, r, action, watchControlAdapter{s: s, st: st})
		})
	}
}
