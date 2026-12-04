package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
)

func webBundleManager(t *testing.T, h *Hub, srv *httptest.Server, id string, review func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult) (*extmgr.Manager, *rawBus) {
	t.Helper()
	token := busToken(t, h, id, id)
	var manager atomic.Pointer[extmgr.Manager]
	peer := dialRawBusWith(t, srv, token, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if m := manager.Load(); m != nil {
			if out, handled, err := m.Request(ctx, method, params); handled {
				return out, err
			}
		}
		return nil, errors.New("unexpected manager call")
	})
	settings := &computerAppsSettings{values: map[string]json.RawMessage{}}
	m := extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Store: settings, ManagerID: id, Hub: peer.peer,
		DialRelay: func(ctx context.Context, q string) (*websocket.Conn, error) {
			return bus.DialAt(ctx, srv.URL, token, srv.Client(), devicewire.RelayPath, q)
		},
		WebBundleReviewer: func(context.Context) (string, func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult, error) {
			return "fixture-computer", review, nil
		},
	})
	manager.Store(m)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("manager did not stop")
		}
	})
	select {
	case <-m.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("manager did not start")
	}
	if err := peer.call("manager.hello", map[string]string{"id": id}, nil); err != nil {
		t.Fatal(err)
	}
	return m, peer
}

