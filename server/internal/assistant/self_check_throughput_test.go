//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/selfcheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devices/usagestore"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type throughputUsageSample struct {
	At         time.Time
	Machine    string
	Agent      string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// selfCheckThroughputTestStore simulates Postgres UsageSpans (width_bucket semantics),
// WorkEventsBetween, NorthStarCards, and ConfirmationCounts in memory while counting query calls.
type selfCheckThroughputTestStore struct {
	*selfCheckTestStore
	usageRows       []throughputUsageSample
	usageMachineErr error
	usageAgentErr   error
	workEvents      []db.WorkEvent
	workEventsErr   error

	usageCalls      atomic.Int32
	workEventCalls  atomic.Int32
	northStarCalls  atomic.Int32
	lastUsageBounds []time.Time
}

func (s *selfCheckThroughputTestStore) NorthStarCards(ctx context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	s.northStarCalls.Add(1)
	return s.selfCheckTestStore.NorthStarCards(ctx, since, until)
}

func (s *selfCheckThroughputTestStore) UsageSpans(_ context.Context, bounds []time.Time, by usagestore.UsageBy) ([]usagestore.UsageSpan, error) {
	s.usageCalls.Add(1)
	if by == usagestore.UsageByMachine {
		s.lastUsageBounds = slices.Clone(bounds)
	}
	if by == usagestore.UsageByMachine && s.usageMachineErr != nil {
		return nil, s.usageMachineErr
	}
	if by == usagestore.UsageByAgent && s.usageAgentErr != nil {
		return nil, s.usageAgentErr
	}
	if len(bounds) < 2 {
		return nil, nil
	}
	type key struct {
		span           int
		machine, agent string
	}
	agg := map[key]*usagestore.UsageSpan{}
	start, end := bounds[0], bounds[len(bounds)-1]
	for _, r := range s.usageRows {
		if r.At.Before(start) || !r.At.Before(end) {
			continue
		}
		// Match Postgres width_bucket(ts, bounds) - 1 over strictly increasing bounds.
		idx := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(r.At) }) - 1
		if idx < 0 || idx >= len(bounds)-1 {
			continue
		}
		k := key{span: idx}
		if by == usagestore.UsageByMachine {
			k.machine = r.Machine
		} else if by == usagestore.UsageByAgent {
			k.agent = r.Agent
		}
		sp := agg[k]
		if sp == nil {
			sp = &usagestore.UsageSpan{Span: idx, Machine: wireids.MachineID(k.machine), Agent: k.agent}
			agg[k] = sp
		}
		sp.Input += r.Input
		sp.CacheWrite += r.CacheWrite
		sp.CacheRead += r.CacheRead
		sp.Output += r.Output
		sp.Requests += r.Requests
	}
	out := make([]usagestore.UsageSpan, 0, len(agg))
	for _, sp := range agg {
		out = append(out, *sp)
	}
	slices.SortFunc(out, func(a, b usagestore.UsageSpan) int {
		return cmp.Or(cmp.Compare(a.Span, b.Span), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Agent, b.Agent))
	})
	return out, nil
}

