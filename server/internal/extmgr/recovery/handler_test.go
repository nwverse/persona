package recovery_test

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
	"github.com/nwverse/persona/server/internal/extmgr/recovery"
)

type recoveryRegistryFixture struct{ record extension.Record }

func (f recoveryRegistryFixture) SnapshotExact(id string) *extension.Extension {
	if f.record.ID == "" || f.record.ID != id {
		return nil
	}
	return &extension.Extension{Record: f.record}
}

type recoveryStoreFixture struct {
	views      int
	restores   int
	account    string
	generation time.Time
	restoreCtx context.Context
	restoreErr error
}

func (f *recoveryStoreFixture) List(context.Context, extension.Record) (any, error) {
	f.views++
	return db.MailNameRecoveryView{Accounts: []db.MailNameRecoveryAccount{}}, nil
}

func (f *recoveryStoreFixture) Restore(ctx context.Context, _ extension.Record, account string, generation time.Time) error {
	f.restoreCtx = ctx
	f.restoreErr = ctx.Err()
	f.restores++
	f.account, f.generation = account, generation
	return nil
}

func TestRecoveryRestoreStartsDatabaseBudgetAfterRuntimeStop(t *testing.T) {
	store := &recoveryStoreFixture{}
	registry := recoveryRegistryFixture{record: extension.Record{ID: "mail", Version: "2.0.0", InstalledAt: time.Now().UTC()}}
	ctx, cancelRequest := context.WithCancel(t.Context())
	handler := recovery.NewHandler("mail", store, registry, func(ctx context.Context, restore func() error) error {
		cancelRequest()
		return restore()
	})
	body := `{"account_id":"current","generation":"2026-12-31T00:00:00Z","confirm_same_account":true}`
	r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/extensions/mail/storage/mail-names/restore", strings.NewReader(body)).WithContext(ctx)
	r.SetPathValue("id", "mail")
	w := httptest.NewRecorder()
	handler.Restore(w, r)
	if w.Code != http.StatusOK || store.restoreCtx == nil {
		t.Fatalf("restore status=%d body=%s", w.Code, w.Body.String())
	}
	if store.restoreErr != nil {
		t.Fatalf("request cancellation consumed the database budget: %v", store.restoreErr)
	}
	deadline, ok := store.restoreCtx.Deadline()
	if !ok || time.Until(deadline) < 4*time.Second {
		t.Fatalf("database restore has no fresh five-second deadline: %v", deadline)
	}
}

func TestRecoveryHandlerRequiresExplicitConfirmationAndValidGeneration(t *testing.T) {
	store := &recoveryStoreFixture{}
	registry := recoveryRegistryFixture{record: extension.Record{ID: "mail", Version: "2.0.0", InstalledAt: time.Now().UTC()}}
	handler := recovery.NewHandler("mail", store, registry, func(ctx context.Context, restore func() error) error { return restore() })
	for _, body := range []string{
		`{}`,
		`{"account_id":"current","generation":"2026-12-31T00:00:00Z"}`,
		`{"account_id":"current","generation":"not-a-time","confirm_same_account":true}`,
		`{"account_id":"current","generation":"2026-12-31T00:00:00Z"}`,
		`{"account_id":"current","generation":"2026-12-31T00:00:00Z","confirm_same_account":true,"owner":true}`,
		`{"account_id":"current","generation":"2026-12-31T00:00:00Z","confirm_same_account":true}{}`,
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/mail/-/storage/mail-names/restore", strings.NewReader(body))
		r.SetPathValue("id", "mail")
		w := httptest.NewRecorder()
		handler.Restore(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status %d, response %s", body, w.Code, w.Body.String())
		}
	}
	if store.restores != 0 {
		t.Fatalf("invalid input reached restore %d times", store.restores)
	}

	generation := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	body, _ := json.Marshal(map[string]any{
		"account_id": "current", "generation": generation.Format(time.RFC3339Nano), "confirm_same_account": true,
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/mail/-/storage/mail-names/restore", strings.NewReader(string(body)))
	r.SetPathValue("id", "mail")
	w := httptest.NewRecorder()
	handler.Restore(w, r)
	if w.Code != http.StatusOK || store.restores != 1 || store.account != "current" || !store.generation.Equal(generation) {
		t.Fatalf("valid restore: status=%d body=%s store=%+v", w.Code, w.Body.String(), store)
	}

	r = httptest.NewRequest(http.MethodGet, "/api/v1/extensions/mail/-/storage/mail-names", nil)
	r.SetPathValue("id", "mail")
	w = httptest.NewRecorder()
	handler.Get(w, r)
	if w.Code != http.StatusOK || store.views != 1 {
		t.Fatalf("GET: status=%d body=%s views=%d", w.Code, w.Body.String(), store.views)
	}
}

func TestRecoveryHandlerOnlyServesExactMailInstallation(t *testing.T) {
	store := &recoveryStoreFixture{}
	handler := recovery.NewHandler("mail", store, recoveryRegistryFixture{}, func(context.Context, func() error) error { return nil })
	r := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/other/-/storage/mail-names", nil)
	r.SetPathValue("id", "other")
	w := httptest.NewRecorder()
	handler.Get(w, r)
	if w.Code != http.StatusBadRequest || store.views != 0 {
		t.Fatalf("other extension: status=%d body=%s", w.Code, w.Body.String())
	}
}

type mappedErrorStore struct {
	recoveryStoreFixture
	err error
}

func (s *mappedErrorStore) List(context.Context, extension.Record) (any, error) {
	return nil, s.err
}

func (s *mappedErrorStore) MapRecoveryError(err error) (recovery.HTTPError, bool) {
	if errors.Is(err, s.err) {
		return recovery.NewHTTPError(
			http.StatusConflict, "mail_name_recovery_changed",
			"extension-storage.restore_changed"), true
	}
	return recovery.HTTPError{}, false
}

func TestRecoveryHandlerUsesExtensionErrorMapper(t *testing.T) {
	domainErr := errors.New("identity changed")
	store := &mappedErrorStore{err: domainErr}
	registry := recoveryRegistryFixture{record: extension.Record{ID: "mail", Version: "2.0.0", InstalledAt: time.Now().UTC()}}
	handler := recovery.NewHandler("mail", store, registry, func(context.Context, func() error) error { return nil })
	r := httptest.NewRequest(http.MethodGet, "/api/v1/admin/extensions/mail/storage/mail-names", nil)
	r.SetPathValue("id", "mail")
	w := httptest.NewRecorder()
	handler.Get(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "mail_name_recovery_changed") {
		t.Fatalf("mapped error: status=%d body=%s", w.Code, w.Body.String())
	}
}
