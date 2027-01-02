package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type storageRouteFixture struct {
	Store
	called             int
	mailReads          int
	mailRestores       int
	restoredAccount    string
	restoredGeneration time.Time
	failure            error
	view               db.MailNameRecoveryView
}

func (s *storageRouteFixture) ExtensionStorage(context.Context, extension.StorageScope, json.RawMessage, db.StorageUpdate) (any, error) {
	return nil, errors.New("fixture does not execute persistence")
}
func (s *storageRouteFixture) RetainedExtensionStorage(_ context.Context, scope extension.StorageScope) ([]db.ExtensionStorageRetained, error) {
	s.called++
	if !scope.Owner {
		return nil, storage.ErrDenied
	}
	return []db.ExtensionStorageRetained{{ID: "fixture-opaque-retained", RetiredAt: time.Now().UTC(), Bytes: 10}}, s.failure
}
func (s *storageRouteFixture) RestoreExtensionStorage(context.Context, extension.StorageScope, string, string, string, json.RawMessage, db.StorageUpdate) error {
	s.called++
	return storage.ErrConflict
}

func (s *storageRouteFixture) DisplayNameRecoveryAccounts(context.Context, extension.Record) (db.MailNameRecoveryView, error) {
	s.mailReads++
	return s.view, nil
}

func (s *storageRouteFixture) RestoreDisplayNameRecovery(_ context.Context, _ extension.Record, account string, generation time.Time) error {
	s.mailRestores++
	s.restoredAccount, s.restoredGeneration = account, generation
	return nil
}

func storageRouteManager(t *testing.T) (*Manager, *storageRouteFixture, *http.ServeMux) {
	h, base := extensionTestHub(t)
	backend := &storageRouteFixture{Store: base}
	h.opts.Store = backend
	h.store = backend
	manifest := `{"manifest_version":1,"id":"fixture-storage-ui","name":"Storage fixture","version":"1.0.0","permissions":{"storage":{"keys":["state"]}},"contributes":{"ui":[{"id":"status","title":"Status","placement":"nav_page"}]}}`
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := extension.Record{ID: "fixture-storage-ui", Source: extension.SourceInstalled, Version: "1.0.0", Manifest: json.RawMessage(manifest), Enabled: true, InstalledAt: at, UpdatedAt: at, Granted: extension.Permissions{Storage: &extension.StoragePermission{Keys: []string{"state"}}}}
	if err := base.PutExtension(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.storageRoutes(mux)
	return h, backend, mux
}

func TestStorageOwnerRoutesRejectForgedOwnersAndNeverExposeRetainedMetadata(t *testing.T) {
	_, backend, mux := storageRouteManager(t)
	for _, p := range []principal{{}, {Admin: true, Role: roleFull}, {ID: "fixture-phone", Role: roleFull}, {Owner: true, Extension: "malicious-extension"}, {ID: "fixture-paired", Role: roleFull, Paired: true}, {Role: roleAnswer}} {
		for _, action := range []string{"retained", "restore", "purge"} {
			path := "/api/v1/extensions/fixture-storage-ui/-/storage/" + action
			method, body := "GET", ""
			switch action {
			case "restore":
				method, body = "POST", `{"source":"fixture-opaque-retained","request_id":"fixture-request"}`
			case "purge":
				method, body = "POST", `{"source":"fixture-opaque-retained","generation":"2026-01-01T01:00:00Z"}`
			}
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("X-Persona-Owner", "1")
			r = r.WithContext(withPrincipal(r.Context(), p))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "fixture-opaque-retained") {
				t.Fatal("unverified owner reached an owner storage route", w.Code, w.Body.String())
			}
		}
	}
	if backend.called != 0 || backend.mailReads != 0 || backend.mailRestores != 0 {
		t.Fatal("denied principal reached persistence", backend.called, backend.mailReads, backend.mailRestores)
	}
}