func TestWebBundleOwnerAPIRequiresAuthenticDeviceAndReview(t *testing.T) {
	h, srv, store := newBusHub(t)
	ctx := context.Background()
	h.cfg.Token = "fixture-master-token"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	registerMachine(h, newMachine(h, MachineConfig{ID: "fixture-computer", Name: "Fixture computer"}))
	owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
	if err != nil {
		t.Fatal(err)
	}
	mkDevice := func(enroll bool) string {
		t.Helper()
		token, id := randomToken(), randomToken()
		if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: id, Role: roleFull, Name: "Fixture device", Kind: "ios"}, hashToken(token)); err != nil {
			t.Fatal(err)
		}
		if enroll {
			if _, err := store.EnrollOwner(ctx, h.hubID(), id, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
				t.Fatal(err)
			}
		}
		return token
	}
	ownerToken, fullToken := mkDevice(true), mkDevice(false)
	started := make(chan extwire.WebBundleReviewBinding, 1)
	complete := make(chan struct{})
	manager, a := webBundleManager(t, h, srv, assistantwire.AssistantID, func(ctx context.Context, r extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		started <- r.Job.Binding
		select {
		case <-ctx.Done():
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		case <-complete:
			return extwire.WebBundleReviewResult{Verdict: extwire.WebBundlePass, Summary: "Reviewed all files.", Findings: []string{}}
		}
	})
	const otherManager = "m-1489bb"
	_, b := webBundleManager(t, h, srv, otherManager, nil)
	// AddDev grants the extension's development permissions. The custom page
	// arriving through the sealed producer still starts unreviewed.
	dir := t.TempDir()
	const manifest = `{"manifest_version":1,"id":"fixture-extension","name":"Fixture extension","version":"1.0.0","contributes":{"prompts":[{"id":"daily","kind":"quick","title":"Daily note","text":"Write a daily note."}]}}`
	if err := os.WriteFile(extension.ManifestPath(dir), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	devBody, _ := json.Marshal(map[string]string{"dir": dir})
	dev := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-/dev", bytes.NewReader(devBody))
	dev.RemoteAddr = "127.0.0.1:12345"
	dev.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	dev.Header.Set(ManagerHeader, assistantwire.AssistantID)
	added := httptest.NewRecorder()
	h.routes().ServeHTTP(added, dev)
	if added.Code != http.StatusOK || !strings.Contains(added.Body.String(), `"source":"dev"`) {
		t.Fatalf("AddDev: %d %s", added.Code, added.Body.String())
	}
	s := extwire.PageSnapshot{
		Identity: extwire.PageSnapshotIdentity{PageSnapshotRef: extwire.PageSnapshotRef{
			Owner: owner.Subject, Manager: assistantwire.AssistantID, ExtensionID: "fixture-extension", PageID: "page",
		}, InstallID: "fixture-install"},
		Digest: extwire.PageDigest(strings.Repeat("b", 64)), Tier: extwire.WebBundleStatic, Entry: "index.html",
		Files:    []extwire.PageSnapshotFile{{Path: "index.html", SHA256: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", Bytes: 5}},
		Contents: map[string][]byte{"index.html": []byte("hello")}, ActionContract: json.RawMessage(`[]`), Publisher: "Verified fixture publisher",
		StaticScanSummary: extwire.StaticScanSummary{Findings: []string{"Inline style"}},
		UpgradeDiff:       []extwire.PageFileChange{{Path: "index.html", After: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"}},
	}
	activation, err := manager.PublishWebBundleSnapshot(ctx, extwire.WebBundlePublish{Snapshot: s})
	if err != nil {
		t.Fatal(err)
	}
	intent, _ := json.Marshal(extwire.WebBundleIntent{PageRevision: activation.PageRevision, Digest: s.Digest})
	const root = "/api/v1/extensions/fixture-extension/-/web-bundles/page"
	request := func(method, sub, token, manager string, body []byte) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+root+sub, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Accept-Language", "en")
		r.Header.Set(ManagerHeader, manager)
		r.Header.Set(extwire.HeaderWebBundleOwnerProof, "caller-supplied-proof")
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	for _, token := range []string{h.cfg.Token, fullToken} {
		if code, body := request(http.MethodPost, "/authorize", token, assistantwire.AssistantID, intent); code != http.StatusForbidden || !strings.Contains(body, extwire.CodeWebBundleOwner) {
			t.Fatalf("broad full credential: %d %s", code, body)
		}
	}
	if code, body := request(http.MethodGet, "", ownerToken, otherManager, nil); code != http.StatusNotFound {
		t.Fatalf("cross-manager routing: %d %s", code, body)
	}
	if code, body := request(http.MethodGet, "", ownerToken, assistantwire.AssistantID, nil); code != http.StatusOK ||
		!strings.Contains(body, `"state":"unreviewed"`) || !strings.Contains(body, "Verified fixture publisher") ||
		!strings.Contains(body, "Inline style") || !strings.Contains(body, "upgrade_diff") || strings.Contains(body, `"contents"`) {
		t.Fatalf("page status: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleNeedsPass) {
		t.Fatalf("unreviewed authorization: %d %s", code, body)
	}
	tier0 := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/-/prompts", nil)
	tier0.RemoteAddr = "127.0.0.1:12345"
	tier0.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	tier0.Header.Set(ManagerHeader, assistantwire.AssistantID)
	prompts := httptest.NewRecorder()
	h.routes().ServeHTTP(prompts, tier0)
	if prompts.Code != http.StatusOK || !strings.Contains(prompts.Body.String(), "Daily note") || len(started) != 0 {
		t.Fatalf("Tier 0 declarative contribution while the custom page is gated: %d %s", prompts.Code, prompts.Body.String())
	}
	withSession := []byte(strings.TrimSuffix(string(intent), "}") + `,"reviewer_session_id":"some-chat"}`)
	if code, body := request(http.MethodPost, "/review", ownerToken, assistantwire.AssistantID, withSession); code != http.StatusBadRequest {
		t.Fatalf("caller supplied reviewer session: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, "/review", ownerToken, assistantwire.AssistantID, intent); code != http.StatusAccepted || !strings.Contains(body, `"review_job_id"`) {
		t.Fatalf("start review: %d %s", code, body)
	}
	var binding extwire.WebBundleReviewBinding
	select {
	case binding = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("review did not start")
	}
	forged := extwire.WebBundleReviewCompletion{Binding: binding, Result: extwire.WebBundleReviewResult{
		Verdict: extwire.WebBundlePass, Summary: "Synthetic forged result", Findings: []string{},
	}}
	if err := b.call(extwire.WebBundleFinishMethod.Name, forged, nil); err == nil {
		t.Fatal("another manager finished the review")
	}
	forged.Binding.RunID = "unbound-run"
	if err := a.call(extwire.WebBundleFinishMethod.Name, forged, nil); err == nil {
		t.Fatal("the manager submitted a completion for an unbound run")
	}
	if err := a.call(extwire.WebBundleOwnerMethod.Name, extwire.WebBundleOwnerCommand{Proof: "caller-supplied-proof"}, nil); err == nil {
		t.Fatal("manager manufactured an owner admission")
	}
	if code, _ := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent); code != http.StatusConflict {
		t.Fatalf("authorization raced ahead of trusted completion: %d", code)
	}
	close(complete)
	eventually(t, 5*time.Second, "receipt from the bound review", func() bool {
		code, body := request(http.MethodGet, "", ownerToken, assistantwire.AssistantID, nil)
		return code == http.StatusOK && strings.Contains(body, `"state":"reviewed_pending_owner"`) && strings.Contains(body, "Reviewed all files.")
	})
	code, body := request(http.MethodPost, "/authorize", ownerToken, assistantwire.AssistantID, intent)
	var enabled extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &enabled) != nil || enabled.State != extwire.WebBundleEnabled || enabled.Grant == nil {
		t.Fatalf("owner authorization: %d %s", code, body)
	}
	lease, err := manager.OpenWebBundleUse(ctx, extwire.WebBundleUse{Identity: enabled.Identity, WebBundleIntent: enabled.WebBundleIntent, GrantID: enabled.Grant.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if code, body := request(http.MethodPost, "/revoke", ownerToken, assistantwire.AssistantID, intent); code != http.StatusOK || !strings.Contains(body, `"state":"reviewed_pending_owner"`) {
		t.Fatalf("revocation: %d %s", code, body)
	}
	select {
	case <-lease.Context().Done():
	default:
		t.Fatal("revocation returned with an active instance and confirmation")
	}
	if err := lease.Check(); err == nil {
		t.Fatal("a revoked confirmation passed its dispatch check")
	}
}
