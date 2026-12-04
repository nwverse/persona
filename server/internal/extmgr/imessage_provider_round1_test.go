package extmgr

// Round-1 GPT verifier regressions for PR #23067 (slice T16271-7):
//
//   - the Hand-to-Persona hold is applied immediately after every SetAI(false), before a fallible store write or
//     archive fence operation can return early (fail-closed);
//   - the live built-in -> package forward hand-off registers the package off until the archive fence and the
//     provider bridge are reconciled (synchronized intermediate observation);
//   - the AI-off package -> built-in rollback must not inherit the registry hold and leave the module Remote
//     falsely disabled;
//   - the provider bridge pointer is published atomically and a race overlaps nodes.call / settings reads with
//     provider replacement and shutdown.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// imessageFailureStore wraps the in-memory test store and injects failures for one settings key's write or read.
// Embedding *marketTestStore keeps every other Store / extension.Store / connectorSettingsStore method available.
type imessageFailureStore struct {
	*marketTestStore
	failPutKey     string
	putErr         error
	failSettingKey string
	settingErr     error
}

func (s *imessageFailureStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.failPutKey != "" && key == s.failPutKey {
		return s.putErr
	}
	return s.marketTestStore.PutSetting(ctx, key, v)
}

func (s *imessageFailureStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.failSettingKey != "" && key == s.failSettingKey {
		return false, s.settingErr
	}
	return s.marketTestStore.Setting(ctx, key, out)
}

// imessageStopProviderCleanup stops the bridge a test published so its status loop does not outlive the test.
func imessageStopProviderCleanup(t *testing.T, h *Manager) {
	t.Helper()
	t.Cleanup(func() {
		if err := h.imessageSettingsMu.lock(context.Background()); err == nil {
			h.replaceIMessageProviderLocked(nil)
			h.imessageSettingsMu.unlock()
		}
	})
}

// imessageCollectAndAssertNoPackageCalls runs one Inbox round and fails if the recording package program receives
// an inbox.collect after the captured log position.
func imessageCollectAndAssertNoPackageCalls(t *testing.T, h *Manager, logPath string, before int) {
	t.Helper()
	withAssistant(h)
	if err := h.collectInbox(context.Background(), roundFull); err != nil {
		t.Fatalf("collectInbox: %v", err)
	}
	for _, line := range imessageAICallLines(t, logPath)[before:] {
		if strings.Contains(line, "inbox.collect") {
			t.Errorf("inbox.collect reached the package after a fail-closed transition: %q", line)
		}
	}
}

// TestIMessageProviderAIHoldFailClosedStoreFailure: when the off PUT's persisted write fails, the AI atomic is
// already false and the registry hold must already be applied (the route returns 500), so the package stays off and
// receives no Inbox collect.
func TestIMessageProviderAIHoldFailClosedStoreFailure(t *testing.T) {
	wasBuiltin := fakeNodesBuiltin
	fakeNodesBuiltin = true
	t.Cleanup(func() { fakeNodesBuiltin = wasBuiltin })

	rec := &imessageRouteRecorder{}
	h, _, logPath := imessageAIHoldHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	base := h.store.(*marketTestStore)
	h.store = &imessageFailureStore{
		marketTestStore: base,
		failPutKey:      imessageAIKey,
		putErr:          errors.New("injected settings write failure"),
	}
	before := len(imessageAICallLines(t, logPath))

	code, out := imessagePutAI(t, h, false)
	if code != http.StatusInternalServerError {
		t.Fatalf("PUT ai=false with a failing store: code=%d body=%v, want 500", code, out)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the registry stayed enabled after SetAI(false) even though the settings write failed")
	}
	for _, tl := range h.connectors.Tools(context.Background()) {
		if strings.HasPrefix(tl.Name, imessagewire.ID+"_") {
			t.Errorf("an imessage tool is offered after the failed off transition: %s", tl.Name)
		}
	}
	raw, _ := json.Marshal(map[string]any{"machine": "mac", "method": imessagewire.MethodChats,
		"params": map[string]string{"keep": imessagewire.KeepContacts}})
	_, err := h.nodesCall(context.Background(), imessagewire.ID, raw)
	imessageNotHanded(t, err)
	imessageCollectAndAssertNoPackageCalls(t, h, logPath, before)
}