func (s *selfCheckThroughputTestStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	s.workEventCalls.Add(1)
	if s.workEventsErr != nil {
		return nil, s.workEventsErr
	}
	out := []db.WorkEvent{}
	for _, e := range s.workEvents {
		if e.At.Before(since) || e.At.After(until) {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	return out, nil
}

type selfCheckThroughputDevices struct {
	*fakeDevices
	machines []devices.Summary
	sessions map[string][]proto.Session
	shown    map[string]devices.Shown
}

func (d *selfCheckThroughputDevices) List() []devices.Summary {
	return d.machines
}

func (d *selfCheckThroughputDevices) Summary(id string) (devices.Summary, bool) {
	for _, m := range d.machines {
		if m.ID == id {
			return m, true
		}
	}
	return devices.Summary{}, false
}

func (d *selfCheckThroughputDevices) Shown(id string) (devices.Shown, bool) {
	if sh, ok := d.shown[id]; ok {
		return sh, true
	}
	if _, ok := d.Summary(id); ok {
		return devices.Shown{Listed: true}, true
	}
	return devices.Shown{}, false
}

func (d *selfCheckThroughputDevices) Sessions(id string) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	return slices.Clone(list), true
}

func (d *selfCheckThroughputDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

type selfCheckHiddenDirs struct {
	rules map[string][]proto.HiddenAgentDir
	homes map[string]string
}

func (h *selfCheckHiddenDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	return h.rules[id], h.homes[id], nil
}

func (h *selfCheckHiddenDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	next, err := edit(h.rules[id])
	if err != nil {
		return nil, err
	}
	if h.rules == nil {
		h.rules = map[string][]proto.HiddenAgentDir{}
	}
	h.rules[id] = next
	return next, nil
}

func approxEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

func TestSelfCheckThroughputSweepLinePeakConcurrency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	win24h := now.Add(-24 * time.Hour)

	// Subtest 1: Pure sweep-line edge cases (back-to-back timestamps, overlaps, clipping).
	t.Run("sweep-line exact timestamp ordering and clipping", func(t *testing.T) {
		t0 := now.Add(-4 * time.Hour)
		t1 := now.Add(-3 * time.Hour)
		t2 := now.Add(-2 * time.Hour)
		// Back-to-back touching intervals [t0, t1) and [t1, t2) MUST yield peak 1 (never 2!).
		touching := []selfcheck.WorkerInterval{selfcheck.NewWorkerInterval(t0, t1), selfcheck.NewWorkerInterval(t1, t2)}
		if got := selfcheck.PeakConcurrentIntervals(touching, win24h, now); got != 1 {
			t.Fatalf("touching intervals peak = %d, want 1", got)
		}
		// Overlapping intervals + cross-window start clipped to win24h:
		//   w1: [win24h - 30m, win24h + 20m) -> clipped [win24h, win24h + 20m)
		//   w2: [win24h + 5m,  win24h + 25m)
		//   w3: [win24h + 10m, win24h + 15m)
		//   w4: [win24h - 2h,  win24h)       -> ends right at win24h, strictly excluded!
		ivs := []selfcheck.WorkerInterval{
			selfcheck.NewWorkerInterval(win24h.Add(-30*time.Minute), win24h.Add(20*time.Minute)),
			selfcheck.NewWorkerInterval(win24h.Add(5*time.Minute), win24h.Add(25*time.Minute)),
			selfcheck.NewWorkerInterval(win24h.Add(10*time.Minute), win24h.Add(15*time.Minute)),
			selfcheck.NewWorkerInterval(win24h.Add(-2*time.Hour), win24h),
		}
		if got := selfcheck.PeakConcurrentIntervals(ivs, win24h, now); got != 3 {
			t.Fatalf("clipped overlapping peak = %d, want 3", got)
		}
	})

	// Subtest 2: P1-3 regression — 5-day-old orphan starts followed by late triaged/withdrawn/liveWorkers
	// MUST be capped at selfCheckWorkerOpenCap and NEVER fabricate multi-day overlaps into the 24h peak!
	t.Run("multi-day orphan starts capped on triaged withdrawn and liveWorkers", func(t *testing.T) {
		fiveDaysAgo := now.Add(-5 * 24 * time.Hour)
		events := []db.WorkEvent{
			// Orphan A: resumed 5d ago, closed by late triaged 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo, MachineID: "m1", SessionID: "orphan-triaged", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-triaged", Kind: "triaged"},
			// Orphan B: resumed 5d ago, closed by late withdrawn(gone) 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo.Add(4 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			// Orphan C: resumed 5d ago, unclosed, AND session happens to be live working right now ->
			// old start capped to [5d ago + 8h, 5d ago + 10h], MUST NOT stretch across 5 days to overlap 12h-ago worker!
			{At: fiveDaysAgo.Add(8 * time.Hour), MachineID: "m1", SessionID: "orphan-live-again", Kind: "resumed"},
			// Single real 24h worker running 12h ago (no overlap with anything else) -> 24h peak MUST be 1, NOT 4!
			{At: now.Add(-12 * time.Hour), MachineID: "m2", SessionID: "real-24h", Kind: "resumed"},
			{At: now.Add(-11*time.Hour - 30*time.Minute), MachineID: "m2", SessionID: "real-24h", Kind: "triaged"},
		}
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "orphan-live-again", Status: proto.StatusWorking, Cwd: "/work/repo"}},
			},
		}
		s := newServiceOnOpts(t, newFakeHub().withMachine(), st, Options{Devices: devs})
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.CurrentActiveWorkers != 1 {
			t.Fatalf("current_active_workers = %d, want 1", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 1 {
			t.Fatalf("orphan multi-day intervals leaked into 24h peak: got %d, want 1", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 1 {
			t.Fatalf("non-overlapping capped 7d intervals inflated 7d peak: got %d, want 1", tp.PeakConcurrentWorkers7d)
		}
	})

	// Subtest 3: End-to-end session_work_events + P1-2 decorated listedSessions filtering
	// (HiddenByDirectory, StateNeedsYou pending card, background_supervisor, assistant, offline & unlisted machines).
	t.Run("work events + samples + decorated reachable live workers", func(t *testing.T) {
		events := []db.WorkEvent{
			// 3 days ago: 4 overlapping workers in 7d window -> 7d peak = 4!
			{At: now.Add(-72 * time.Hour), MachineID: "m1", SessionID: "w7-1", Kind: "resumed"},
			{At: now.Add(-72*time.Hour + 5*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "continued"},
			{At: now.Add(-72*time.Hour + 10*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "woke"},
			{At: now.Add(-72*time.Hour + 12*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "limit_continued"},
			{At: now.Add(-72*time.Hour + 20*time.Minute), MachineID: "m1", SessionID: "w7-1", Kind: "triaged"},
			{At: now.Add(-72*time.Hour + 25*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "failed"},
			{At: now.Add(-72*time.Hour + 30*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			{At: now.Add(-72*time.Hour + 35*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "triaged"},
			// Cross-24h boundary worker: starts 30m before win24h, ends 15m after win24h -> active at win24h..win24h+15m!
			{At: win24h.Add(-30 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "resumed"},
			// Duplicate start (woke + resumed 2s apart) for same session MUST NOT double-count itself!
			{At: win24h.Add(5 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "woke"},
			{At: win24h.Add(5*time.Minute + 2*time.Second), MachineID: "m1", SessionID: "cross-2", Kind: "resumed"},
			{At: win24h.Add(15 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "triaged"},
			{At: win24h.Add(20 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "triaged"},
			// Recent unclosed active session (20m ago) -> extends to now!
			{At: now.Add(-20 * time.Minute), MachineID: "m2", SessionID: "recent-open", Kind: "resumed"},
			// 5-minute periodic sample in 24h showing 3 working sessions -> raises 24h peak to 3!
			{At: now.Add(-6 * time.Hour), Kind: "sample", Detail: map[string]any{proto.StateWorking: float64(3), proto.StateUnread: float64(5)}},
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		// Configure bg-sup-1 as background supervisor on m1 so decorateInventory marks it Assistant=true.
		if err := st.PutSetting(ctx, settingsKey, Settings{
			MachineID:                     "m1",
			BackgroundSupervisor:          "bg-sup-1",
			BackgroundSupervisorMachineID: "m1",
		}); err != nil {
			t.Fatal(err)
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines: []devices.Summary{
				{ID: "m1", Name: "Box 1", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m2", Name: "Box 2", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m-offline", Name: "Offline Box", Home: "/home/dev", Online: false, Reachable: false},
				{ID: "m-unlisted", Name: "Unlisted Box", Home: "/home/dev", Online: true, Reachable: true},
			},
			shown: map[string]devices.Shown{
				"m1":         {Listed: true},
				"m2":         {Listed: true},
				"m-offline":  {Listed: true},
				"m-unlisted": {Listed: false},
			},
			sessions: map[string][]proto.Session{
				"m1": {
					// Real active worker -> COUNTED!
					{SessionID: "worker-active-1", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Working status BUT has a pending approval card in s.fleet.interactions -> decorated StateNeedsYou, EXCLUDED!
					{SessionID: "worker-stuck-card", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Inside hidden directory rule -> HiddenByDirectory() == true after listedSessions, EXCLUDED!
					{SessionID: "worker-hidden-dir", Status: proto.StatusWorking, Cwd: "/work/hidden-proj"},
					// Background supervisor -> decorated Assistant == true via backgroundMatcher, EXCLUDED!
					{SessionID: "bg-sup-1", Status: proto.StatusWorking, Cwd: "/work/other"},
					// Main assistant in assistant directory -> decorated Assistant == true, EXCLUDED!
					{SessionID: "main-chat", Status: proto.StatusWorking, Cwd: "/home/dev/.persona/assistant"},
					// Offline session -> EXCLUDED!
					{SessionID: "offline-1", Status: proto.StatusOffline, Cwd: "/work/app"},
				},
				"m2": {
					// Real active worker on second reachable machine -> COUNTED!
					{SessionID: "worker-active-2", Status: proto.StatusWorking, Cwd: "/work/service"},
				},
				"m-offline": {
					// Unreachable machine stale working session -> EXCLUDED!
					{SessionID: "stale-offline-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
				"m-unlisted": {
					// Reachable machine whose sessions are not listed yet -> EXCLUDED!
					{SessionID: "unlisted-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
			},
		}
		hidden := &selfCheckHiddenDirs{
			rules: map[string][]proto.HiddenAgentDir{
				"m1": {{Pattern: "/work/hidden-proj", Enabled: true, Action: proto.AgentDirHide}},
			},
			homes: map[string]string{"m1": "/home/dev"},
		}
		s := newServiceOnOpts(t, newFakeHub().withMachine(), st, Options{Devices: devs, AgentDirs: hidden})
		// Inject a live pending interaction for worker-stuck-card so decorateInventory transitions it to StateNeedsYou.
		pendCard(s, cardbooktest.Card{
			Ix: proto.Interaction{ID: "ix-stuck-1", MachineID: "m1", SessionID: "worker-stuck-card", Kind: proto.IxPermission},
		})

		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.WorkersUnknown {
			t.Fatalf("expected WorkersUnknown == false, got %+v", tp)
		}
		if tp.CurrentActiveWorkers != 2 {
			t.Fatalf("current_active_workers = %d, want 2 (only worker-active-1 + worker-active-2)", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 3 {
			t.Fatalf("peak_concurrent_workers_24h = %d, want 3", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 4 {
			t.Fatalf("peak_concurrent_workers_7d = %d, want 4", tp.PeakConcurrentWorkers7d)
		}
	})
}

func TestSelfCheckThroughputFailOpenPrivacyAndHTTP200(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	t.Run("nil store and bare memStore return 200 with Throughput nil", func(t *testing.T) {
		for name, st := range map[string]Store{"nil": nil, "memStore": &memStore{}} {
			t.Run(name, func(t *testing.T) {
				s := newServiceOn(t, newFakeHub().withMachine(), st)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
				}
				var got assistantwire.SelfCheckReport
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if got.Throughput != nil {
					t.Fatalf("expected nil Throughput when no sources available, got %+v", got.Throughput)
				}
			})
		}
	})

	// P1-1 regression: even with production non-nil Devices configured, total DB failure MUST fail-open
	// to Throughput == nil, and work-events-only DB failure MUST set WorkersUnknown == true (never masked by live Devices).
	t.Run("production non-nil Devices does not mask work-events or total DB failures", func(t *testing.T) {
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "live-1", Status: proto.StatusWorking, Cwd: "/work/app"}},
			},
		}

		// Case A: All DB sub-sources fail while Devices is non-nil -> HTTP 200 with Throughput == nil.
		stAllErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore:   &memStore{},
				nsErr:      errors.New("cards query timeout"),
				confirmErr: errors.New("confirm query timeout"),
			},
			usageMachineErr: errors.New("usage query timeout"),
			usageAgentErr:   errors.New("agent usage timeout"),
			workEventsErr:   errors.New("work events timeout"),
		}
		sAllErr := newServiceOnOpts(t, newFakeHub().withMachine(), stAllErr, Options{Devices: devs})
		w := httptest.NewRecorder()
		sAllErr.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		var got assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Throughput != nil {
			t.Fatalf("expected nil Throughput on total DB failure with non-nil Devices, got %+v", got.Throughput)
		}

		// Case B: Only WorkEventsBetween fails while Devices is non-nil -> WorkersUnknown MUST be true and peaks 0!
		in24h := now.Add(-1 * time.Hour)
		stWorkErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 500, Requests: 5}},
			workEventsErr:      errors.New("session_work_events timeout"),
		}
		sWorkErr := newServiceOnOpts(t, newFakeHub().withMachine(), stWorkErr, Options{Devices: devs})
		rep := sWorkErr.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput when usage & interventions succeeded")
		}
		if !tp.WorkersUnknown {
			t.Fatalf("WorkersUnknown must be true when WorkEventsBetween fails even with non-nil Devices: %+v", tp)
		}
		if tp.CurrentActiveWorkers != 1 || tp.PeakConcurrentWorkers24h != 0 || tp.PeakConcurrentWorkers7d != 0 {
			t.Fatalf("expected live=1 and unknown historical peaks=0/0, got %+v", tp)
		}
	})

	// P2-2 regression: UsageByAgent failure MUST mark UsageUnknown == true while retaining machine totals.
	t.Run("partial UsageByAgent error sets UsageUnknown true while preserving machine totals", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageRows:     []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 1000, Requests: 1000}},
			usageAgentErr: errors.New("agent span query failed"),
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("expected UsageUnknown=true on UsageByAgent error, got %+v", tp)
		}
		if tp.TotalTokens24h != 1000 || len(tp.ByMachine) != 1 || len(tp.ByEngine) != 0 || !approxEqual(tp.InterventionsPer1kTurns24h, 1.0, 1e-9) {
			t.Fatalf("unexpected partial UsageByAgent fallback: %+v", tp)
		}
	})

	t.Run("partial usage error keeps worker and intervention metrics", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageMachineErr: errors.New("usage table busy"),
			workEvents: []db.WorkEvent{
				{At: in24h, Kind: "sample", Detail: map[string]any{proto.StateWorking: 2}},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("unexpected partial fail-open state: %+v", tp)
		}
		if tp.PeakConcurrentWorkers24h != 2 || tp.HumanInterventions24h != 1 || tp.InterventionsPer1kTurns24h != 0 {
			t.Fatalf("partial metrics mismatch: %+v", tp)
		}
	})

	t.Run("cancelled context fails open immediately", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: now.Add(-time.Hour), Machine: "m1", Agent: "claude", Input: 100, Requests: 1}},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		if tp := s.selfCheck().AtOpts(cctx, now, time.UTC, i18n.En, 24, true).Throughput; tp != nil {
			t.Fatalf("expected nil Throughput on canceled ctx, got %+v", tp)
		}
	})

	// P2-1 regression: quiet daily digest and briefing lines skip 7d throughput DB queries completely.
	t.Run("selfCheckReportText and selfCheckBriefLines skip throughput queries", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &recent}},
			},
			usageRows: []throughputUsageSample{{At: recent, Machine: "box-1", Agent: "claude", Input: 5000, Requests: 50}},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		_ = s.selfCheck().ReportText(ctx, now)
		_ = s.selfCheck().BriefLines(ctx, i18n.En, now, time.UTC)
		if got := st.usageCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d UsageSpans queries, want 0", got)
		}
		if got := st.workEventCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d WorkEventsBetween queries, want 0", got)
		}
	})

	t.Run("privacy and zero pollution of Actionable and quiet digest", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{
						ID:               "a1",
						Kind:             proto.IxPermission,
						ToolName:         "message_send",
						Cwd:              "/Users/private/secret-health-repo",
						SessionTitle:     "Confidential Medical Lab Results",
						AutoAuthorizedAt: &recent,
					},
				},
			},
			usageRows: []throughputUsageSample{
				{At: recent, Machine: "box-1", Agent: "claude", Input: 5000000, Output: 1000000, Requests: 500},
			},
			workEvents: []db.WorkEvent{
				{At: recent, Kind: "sample", Detail: map[string]any{proto.StateWorking: 6}},
			},
		}
		s := newServiceOn(t, newFakeHub().withMachine(), st)
		rep := s.selfCheck().At(ctx, now, time.UTC, i18n.En, 24)
		if rep.Actionable() {
			t.Fatalf("healthy day with high throughput must NOT be actionable: recs=%+v", rep.Recommendations)
		}
		if text := s.selfCheck().ReportText(ctx, now); text != "" {
			t.Fatalf("quiet daily digest must stay empty on healthy day, got:\n%s", text)
		}
		raw, err := json.Marshal(rep.Throughput)
		if err != nil {
			t.Fatalf("marshal throughput: %v", err)
		}
		sraw := string(raw)
		for _, forbidden := range []string{"secret-health-repo", "Confidential Medical", "Lab Results", "/Users/"} {
			if strings.Contains(sraw, forbidden) {
				t.Fatalf("throughput payload leaked private string %q: %s", forbidden, sraw)
			}
		}
	})
}
