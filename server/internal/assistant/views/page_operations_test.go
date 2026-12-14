package views

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOperationReceiptTapToPageWrite(t *testing.T) {
	service, _, database := pagesTestServiceL5(t)
	ctx := t.Context()
	page := keptPage(t, database, "Run", "main", time.Now(), false)
	tap := wire.UIRequest{Action: "done", Values: map[string]string{"minutes": "12"}, State: pageState2("", page.Version)}
	submit := func() string {
		t.Helper()
		raw, err := service.PageOperation(ctx, i18n.En, page.ID, tap, "phone", "run", "", &page.Version)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	queued := submit()
	action := lastTap(t, database, page.ID)
	if !strings.Contains(queued, `"pending"`) || !strings.Contains(action.Text, `"reply_to_action":"`+action.ID+`"`) {
		t.Fatalf("queued: %s, message: %s", queued, action.Text)
	}
	waitTap(t, database, action.ID, func(row *db.AssistantPageActionRow) bool {
		return row.Status == db.AssistantPageTapSent
	})
	if submit() != queued {
		t.Fatal("delivery settled a tap")
	}
	var update pageToolInput
	args := fmt.Sprintf(`{"action":"update","id":%q,"version":%d,"reply_to_action":%q,"view":%s}`,
		page.ID, page.Version, action.ID, strings.Replace(runPageView, "12 days", "13 days", 1))
	if err := update.decode([]byte(args)); err != nil {
		t.Fatal(err)
	}
	if _, err := service.pageUpdate(ctx, database, PageCaller{main: true, machine: "server", session: "main-1"}, update); err != nil {
		t.Fatal(err)
	}
	receipt := submit()
	if !strings.Contains(receipt, `"committed"`) || !strings.Contains(receipt, action.ID) {
		t.Fatal(receipt)
	}
	if _, err := database.TrimAssistantPageActions(ctx, time.Now().Add(db.AssistantPageTapLife+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if replay := submit(); replay != receipt {
		t.Fatalf("trimmed replay: %s", replay)
	}
}

func TestOperationReceiptPageCAS(t *testing.T) {
	service, _, database := pagesTestService(t)
	ctx, cancel := context.WithCancel(t.Context())
	page := keptPage(t, database, "Review", "main", time.Now(), false)
	manager := extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Store: database,
		Pages: PagesHook(func() *Component { return service })})
	done := make(chan struct{})
	go func() { defer close(done); _ = manager.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("manager did not stop")
		}
	})
	select {
	case <-manager.Started():
	case <-time.After(10 * time.Second):
		t.Fatal("manager did not start")
	}
	call := func(role, ui, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-pages/-/ui/"+ui, strings.NewReader(body))
		req.Header.Set(extwire.HeaderDevice, "phone")
		req.Header.Set(extwire.HeaderRole, role)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s: HTTP %d: %s", body, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	rename := fmt.Sprintf(`{"action":"persona.rename","values":{"title":"Review today"},"origin_op_id":"rename","payload_sha":"one","expected_version":%d}`, page.Version)
	first := call("full", page.ID, rename, http.StatusOK)
	var receipt struct {
		Ref     string `json:"result_ref"`
		Version int64  `json:"result_version"`
		Status  string `json:"terminal_status"`
	}
	if err := json.Unmarshal([]byte(first), &receipt); err != nil || receipt.Ref != page.ID || receipt.Version != page.Version+1 || receipt.Status != "committed" {
		t.Fatalf("receipt: %s %v", first, err)
	}
	lookup := `{"action":"persona.receipt","origin_op_id":"rename","tenant_scope":"ignored"}`
	call("answer", PagesIndex, lookup, http.StatusForbidden)
	if call("full", PagesIndex, lookup, http.StatusOK) != first || call("full", page.ID, rename, http.StatusOK) != first {
		t.Fatal("receipt changed")
	}
	for _, mismatch := range []string{strings.Replace(rename, `"one"`, `"two"`, 1), strings.Replace(rename, "today", "tomorrow", 1)} {
		if result := call("full", page.ID, mismatch, http.StatusConflict); !strings.Contains(result, "payload_mismatch") {
			t.Fatal(result)
		}
	}
	stale := strings.Replace(rename, `"rename"`, `"other"`, 1)
	if result := call("full", page.ID, stale, http.StatusConflict); !strings.Contains(result, "version_conflict") {
		t.Fatal(result)
	}
	call("full", PagesIndex, strings.Replace(lookup, "rename", "other", 1), http.StatusNotFound)
	got, err := database.AssistantPage(ctx, page.ID)
	if err != nil || got.Version != page.Version+1 || got.Title != "Review today" {
		t.Fatalf("page: %+v %v", got, err)
	}
}