// TestIMessageProviderAIHoldFailClosedFenceFailure: when the archive fence cannot load its reservations on retire,
// the off PUT answers 503 but the registry is already held off and the package gets no collect.
func TestIMessageProviderAIHoldFailClosedFenceFailure(t *testing.T) {
	rec := &imessageRouteRecorder{}
	h, _, logPath := imessageAIHoldHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	h.imessageArchive.store = &imessageFailureStore{
		marketTestStore: h.store.(*marketTestStore),
		failSettingKey:  imessageArchiveReservationsKey,
		settingErr:      errors.New("injected fence read failure"),
	}
	before := len(imessageAICallLines(t, logPath))

	code, out := imessagePutAI(t, h, false)
	if code != http.StatusServiceUnavailable || out["code"] != "imessage_archive_pending" {
		t.Fatalf("PUT ai=false with a failing fence: code=%d body=%v, want 503 imessage_archive_pending", code, out)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the registry stayed enabled after SetAI(false) despite the fence failure")
	}
	imessageCollectAndAssertNoPackageCalls(t, h, logPath, before)
}

// TestIMessageProviderAIDeleteFailClosedFenceFailure: DELETE /api/v1/imessage/data with the stored choice off hits a
// fence disable failure; the hold must already be applied before that fallible fence call returns 503.
func TestIMessageProviderAIDeleteFailClosedFenceFailure(t *testing.T) {
	h, _, _ := imessageAIHoldHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	if err := h.store.PutSetting(context.Background(), imessageAIKey, false); err != nil {
		t.Fatal(err)
	}
	h.imessageArchive.store = &imessageFailureStore{
		marketTestStore: h.store.(*marketTestStore),
		failSettingKey:  imessageArchiveReservationsKey,
		settingErr:      errors.New("injected fence read failure"),
	}

	code, out := call(t, h.routes(), http.MethodDelete, "/api/v1/imessage/data", h.cfg.Token, "")
	if code != http.StatusServiceUnavailable || out["code"] != "imessage_archive_pending" {
		t.Fatalf("DELETE data with a failing fence: code=%d body=%v, want 503 imessage_archive_pending", code, out)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the registry stayed enabled after delete's SetAI(false) despite the fence failure")
	}
}

