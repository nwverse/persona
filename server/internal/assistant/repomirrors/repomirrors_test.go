package repomirrors

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/wireids"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type fakeHost struct {
	*platformtest.FakeBase
}

func (fakeHost) ManagerIdentity() string { return "manager-test" }

func (fakeHost) MirrorSource(_ context.Context, repo string) (repository.Identity, string, error) {
	url := "https://github.com/example/" + repo
	id, err := repository.Parse(url, "")
	return id, url, err
}

func (fakeHost) WriteRepositoryError(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusNotFound)
}

type routePorts struct {
	mux *http.ServeMux
	t   *testing.T
}

func (p routePorts) Install(r seam.Route) { r.Accept(p) }
func (p routePorts) VisitRoute(pattern string, serve http.HandlerFunc) {
	p.mux.HandleFunc(pattern, serve)
}
func (p routePorts) Full(r *http.Request) bool                   { return requestrole.Full(r) }
func (p routePorts) Write(w http.ResponseWriter, err, bad error) { http.Error(w, bad.Error(), 400) }
func (p routePorts) Report(_ *http.Request, d defect.Defect)     { p.t.Errorf("route defect: %v", d) }

func mirrorMux(t *testing.T, c *Component) *http.ServeMux {
	mux := http.NewServeMux()
	p := routePorts{mux: mux, t: t}
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(c)
	reg.Seal()
	return mux
}

func mirrorRequest(h http.Handler, role, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistantwire.RoleHeader, role)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func newTestHost(t *testing.T, st *memRepoMirrorStore) fakeHost {
	base := platformtest.NewBase(t)
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "dev1", Online: true})
	return fakeHost{base}
}

type memRepoMirrorStore struct {
	platformtest.MemStore
	mmu           sync.Mutex
	mirrors       map[string]repository.RepoMirrorRecord
	enrollmentErr error
}

func newMemRepoMirrorStore() *memRepoMirrorStore {
	return &memRepoMirrorStore{
		mirrors: map[string]repository.RepoMirrorRecord{},
	}
}

func mirrorKey(machineID, repoID string) string { return machineID + "\x00" + repoID }