func TestMailNameRecoveryAdminOnlyAndDeviceIsolation(t *testing.T) {
	h, backend, mux := storageRouteManager(t)
	base := backend.Store.(*extensionStore)
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := extension.Record{ID: mailID, Source: extension.SourceInstalled, Version: "1.0.0", Manifest: json.RawMessage(`{"id":"mail"}`), Enabled: true, InstalledAt: at, UpdatedAt: at}
	if err := base.PutExtension(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	h.extensions.reg.HoldModule(mailID, false)
	if err := h.extensions.reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	generation := at.Add(-time.Hour)
	backend.view = db.MailNameRecoveryView{Pending: true}
	body := `{"account_id":"current","generation":"` + generation.Format(time.RFC3339Nano) + `","confirm_same_account":true}`

	for _, principal := range []principal{{Owner: true, Role: roleFull}, {ID: "paired", Role: roleFull, Paired: true}, {Role: roleAnswer}, {Role: roleExtension, Extension: "mail"}} {
		for _, request := range []struct{ method, path, body string }{
			{"GET", "/api/v1/extensions/mail/-/storage/mail-names", ""},
			{"POST", "/api/v1/extensions/mail/-/storage/mail-names/restore", body},
		} {
			r := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
			r = r.WithContext(withPrincipal(r.Context(), principal))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound {
				t.Fatalf("principal %+v %s %s: status=%d body=%s", principal, request.method, request.path, w.Code, w.Body.String())
			}
			for _, secret := range []string{"old-private@example.com", "Old Private Name", generation.Format(time.RFC3339Nano)} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("denied response leaked %q: %s", secret, w.Body.String())
				}
			}
		}
	}
	if backend.mailReads != 0 || backend.mailRestores != 0 {
		t.Fatalf("denied devices reached recovery: reads=%d restores=%d", backend.mailReads, backend.mailRestores)
	}
	admin := b1SignedIn(t, h)
	anon := &b1Admin{t: t, h: h.routes(), remote: b1AdminLAN}
	if code, _, response := anon.do("GET", "/api/v1/admin/extensions/mail/storage/mail-names", ""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous admin view: code=%d body=%s", code, response.Body.String())
	}
	if code, out, response := admin.do("GET", "/api/v1/admin/extensions/mail/storage/mail-names", ""); code != http.StatusOK || out["pending"] != true {
		t.Fatalf("admin view: code=%d body=%s", code, response.Body.String())
	}
	if code, _, response := admin.do("POST", "/api/v1/admin/extensions/mail/storage/mail-names/restore", body); code != http.StatusOK {
		t.Fatalf("admin restore: code=%d body=%s", code, response.Body.String())
	}
	if backend.mailReads != 1 || backend.mailRestores != 1 || backend.restoredAccount != "current" || !backend.restoredGeneration.Equal(generation) {
		t.Fatalf("admin routes did not reach store once: reads=%d restores=%d backend=%+v", backend.mailReads, backend.mailRestores, backend)
	}
}

func TestStorageOwnerMetadataAndStrictRestoreInput(t *testing.T) {
	_, backend, mux := storageRouteManager(t)
	owner := principal{Owner: true, Role: roleFull}
	r := httptest.NewRequest("GET", "/api/v1/extensions/fixture-storage-ui/-/storage/retained", nil)
	r = r.WithContext(withPrincipal(r.Context(), owner))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "fixture-opaque-retained") || backend.called != 1 {
		t.Fatal("authenticated owner metadata request failed", w.Code, w.Body.String())
	}
	for _, body := range []string{`{}`, `{"source":"fixture","request_id":"request","owner":true}`, `{"source":"fixture","request_id":"request"}{}`, strings.Repeat("x", 4097)} {
		r = httptest.NewRequest("POST", "/api/v1/extensions/fixture-storage-ui/-/storage/restore", strings.NewReader(body))
		r = r.WithContext(withPrincipal(r.Context(), owner))
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 400 || backend.called != 1 {
			t.Fatal("invalid restore reached persistence", w.Code, w.Body.String())
		}
	}
	const valid = `"source":"fixture-opaque-retained","generation":"2026-01-01T01:00:00Z"`
	for _, body := range []string{`{}`, `{"source":"fixture-opaque-retained"}`, `{` + valid + `,"owner":true}`, `{` + valid + `}{}`, strings.Repeat("x", 4097)} {
		r = httptest.NewRequest("POST", "/api/v1/extensions/fixture-storage-ui/-/storage/purge", strings.NewReader(body))
		r = r.WithContext(withPrincipal(r.Context(), owner))
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatal("invalid purge input accepted", w.Code, w.Body.String())
		}
	}
	backend.failure = errors.New("PRIVATE-SQL-DIAGNOSTIC")
	r = httptest.NewRequest("GET", "/api/v1/extensions/fixture-storage-ui/-/storage/retained", nil)
	r = r.WithContext(withPrincipal(r.Context(), owner))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 503 || strings.Contains(w.Body.String(), "PRIVATE-SQL-DIAGNOSTIC") {
		t.Fatal("backend detail leaked", w.Code, w.Body.String())
	}
}