// TestIMessageProviderAIForwardHandOffReadyGate synchronously drives the two halves of the production
// built-in -> package hand-off: applyRuntime registers the package connector (extensions.go) and only then the
// changed tail runs applyIMessage to initialize the fence, publish the bridge and apply the hold. At the
// synchronized intermediate point the package must already be registered off (never run with a stale AI state);
// after reconciliation the stored Hand-to-Persona choice decides the final switch.
func TestIMessageProviderAIForwardHandOffReadyGate(t *testing.T) {
	needsIMessageModule(t)
	ctx := context.Background()

	t.Run("ai_off_package_registers_held_and_stays_held", func(t *testing.T) {
		wasBuiltin := fakeNodesBuiltin
		fakeNodesBuiltin = true
		t.Cleanup(func() { fakeNodesBuiltin = wasBuiltin })

		h := builtinIMessageConnectorHub(t, "")
		imessageStopProviderCleanup(t, h)
		// The package's darwin node program matches this fake Mac only with an arm64 arch (as imessageAIHoldHub sets).
		if m := h.machineByID("mac"); m != nil {
			m.mu.Lock()
			m.online = true
			m.info.Arch = "arm64"
			m.mu.Unlock()
		}
		// Hand to Persona off while the built-in serves: the module Remote carries AI=false internally, but the
		// registry switch stays the stored generic on (the built-in enforces the choice in its own loop).
		if code, out := imessagePutAI(t, h, false); code != http.StatusOK {
			t.Fatalf("builtin PUT ai=false: %d %v", code, out)
		}
		if !h.connectors.Enabled(imessagewire.ID) {
			t.Fatal("precondition: the built-in registry switch stays on with AI off")
		}

		stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
		// The connector-ownership half of ps.changed (extensions.go:734 -> applyRuntime -> addExtensionConnector),
		// without the tail applyIMessage at extensions.go:821.
		if _, hp := h.extensions.applyRuntime(ctx, imessageExtensionID, nil); hp == nil {
			t.Fatal("applyRuntime returned no hubExtension")
		}
		c := requireOneIMessage(t, h)
		if _, ok := c.(*proc.Conn); !ok {
			t.Fatalf("intermediate imessage connector is %T, want *proc.Conn", c)
		}
		if h.connectors.Enabled(imessagewire.ID) {
			t.Fatal("the package connector is enabled in the window before the fence/bridge reconciliation")
		}
		for _, tl := range h.connectors.Tools(ctx) {
			if strings.HasPrefix(tl.Name, imessagewire.ID+"_") {
				t.Errorf("the package offers imessage tools before reconciliation: %s", tl.Name)
			}
		}
		raw, _ := json.Marshal(map[string]any{"machine": "mac", "method": imessagewire.MethodChats,
			"params": map[string]string{"keep": imessagewire.KeepContacts}})
		if _, err := h.nodesCall(ctx, imessagewire.ID, raw); err != nil {
			imessageNotHanded(t, err)
		}

		// The changed tail reconciles fence + bridge + hold.
		h.applyIMessage()
		if h.connectors.Enabled(imessagewire.ID) {
			t.Fatal("with stored AI off the package must remain held after reconciliation")
		}
		p := h.imessageProviderSnapshot()
		if p == nil || p.AI() {
			t.Fatalf("the published bridge must carry AI=false, got %v", p)
		}
		if _, err := h.nodesCall(ctx, imessagewire.ID, raw); err != nil {
			imessageNotHanded(t, err)
		}
	})

	t.Run("ai_on_package_registers_off_then_releases", func(t *testing.T) {
		h := builtinIMessageConnectorHub(t, "")
		imessageStopProviderCleanup(t, h)
		// Hand to Persona is on by default (no stored choice).
		stageOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
		if _, hp := h.extensions.applyRuntime(ctx, imessageExtensionID, nil); hp == nil {
			t.Fatal("applyRuntime returned no hubExtension")
		}
		c := requireOneIMessage(t, h)
		if _, ok := c.(*proc.Conn); !ok {
			t.Fatalf("intermediate imessage connector is %T, want *proc.Conn", c)
		}
		if h.connectors.Enabled(imessagewire.ID) {
			t.Fatal("even with AI on the package must register off until the bridge/fence are ready")
		}
		h.applyIMessage()
		if !h.connectors.Enabled(imessagewire.ID) {
			t.Fatal("with AI on the reconciliation must release the package registry switch")
		}
		if h.imessageHeld(imessagewire.ID) {
			t.Fatal("imessageHeld must be false after the AI-on bridge is published")
		}
	})
}