func (m *memRepoMirrorStore) RepoMirror(_ context.Context, machineID, repoID string) (*repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	rec, ok := m.mirrors[mirrorKey(machineID, repoID)]
	if !ok {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

func (m *memRepoMirrorStore) ListRepoMirrors(_ context.Context, machineID, repoID string) ([]repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	out := []repository.RepoMirrorRecord{}
	for _, rec := range m.mirrors {
		if machineID != "" && rec.MachineID.String() != machineID {
			continue
		}
		if repoID != "" && string(rec.RepoID) != repoID {
			continue
		}
		out = append(out, rec)
	}
	slices.SortFunc(out, func(a, b repository.RepoMirrorRecord) int {
		if a.MachineID != b.MachineID {
			return strings.Compare(a.MachineID.String(), b.MachineID.String())
		}
		return strings.Compare(string(a.RepoID), string(b.RepoID))
	})
	return out, nil
}

func (m *memRepoMirrorStore) CreateOnDemandRepoMirror(_ context.Context, machineID, repoID string, policy repository.RepoMirrorDefaultPolicy, now time.Time) (*repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	if m.enrollmentErr != nil {
		return nil, m.enrollmentErr
	}
	key := mirrorKey(machineID, repoID)
	rec, ok := m.mirrors[key]
	if !ok {
		rec = repository.RepoMirrorRecord{
			MachineID:           wireids.MachineID(machineID),
			RepoID:              repository.RepositoryID(repoID),
			Enabled:             true,
			AutoSync:            policy.Mode == repository.RepoMirrorAutoSync,
			SyncIntervalMinutes: policy.SyncIntervalMinutes,
			UpdatedAt:           now,
		}
		if rec.AutoSync {
			rec.NextSyncAt = now.Add(time.Duration(policy.SyncIntervalMinutes) * time.Minute)
		}
		m.mirrors[key] = rec
	}
	return &rec, nil
}

func (m *memRepoMirrorStore) ListDueAutoSyncRepoMirrors(_ context.Context, now time.Time) ([]repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	out := []repository.RepoMirrorRecord{}
	for _, rec := range m.mirrors {
		if !rec.Enabled || !rec.AutoSync {
			continue
		}
		if rec.NextSyncAt.IsZero() || !rec.NextSyncAt.After(now) {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (m *memRepoMirrorStore) UpsertRepoMirrorConfig(_ context.Context, cfg repository.RepoMirrorRecord) (repository.RepoMirrorRecord, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	key := mirrorKey(cfg.MachineID.String(), string(cfg.RepoID))
	existing, ok := m.mirrors[key]
	if ok {
		existing.Enabled = cfg.Enabled
		existing.AutoSync = cfg.AutoSync
		existing.ManualOnly = cfg.ManualOnly
		existing.SyncIntervalMinutes = cfg.SyncIntervalMinutes
		existing.NextSyncAt = cfg.NextSyncAt
		if !cfg.Enabled || !cfg.AutoSync {
			existing.ConsecutiveFailures = 0
		}
		existing.UpdatedAt = nextVersion(cfg.UpdatedAt, existing.UpdatedAt)
		m.mirrors[key] = existing
		return existing, nil
	}
	m.mirrors[key] = cfg
	return cfg, nil
}

func (m *memRepoMirrorStore) SaveRepoMirrorSyncResult(_ context.Context, machineID, repoID string, res repository.RepoMirrorSyncUpdate) error {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	key := mirrorKey(machineID, repoID)
	rec, ok := m.mirrors[key]
	if !ok || !rec.Enabled || !rec.UpdatedAt.Equal(res.ExpectedUpdatedAt) {
		return nil
	}
	if res.LastSyncedAt != nil {
		rec.LastSyncedAt = res.LastSyncedAt.UTC()
	}
	if res.LastHeadCommit != "" {
		rec.LastHeadCommit = res.LastHeadCommit
	}
	if res.LastDefaultRef != "" {
		rec.LastDefaultRef = res.LastDefaultRef
	}
	rec.LastError = res.LastError
	if res.HasDiskBytes {
		rec.DiskBytes = res.DiskBytes
	}
	rec.ConsecutiveFailures = res.ConsecutiveFailures
	rec.NextSyncAt = time.Time{}
	if res.NextSyncAt != nil {
		rec.NextSyncAt = *res.NextSyncAt
	}
	rec.UpdatedAt = nextVersion(res.UpdatedAt, rec.UpdatedAt)
	m.mirrors[key] = rec
	return nil
}

func (m *memRepoMirrorStore) DeleteRepoMirror(_ context.Context, machineID, repoID string) error {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	delete(m.mirrors, mirrorKey(machineID, repoID))
	return nil
}

func (m *memRepoMirrorStore) DisableRepoMirror(_ context.Context, machineID, repoID string, now time.Time) error {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	key := mirrorKey(machineID, repoID)
	old := m.mirrors[key]
	interval, _ := repository.NormalizeMirrorSyncIntervalMinutes(old.SyncIntervalMinutes)
	m.mirrors[key] = repository.RepoMirrorRecord{
		MachineID: wireids.MachineID(machineID), RepoID: repository.RepositoryID(repoID),
		SyncIntervalMinutes: interval, UpdatedAt: nextVersion(now, old.UpdatedAt),
	}
	return nil
}

func nextVersion(now, old time.Time) time.Time {
	if !now.After(old) {
		return old.Add(time.Microsecond)
	}
	return now
}

func TestRepoMirrorHTTPRoutesValidationAndLifecycle(t *testing.T) {
	st := newMemRepoMirrorStore()

	var ensureCalls, removeCalls int
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	host := newTestHost(t, st)
	host.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
		switch method {
		case repository.MethodRepoMirrorEnsure:
			ensureCalls++
			t0 := now
			return repository.MirrorInfo{
				RepoID:       "repo_web",
				Path:         "/home/example/.persona/repos/repo_web.git",
				Exists:       true,
				CloneURL:     "https://github.com/example/web",
				DefaultRef:   "refs/heads/main",
				HeadCommit:   strings.Repeat("a", 40),
				LastSyncedAt: t0,
				DiskBytes:    4096,
				Fetched:      true,
			}, nil
		case repository.MethodRepoMirrorRemove:
			removeCalls++
			return repository.MirrorRemoveResponse{RepoID: "repo_web", Removed: true, FreedBytes: 4096}, nil
		default:
			return nil, errors.New("unexpected method " + method)
		}
	})
	c := New(host)
	c.now = func() time.Time { return now }
	c.jitter = func(time.Duration) time.Duration { return 0 }

	mux := mirrorMux(t, c)

	// 1. Default unconfigured GET returns enabled=false, auto_sync=false.
	w := mirrorRequest(mux, "", http.MethodGet, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", "")
	if w.Code != 200 {
		t.Fatalf("GET default: %d %s", w.Code, w.Body)
	}
	var got struct{ Mirror repository.RepoMirrorRecord }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Mirror.Enabled || got.Mirror.AutoSync ||
		got.Mirror.MachineID != wireids.MachineID("dev1") || got.Mirror.RepoID != repository.RepositoryID("repo_web") {
		t.Fatalf("expected default disabled mirror: %+v (%v)", got, err)
	}

	// 2. Reject auto_sync=true when enabled=false, out-of-range interval, and read-only role.
	if w := mirrorRequest(mux, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":false,"auto_sync":true}`); w.Code != 400 {
		t.Fatalf("expected 400 for auto_sync without enabled, got %d %s", w.Code, w.Body)
	}
	if w := mirrorRequest(mux, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":true,"sync_interval_minutes":5}`); w.Code != 400 {
		t.Fatalf("expected 400 for interval < 15, got %d %s", w.Code, w.Body)
	}
	if w := mirrorRequest(mux, "read", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":false}`); w.Code != 403 {
		t.Fatalf("expected 403 for read-only role, got %d %s", w.Code, w.Body)
	}

	// 3. Enable mirror (auto_sync=false), reject malformed sync payloads, and run explicit sync.
	w = mirrorRequest(mux, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", `{"enabled":true,"auto_sync":false,"sync_interval_minutes":30}`)
	if w.Code != 200 {
		t.Fatalf("PUT enable: %d %s", w.Code, w.Body)
	}
	for _, badBody := range []string{
		`{"force":true} garbage`,
		`{"force":true}{}`,
		`{"force":true,"extra":1}`,
		`not-json`,
	} {
		if w := mirrorRequest(mux, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", badBody); w.Code != 400 || ensureCalls != 0 {
			t.Fatalf("POST sync bad body %q: code=%d calls=%d body=%s", badBody, w.Code, ensureCalls, w.Body)
		}
	}
	// Empty body is valid and triggers a normal TTL sync.
	if w := mirrorRequest(mux, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", ""); w.Code != 200 || ensureCalls != 1 {
		t.Fatalf("POST sync empty body: %d calls=%d %s", w.Code, ensureCalls, w.Body)
	}
	w = mirrorRequest(mux, "", http.MethodPost, "/api/v1/assistant/repositories/repo_web/mirrors/dev1/sync", `{"force":true}`)
	if w.Code != 200 || ensureCalls != 2 {
		t.Fatalf("POST sync: %d calls=%d %s", w.Code, ensureCalls, w.Body)
	}
	var synced struct {
		Mirror repository.RepoMirrorRecord
		Live   repository.MirrorInfo
	}
	if err := json.Unmarshal(w.Body.Bytes(), &synced); err != nil || synced.Mirror.LastHeadCommit != strings.Repeat("a", 40) || synced.Mirror.DiskBytes != 4096 {
		t.Fatalf("unexpected sync payload: %+v (%v)", synced, err)
	}

	// 4. List mirrors returns the configured row.
	w = mirrorRequest(mux, "", http.MethodGet, "/api/v1/assistant/repositories/mirrors?machine_id=dev1", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "repo_web") {
		t.Fatalf("GET list: %d %s", w.Code, w.Body)
	}

	// 5. Delete removes on Node and clears Manager persistence.
	w = mirrorRequest(mux, "", http.MethodDelete, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", "")
	if w.Code != 200 || removeCalls != 1 {
		t.Fatalf("DELETE: %d removeCalls=%d %s", w.Code, removeCalls, w.Body)
	}
	rec, _ := st.RepoMirror(t.Context(), "dev1", "repo_web")
	if rec != nil {
		t.Fatalf("expected persisted mirror deleted, got %+v", rec)
	}
}

func TestRepoMirrorPeriodicSyncZeroTrafficWhenDisabledAndBackoffOnFailure(t *testing.T) {
	st := newMemRepoMirrorStore()

	var ensureCalls int
	var failNext bool
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	host := newTestHost(t, st)
	host.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
		if method != repository.MethodRepoMirrorEnsure {
			return nil, errors.New("unexpected method")
		}
		ensureCalls++
		if failNext {
			return nil, errors.New("network timeout")
		}
		t0 := now
		return repository.MirrorInfo{
			RepoID:       "repo_web",
			Exists:       true,
			HeadCommit:   strings.Repeat("b", 40),
			DefaultRef:   "refs/heads/main",
			LastSyncedAt: t0,
			DiskBytes:    1024,
			Fetched:      true,
		}, nil
	})
	c := New(host)
	c.now = func() time.Time { return now }
	c.jitter = func(base time.Duration) time.Duration { return base / 10 } // deterministic +10% jitter

	// 1. Enabled mirror with auto_sync=false generates zero background RPCs.
	if _, err := st.UpsertRepoMirrorConfig(t.Context(), repository.RepoMirrorRecord{
		MachineID:           "dev1",
		RepoID:              "repo_web",
		Enabled:             true,
		AutoSync:            false,
		SyncIntervalMinutes: 30,
		UpdatedAt:           now,
	}); err != nil {
		t.Fatal(err)
	}
	if next := c.runRepoMirrorSyncPass(t.Context()); !next.IsZero() || ensureCalls != 0 {
		t.Fatalf("expected zero traffic when auto_sync=false: next=%v calls=%d", next, ensureCalls)
	}

	// 2. Enable auto_sync -> due immediately; fail twice to verify exponential backoff.
	dueNow := now
	if _, err := st.UpsertRepoMirrorConfig(t.Context(), repository.RepoMirrorRecord{
		MachineID:           "dev1",
		RepoID:              "repo_web",
		Enabled:             true,
		AutoSync:            true,
		SyncIntervalMinutes: 30,
		NextSyncAt:          dueNow,
		UpdatedAt:           now,
	}); err != nil {
		t.Fatal(err)
	}

	failNext = true
	next1 := c.runRepoMirrorSyncPass(t.Context())
	// 1st failure: base 30m * 2^0 + 10% jitter = 33m.
	if ensureCalls != 1 || next1.Sub(now) != 33*time.Minute {
		t.Fatalf("1st failure backoff: calls=%d delay=%v", ensureCalls, next1.Sub(now))
	}
	rec, _ := st.RepoMirror(t.Context(), "dev1", "repo_web")
	if rec.ConsecutiveFailures != 1 || rec.LastError == "" {
		t.Fatalf("expected failure recorded: %+v", rec)
	}

	// Advance clock to next1 -> 2nd failure: base 30m * 2^1 + 10% jitter = 66m.
	now = next1
	next2 := c.runRepoMirrorSyncPass(t.Context())
	if ensureCalls != 2 || next2.Sub(now) != 66*time.Minute {
		t.Fatalf("2nd failure backoff: calls=%d delay=%v", ensureCalls, next2.Sub(now))
	}

	// Advance clock to next2 -> recovery resets consecutive_failures to 0 and schedules base+jitter (33m).
	now = next2
	failNext = false
	next3 := c.runRepoMirrorSyncPass(t.Context())
	if ensureCalls != 3 || next3.Sub(now) != 33*time.Minute {
		t.Fatalf("recovery schedule: calls=%d delay=%v", ensureCalls, next3.Sub(now))
	}
	rec, _ = st.RepoMirror(t.Context(), "dev1", "repo_web")
	if rec.ConsecutiveFailures != 0 || rec.LastError != "" || rec.LastHeadCommit != strings.Repeat("b", 40) {
		t.Fatalf("expected clean recovery state: %+v", rec)
	}
}

func TestPrepareWorkspaceDoesNotEnrollLocalOrLinkOnlyRepositories(t *testing.T) {
	st := newMemRepoMirrorStore()
	host := newTestHost(t, st)
	host.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
		t.Fatalf("unexpected mirror RPC %s", method)
		return nil, nil
	})
	c := New(host)
	r := &taskworkspace.Record{Plan: workspacenaming.Plan{Source: workspacenaming.Source{
		MachineID: "dev1",
		Repositories: repository.PreparationSnapshot{Repositories: []repository.PreparationRepository{
			{RepoID: "local", Local: &repository.LocalCheckout{}},
			{RepoID: "linked_example"},
			{RepoID: "invalid/id", SourceSnapshot: repository.SourceSnapshot{CatalogRevision: 1}},
		}},
	}}}
	if ready := c.PrepareEnabledMirrors(t.Context(), r); len(ready) != 0 {
		t.Fatalf("unexpected mirror hints: %v", ready)
	}
	if mirrors, err := st.ListRepoMirrors(t.Context(), "dev1", ""); err != nil || len(mirrors) != 0 {
		t.Fatalf("unexpected saved mirrors: %+v, %v", mirrors, err)
	}
}

func TestPrepareWorkspaceMirrorsStopsOnCallerCancellation(t *testing.T) {
	st := newMemRepoMirrorStore()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	host := newTestHost(t, st)
	host.HandleCalls(func(context.Context, string, string, any) (any, error) {
		calls++
		cancel()
		return nil, context.Canceled
	})
	c := New(host)
	r := &taskworkspace.Record{}
	r.Plan.Source.MachineID = "dev1"
	for _, repoID := range []string{"repo_web", "repo_api"} {
		url := "https://github.com/example/" + repoID
		id, _ := repository.Parse(url, "")
		r.Plan.Source.Repositories.Repositories = append(r.Plan.Source.Repositories.Repositories, repository.PreparationRepository{
			RepoID:         repoID,
			SourceSnapshot: repository.SourceSnapshot{Identity: id, CloneURL: url, CatalogRevision: 1},
		})
	}
	if ready := c.PrepareEnabledMirrors(ctx, r); len(ready) != 0 || calls != 1 {
		t.Fatalf("after cancellation: ready = %v, RPCs = %d, want no mirror and one RPC", ready, calls)
	}
	if rec, err := st.RepoMirror(t.Context(), "dev1", "repo_api"); err != nil || rec != nil {
		t.Fatalf("enrolled the second repository after cancellation: %+v (%v)", rec, err)
	}
}

func TestPrepareBackendWorkspaceFreshRefreshPreservesAutoSyncSchedule(t *testing.T) {
	st := newMemRepoMirrorStore()
	id, _ := repository.Parse("https://github.com/example/web", "")

	baseTime := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	now := baseTime
	scheduledNext := baseTime.Add(15 * time.Minute)
	if _, err := st.UpsertRepoMirrorConfig(t.Context(), repository.RepoMirrorRecord{
		MachineID:           "dev1",
		RepoID:              "repo_web",
		Enabled:             true,
		AutoSync:            true,
		SyncIntervalMinutes: 15,
		NextSyncAt:          scheduledNext,
		UpdatedAt:           baseTime,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveRepoMirrorSyncResult(t.Context(), "dev1", "repo_web", repository.RepoMirrorSyncUpdate{
		ExpectedUpdatedAt: baseTime,
		LastSyncedAt:      &baseTime,
		LastHeadCommit:    strings.Repeat("a", 40),
		LastDefaultRef:    "refs/heads/main",
		DiskBytes:         2048,
		HasDiskBytes:      true,
		NextSyncAt:        &scheduledNext,
		UpdatedAt:         baseTime,
	}); err != nil {
		t.Fatal(err)
	}

	var nodeFetched bool
	var ensureCalls int
	host := newTestHost(t, st)
	host.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
		if method != repository.MethodRepoMirrorEnsure {
			return nil, errors.New("unexpected method " + method)
		}
		ensureCalls++
		if !nodeFetched {
			t0 := baseTime
			return repository.MirrorInfo{
				RepoID:        "repo_web",
				Exists:        true,
				HeadCommit:    strings.Repeat("a", 40),
				DefaultRef:    "refs/heads/main",
				LastSyncedAt:  t0,
				DiskBytes:     2048,
				Fetched:       false,
				SkippedReason: "ttl_fresh",
			}, nil
		}
		t0 := now
		return repository.MirrorInfo{
			RepoID:       "repo_web",
			Exists:       true,
			HeadCommit:   strings.Repeat("b", 40),
			DefaultRef:   "refs/heads/main",
			LastSyncedAt: t0,
			DiskBytes:    2048,
			Fetched:      true,
		}, nil
	})
	c := New(host)
	c.now = func() time.Time { return now }
	c.jitter = func(time.Duration) time.Duration { return 0 }

	wsRec := &taskworkspace.Record{
		Plan: workspacenaming.Plan{
			Source: workspacenaming.Source{
				MachineID: "dev1",
				Repositories: repository.PreparationSnapshot{
					Repositories: []repository.PreparationRepository{{
						RepoID:       "repo_web",
						RequestedRef: repository.RequestedRef{Kind: "default"},
						SourceSnapshot: repository.SourceSnapshot{
							Identity: id,
							CloneURL: "https://github.com/example/web",
						},
					}},
				},
			},
		},
	}

	// Repeated fresh workspace prepares within TTL must not push next_sync_at forward.
	for _, offset := range []time.Duration{2 * time.Minute, 4 * time.Minute} {
		now = baseTime.Add(offset)
		nodeFetched = false
		ready := c.PrepareEnabledMirrors(t.Context(), wsRec)
		if !slices.Equal(ready, []string{"repo_web"}) {
			t.Fatalf("at +%v: expected repo_web ready, got %v", offset, ready)
		}
		got, err := st.RepoMirror(t.Context(), "dev1", "repo_web")
		if err != nil || got == nil || got.NextSyncAt.IsZero() || !got.NextSyncAt.Equal(scheduledNext) {
			t.Fatalf("at +%v: expected next_sync_at=%v preserved, got %+v (%v)", offset, scheduledNext, got, err)
		}
	}

	// Even a workspace prepare that does fetch (>5m TTL) preserves the periodic schedule.
	now = baseTime.Add(8 * time.Minute)
	nodeFetched = true
	ready := c.PrepareEnabledMirrors(t.Context(), wsRec)
	if !slices.Equal(ready, []string{"repo_web"}) {
		t.Fatalf("at +8m: expected repo_web ready, got %v", ready)
	}
	got, _ := st.RepoMirror(t.Context(), "dev1", "repo_web")
	if got.NextSyncAt.IsZero() || !got.NextSyncAt.Equal(scheduledNext) || got.LastHeadCommit != strings.Repeat("b", 40) {
		t.Fatalf("at +8m: expected head updated and next_sync_at=%v preserved, got %+v", scheduledNext, got)
	}

	// When the scheduled time arrives, the periodic pass selects the mirror and advances next_sync_at.
	now = scheduledNext
	nodeFetched = true
	nextAfterPeriodic := c.runRepoMirrorSyncPass(t.Context())
	wantNext := scheduledNext.Add(15 * time.Minute)
	if ensureCalls != 4 || !nextAfterPeriodic.Equal(wantNext) {
		t.Fatalf("periodic pass: calls=%d next=%v want=%v", ensureCalls, nextAfterPeriodic, wantNext)
	}
	got, _ = st.RepoMirror(t.Context(), "dev1", "repo_web")
	if got.NextSyncAt.IsZero() || !got.NextSyncAt.Equal(wantNext) {
		t.Fatalf("expected periodic pass to advance next_sync_at to %v, got %+v", wantNext, got)
	}
}