func TestStorageRuntimeContextOutlivesRestoreRequestAndEndsWithManager(t *testing.T) {
	manager, stopManager := context.WithCancel(t.Context())
	defer stopManager()
	request, finishRequest := context.WithCancel(manager)
	ps := &extensions{ctx: manager}
	runtime := ps.storageRuntimeContext()
	finishRequest()
	if request.Err() == nil || runtime.Err() != nil || runtime != manager {
		t.Fatal("restored runtime followed the completed request instead of its manager")
	}
	stopManager()
	if runtime.Err() != context.Canceled {
		t.Fatal("restored runtime outlived its manager")
	}
}

// storageMemory is an in-memory backend with DB.ExtensionStorage's write rule:
// it keeps next and bumps the revision only for a change or a new run.
type storageMemory struct {
	data     json.RawMessage
	run      string
	revision int
}

func (s *storageMemory) ExtensionStorage(_ context.Context, scope extension.StorageScope, _ json.RawMessage, update db.StorageUpdate) (any, error) {
	next, value, changed, err := update(s.data, s.run)
	if err != nil {
		return nil, err
	}
	if changed || s.run != scope.Run {
		s.data, s.run = next, scope.Run
		s.revision++
	}
	return value, nil
}
func (s *storageMemory) RetainedExtensionStorage(context.Context, extension.StorageScope) ([]db.ExtensionStorageRetained, error) {
	return nil, storage.ErrUnavailable
}
func (s *storageMemory) RestoreExtensionStorage(context.Context, extension.StorageScope, string, string, string, json.RawMessage, db.StorageUpdate) error {
	return storage.ErrUnavailable
}

func TestWithExtensionStoppedHoldsWriteLockAndReleasesIt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hadProc    bool
		restoreErr error
	}{
		{name: "running", hadProc: true},
		{name: "restore-failed", hadProc: true, restoreErr: errors.New("restore failed")},
		{name: "not-running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, backend, _ := storageRouteManager(t)
			base := backend.Store.(*extensionStore)
			at := time.Now().UTC().Truncate(time.Microsecond)
			row := extension.Record{ID: mailID, Source: extension.SourceInstalled, Version: "1.0.0", Manifest: json.RawMessage(`{"id":"mail"}`), Enabled: true, InstalledAt: at, UpdatedAt: at}
			if err := base.PutExtension(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			h.extensions.reg.HoldModule(mailID, false)
			if err := h.extensions.reg.Load(t.Context()); err != nil {
				t.Fatal(err)
			}
			proc := host.Start(t.Context(), host.Spec{ID: mailID})
			old := &hubExtension{id: mailID, proc: proc}
			if tc.hadProc {
				h.extensions.mu.Lock()
				h.extensions.byID[mailID] = old
				h.extensions.mu.Unlock()
			}
			ch := h.connectorChange(mailID)
			restore := func() error {
				if ch.mu.TryLock() {
					ch.mu.Unlock()
					t.Error("restore ran without the connector write lock")
				}
				if h.extensions.packageMu.TryLock() {
					h.extensions.packageMu.Unlock()
					t.Error("restore ran without the package lock")
				}
				if tc.hadProc {
					if state, _ := proc.Status(); state != host.StateStopped {
						t.Errorf("old process state during restore = %q", state)
					}
				}
				return tc.restoreErr
			}
			err := h.WithExtensionStopped(t.Context(), mailID, restore)
			if !errors.Is(err, tc.restoreErr) {
				t.Fatalf("restore error = %v, want %v", err, tc.restoreErr)
			}
			if ch.mu.TryLock() {
				ch.mu.Unlock()
			} else {
				t.Fatal("connector write lock remained held")
			}
			if h.extensions.packageMu.TryLock() {
				h.extensions.packageMu.Unlock()
			} else {
				t.Fatal("package lock remained held")
			}
			h.extensions.mu.Lock()
			runtimeLocks := len(h.extensions.runtimeLocks)
			h.extensions.mu.Unlock()
			if runtimeLocks != 0 {
				t.Fatalf("runtime locks remained referenced: %d", runtimeLocks)
			}
			current := h.extensions.runtimeAt(mailID)
			if tc.hadProc {
				if current == old || current == nil || current.proc != nil {
					t.Fatalf("stopped runtime was not rebuilt without a program: %+v", current)
				}
			} else if current != nil {
				t.Fatalf("inactive runtime was created: %+v", current)
			}
		})
	}
}