// TestIMessageProviderAIOffRollbackRestoresBuiltin is the reverse hand-off regression: an AI-off package leaves the
// registry imessage switch off (the host hold). Rolling the row back to the built-in atomically Replace's the
// package conn with the module Remote; Registry.Replace inherits the id's off state, so the reconciliation must
// reapply the stored generic switch and leave the built-in enabled (its own AI flag still false, enforcing
// Hand-to-Persona inside the module as before).
func TestIMessageProviderAIOffRollbackRestoresBuiltin(t *testing.T) {
	needsIMessageModule(t)
	ctx := context.Background()

	h := builtinIMessageConnectorHub(t, "")
	imessageStopProviderCleanup(t, h)
	reg := installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	if code, out := imessagePutAI(t, h, false); code != http.StatusOK {
		t.Fatalf("PUT ai=false on the package: %d %v", code, out)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("precondition: the AI-off package is held off")
	}
	if c := requireOneIMessage(t, h); func() bool { _, ok := c.(*proc.Conn); return !ok }() {
		t.Fatalf("precondition: package connector is %T, want *proc.Conn", c)
	}

	back, err := reg.Rollback(ctx, imessageExtensionID, "test")
	if err != nil {
		t.Fatalf("rollback to the built-in: %v", err)
	}
	if back.Record.Source != "builtin" {
		t.Fatalf("rollback row source = %q, want builtin", back.Record.Source)
	}
	c := requireOneIMessage(t, h)
	r, ok := c.(imessagewire.Remote)
	if !ok {
		t.Fatalf("after rollback the imessage connector is %T, want imessagewire.Remote", c)
	}
	if !h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the package->built-in rollback inherited the AI-off hold and left the built-in Messages connector disabled")
	}
	if st := connector.StatusOf(ctx, c); st.State == connector.StateDisabled {
		t.Fatalf("the restored built-in connector reports disabled: %+v", st)
	}
	if r.AI() {
		t.Error("the restored built-in Remote must keep the stored Hand-to-Persona off choice (enforced in-module)")
	}

	code, out := call(t, h.routes(), http.MethodGet, "/api/v1/connectors", h.cfg.Token, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/connectors after rollback: %d %v", code, out)
	}
	row := connectorRowByID(t, out, imessagewire.ID)
	if row["enabled"] != true {
		t.Errorf("rollback connectors row enabled = %v, want true (the stored generic switch is restored)", row["enabled"])
	}
}

// TestIMessageProviderAIAtomicSnapshotRace hammers the lock-free provider reads (nodes.call content/list gate,
// imessageHeld, the /api/v1/imessage surface Detail and the connectors list projection) while another goroutine
// replaces the bridge with fresh readers (alternating AI) and clears it (removal/shutdown). Run under -race; the
// atomic.Pointer publication and single-snapshot gate must keep the detector clean.
func TestIMessageProviderAIAtomicSnapshotRace(t *testing.T) {
	wasBuiltin := fakeNodesBuiltin
	fakeNodesBuiltin = true
	t.Cleanup(func() { fakeNodesBuiltin = wasBuiltin })

	rec := &imessageRouteRecorder{}
	h, _, _ := imessageAIHoldHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	chatsRaw, _ := json.Marshal(map[string]any{"machine": "mac", "method": imessagewire.MethodChats,
		"params": map[string]string{"keep": imessagewire.KeepContacts}})
	listRaw, _ := json.Marshal(map[string]any{"machine": "mac", "method": imessagewire.MethodList,
		"params": map[string]any{}})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 120 && ctx.Err() == nil; j++ {
				_, _ = h.nodesCall(ctx, imessagewire.ID, chatsRaw)
				_, _ = h.nodesCall(ctx, imessagewire.ID, listRaw)
				_ = h.imessageHeld(imessagewire.ID)
				if s := h.imessageSurface(); s != nil {
					_ = s.Detail(ctx, "zh-Hans")
				}
				_ = h.listedConnectors(ctx, false)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 24 && ctx.Err() == nil; j++ {
			if err := h.imessageSettingsMu.lock(ctx); err != nil {
				return
			}
			if j%3 == 2 {
				h.replaceIMessageProviderLocked(nil) // package removal / manager shutdown clear
			} else {
				r := newProviderReader(h, "mac", "示例 Mac")
				r.SetAI(j%2 == 0)
				h.replaceIMessageProviderLocked(r)
			}
			h.applyIMessageHold(ctx) // production order: imessageSettingsMu held -> connectorChange.mu
			h.imessageSettingsMu.unlock()
		}
	}()
	wg.Wait()

	// The shutdown path clears the bridge exactly as Manager.Run end does.
	h.stopIMessageProviderForShutdown()
}
