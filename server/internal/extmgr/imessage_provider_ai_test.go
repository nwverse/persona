package extmgr

// Hand-to-Persona governs the official Messages package (#16271, slice T16271-7). With the stored imessage.ai
// choice off (or Inbox visibility blocking imessage) the host holds the package's registry switch off at every
// switch site (restoreSwitchesOf, commitConnectorPreferences, applyIMessageHold), so the package connector runs no
// loop, offers no imessage_* tool and feeds no Inbox / knowledge base / catalog; the nodes.call content gate answers
// imessagewire.CodeNotHanded while connector.list stays allowed; the archive fence refuses admissions; and the
// GET /api/v1/connectors row keeps showing the stored generic switch as on with the provider reader's last status
// (never "disabled" because of Hand to Persona alone). The state survives the startup switch restore, and deleting
// the stored data with AI off forgets the source exactly as for the built-in.
//
// The tests reuse the T16271-4 official-package fixture shape (imessage_provider_fixture_test.go) and the
// T16271-6 route hub / canned answers (imessage_provider_routes_test.go). The package hub program in the main hold
// hub is the test binary re-executed as PERSONA_TEST_PLUGIN=imessageai (serveIMessageAIPluginForTest below): it
// serves the connector namespace and appends every method it receives to a log file, so a round that must not reach
// the package can be asserted at the program boundary ("no inbox.collect call reaches the fake program").

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// serveIMessageAIPluginForTest is the PERSONA_TEST_PLUGIN=imessageai program: the official imessage package's hub
// connector program in the hold tests. It records every connector-namespace method to IMESSAGE_AI_CALLS_LOG (one
// method per line) and answers the status / collect / tools reads with the shapes the proc connector decodes.
func serveIMessageAIPluginForTest() {
	logPath := os.Getenv("IMESSAGE_AI_CALLS_LOG")
	var logMu sync.Mutex
	record := func(method string) {
		if logPath == "" {
			return
		}
		logMu.Lock()
		defer logMu.Unlock()
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintln(f, method)
		_ = f.Close()
	}
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{
		ID:      imessagewire.ID,
		Version: imessageTestVersion,
		Namespaces: map[string]pserve.Handler{
			"connector": func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				record(method)
				switch method {
				case "status":
					return map[string]string{"state": "ok", "via": "ssh"}, nil
				case "inbox.collect":
					return map[string]any{"things": []any{}}, nil
				case "tools.list":
					return map[string]any{"tools": []any{}}, nil
				}
				return nil, pserve.UnknownMethod(method)
			},
		},
	})
}

// imessageAIPluginPackage writes the T16271-4-shaped official imessage package whose bin/imessage is the test
// binary running the imessageai recording plugin; every connector call the hub makes to the package is logged.
func imessageAIPluginPackage(t *testing.T, logPath string) string {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=imessageai IMESSAGE_AI_CALLS_LOG=%q exec %q \"$@\"\n", logPath, self)
	if err := os.WriteFile(filepath.Join(dir, "bin", "imessage"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(imessageLike(imessageTestVersion))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// imessageAICallLines reads the recording plugin's method log.
func imessageAICallLines(t *testing.T, logPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read plugin call log: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// imessageAIHoldHub builds the approved-package hold hub with the recording package program and the imessageNode
// fake Mac "mac" answering answer. It drives the production row-change callback (package connector registration
// plus applyIMessageProvider) and stops the provider bridge in cleanup.
func imessageAIHoldHub(t *testing.T, answer func(string, json.RawMessage) (any, error)) (*Manager, *Machine, string) {
	t.Helper()
	h, _ := imessageMarketHub(t)
	m, _ := imessageNode(t, h, answer)
	m.mu.Lock()
	m.online = true
	m.info.Arch = "arm64"
	m.mu.Unlock()

	logPath := filepath.Join(t.TempDir(), "plugin-calls.log")
	dir := imessageAIPluginPackage(t, logPath)
	placeIMessagePackage(t, h, dir, imessageTestVersion)
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	// predecessor=true marks the row as the built-in Messages row's verified successor, as the T16271-5
	// staging helper does: loading a same-id installed row over the built-in slot without that marker is an
	// invalid identity change and the registry disables the row.
	row := officialIMessageRow(imessageTestMarket, true, `{"machines":["mac"]}`)
	if err := h.store.(extension.Store).PutExtension(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	reg := h.extensions.reg
	reg.AllowBuiltinHandoff(imessagewire.ID) // T16271-8 wires this in attachExtensions; the slice tests set it live
	if err := reg.Load(context.Background()); err != nil {
		t.Fatalf("reload registry with the official imessage row: %v", err)
	}
	seedIMessageOfficialMarket(h)
	h.extensions.changed(extension.Change{ID: imessageExtensionID, Kind: "installed"})
	t.Cleanup(func() {
		if err := h.imessageSettingsMu.lock(context.Background()); err == nil {
			h.replaceIMessageProviderLocked(nil)
			h.imessageSettingsMu.unlock()
		}
	})
	return h, m, logPath
}

// waitIMessageProviderStatus waits for the provider bridge's last check to reach want.
func waitIMessageProviderStatus(t *testing.T, h *Manager, want string) {
	t.Helper()
	waitLong(t, "provider status "+want, func() bool {
		s := h.imessageSurface()
		if s == nil {
			return false
		}
		return s.Detail(context.Background(), "zh-Hans").Status == want
	})
}

// imessagePutAI drives PUT /api/v1/imessage/settings {"ai": on} and returns the response code and body.
func imessagePutAI(t *testing.T, h *Manager, on bool) (int, map[string]any) {
	t.Helper()
	body := fmt.Sprintf(`{"ai":%t}`, on)
	return call(t, h.routes(), http.MethodPut, "/api/v1/imessage/settings", h.cfg.Token, body)
}

// imessageNotHanded asserts err is the nodes.call not_handed rpc error.
func imessageNotHanded(t *testing.T, err error) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != imessagewire.CodeNotHanded {
		t.Fatalf("nodes.call err = %v, want *rpc.Error code %q", err, imessagewire.CodeNotHanded)
	}
}

// (a) AI off through the real route: the registry switch is held off, no imessage tool is offered, an Inbox round
// reads nothing from the package (no inbox.collect reaches its program), the archive fence refuses admissions, and
// the connectors row keeps the stored switch on with the reader's ok status.
func TestIMessageProviderAIHoldOff(t *testing.T) {
	rec := &imessageRouteRecorder{}
	h, _, logPath := imessageAIHoldHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	// Precondition: Hand to Persona starts on (the stored choice is absent => on) and the generic switch is on.
	if !h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("precondition: the package connector is enabled with Hand to Persona on")
	}
	if code, out := imessagePutAI(t, h, false); code != http.StatusOK || out["ai"] != false {
		t.Fatalf("PUT ai=false: %d %v", code, out)
	}

	// The effective registry switch is off: the package connector runs no registry loop and its tools are not
	// offered (Tools only lists connectors whose status is ok).
	if h.connectors.Enabled(imessagewire.ID) {
		t.Error("the registry switch stayed enabled after Hand to Persona off")
	}
	for _, tl := range h.connectors.Tools(context.Background()) {
		if strings.HasPrefix(tl.Name, imessagewire.ID+"_") {
			t.Errorf("an imessage tool is offered while held: %s", tl.Name)
		}
	}

	// An Inbox round includes imessage as an Off source with no things, and the package hub program never receives
	// inbox.collect (the registry status gate skips Collect before the proc call).
	a := withAssistant(h)
	before := len(imessageAICallLines(t, logPath))
	if err := h.collectInbox(context.Background(), roundFull); err != nil {
		t.Fatalf("collectInbox: %v", err)
	}
	rounds := a.got(assistantwire.MethodInboxCollected)
	if len(rounds) == 0 {
		t.Fatal("the Inbox round did not reach the assistant")
	}
	var round assistantwire.InboxRound
	if err := json.Unmarshal(rounds[len(rounds)-1], &round); err != nil {
		t.Fatal(err)
	}
	src, ok := sourceIn(round, imessagewire.ID)
	if !ok {
		t.Fatalf("the round has no imessage source: %+v", round.Sources)
	}
	if !src.Off || len(src.Things) != 0 {
		t.Errorf("held imessage source = Off=%v things=%d, want Off with no things", src.Off, len(src.Things))
	}
	for _, line := range imessageAICallLines(t, logPath)[before:] {
		if strings.Contains(line, "inbox.collect") {
			t.Errorf("inbox.collect reached the held package program: %q", line)
		}
	}
	if all := imessageAICallLines(t, logPath); slicesContains(all, "inbox.collect") {
		t.Errorf("inbox.collect reached the package program at any point while AI is off: %v", all)
	}

	// The archive fence is retired with AI off: a knowledge-base archive admission is refused.
	if _, err := h.imessageArchive.snapshot(context.Background()); !errors.Is(err, errIMessageArchiveRetired) {
		t.Errorf("archive fence snapshot = %v, want %v", err, errIMessageArchiveRetired)
	}

	// The Settings › Connectors row never shows disabled because of Hand to Persona alone: the stored generic
	// switch is presented as enabled and the status is the provider reader's last ok check with the Mac name.
	code, out := call(t, h.routes(), http.MethodGet, "/api/v1/connectors", h.cfg.Token, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/connectors: %d %v", code, out)
	}
	row := connectorRowByID(t, out, imessagewire.ID)
	if row["enabled"] != true {
		t.Errorf("row enabled = %v, want true (the stored generic switch stays on)", row["enabled"])
	}
	if row["status"] != string(imessagewire.ReaderStateOK) {
		t.Errorf("row status = %v, want the last check %q (row %v)", row["status"], imessagewire.ReaderStateOK, row)
	}
	if row["account"] != "示例 Mac" {
		t.Errorf("row account = %v, want the Mac display name 示例 Mac", row["account"])
	}
	if row["via"] != "ssh" {
		t.Errorf("row via = %v, want the last check's via ssh", row["via"])
	}
}

// slicesContains is a small local helper (the package already imports slices in other files; this keeps the test
// file self-contained for the log-line check).
func slicesContains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// (b) Hand to Persona on (the default with no stored choice) leaves the package connector's registry switch on.
func TestIMessageProviderAIHoldOn(t *testing.T) {
	h, _ := imessageProviderRouteHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	if !h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the package connector must be enabled with Hand to Persona on")
	}
	if held := h.imessageHeld(imessagewire.ID); held {
		t.Fatal("imessageHeld = true with AI on and no visibility block")
	}
	// The generic row reports the stored switch on; its status is the package connector's own (the sleep fixture
	// program does not speak the protocol, so this assertion only pins the switch, not the program status).
	code, out := call(t, h.routes(), http.MethodGet, "/api/v1/connectors", h.cfg.Token, "")
	if code != http.StatusOK {
		t.Fatalf("GET /connectors: %d %v", code, out)
	}
	row := connectorRowByID(t, out, imessagewire.ID)
	if row["enabled"] != true {
		t.Errorf("on-state row enabled = %v, want true", row["enabled"])
	}
}

// (c) The generic Settings › Connectors switch keeps its meaning while Hand to Persona is on: off persists and
// switches the registry off; back on restores it. The Hand-to-Persona hold only adds a further condition. The
// PUT /api/v1/connectors/{id}/settings response is the single updated row (not the list envelope).
func TestIMessageProviderAIGenericSwitch(t *testing.T) {
	h, _ := imessageProviderRouteHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	mux := h.routes()

	code, rowOff := call(t, mux, http.MethodPut, "/api/v1/connectors/imessage/settings", h.cfg.Token, `{"enabled":false}`)
	if code != http.StatusOK {
		t.Fatalf("generic off: %d %v", code, rowOff)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the generic switch off did not disable the connector")
	}
	if rowOff["enabled"] != false || rowOff["status"] != connector.StateDisabled {
		t.Errorf("generic-off row: enabled=%v status=%v, want false/disabled", rowOff["enabled"], rowOff["status"])
	}

	code, rowOn := call(t, mux, http.MethodPut, "/api/v1/connectors/imessage/settings", h.cfg.Token, `{"enabled":true}`)
	if code != http.StatusOK {
		t.Fatalf("generic on: %d %v", code, rowOn)
	}
	if !h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the generic switch back on did not enable the connector")
	}
	if rowOn["enabled"] != true {
		t.Errorf("generic-on row enabled = %v, want true", rowOn["enabled"])
	}
}

// (d) The nodes.call content gate: with Hand to Persona off, connector.chats with keep=contacts answers
// not_handed (and the other content methods too); connector.list stays allowed; with AI back on the content read
// is forwarded to the Mac. The hub is the race-clean T16271-7 hold hub (no extension restart, market state seeded
// before the row-change callback); fakeNodesBuiltin makes the imessageNode fake unwrap plugin.node.call.
func TestIMessageProviderAINodesCallGate(t *testing.T) {
	ctx := context.Background()
	wasBuiltin := fakeNodesBuiltin
	fakeNodesBuiltin = true
	t.Cleanup(func() { fakeNodesBuiltin = wasBuiltin })
	rec := &imessageRouteRecorder{}
	h, _, _ := imessageAIHoldHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))

	callNodes := func(method string, params any) (any, error) {
		raw, _ := json.Marshal(map[string]any{"machine": "mac", "method": method, "params": params})
		return h.nodesCall(ctx, imessagewire.ID, raw)
	}
	// AI on by default (empty stored choice): list and contact-scoped content reads are allowed and forwarded.
	if _, err := callNodes(imessagewire.MethodList, map[string]any{}); err != nil {
		t.Fatalf("connector.list while on: %v", err)
	}
	if _, err := callNodes(imessagewire.MethodChats, map[string]string{"keep": imessagewire.KeepContacts}); err != nil {
		t.Fatalf("connector.chats keep=contacts while on: %v", err)
	}

	if code, out := imessagePutAI(t, h, false); code != http.StatusOK {
		t.Fatalf("PUT ai=false: %d %v", code, out)
	}
	for _, method := range []string{imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch} {
		_, err := callNodes(method, map[string]string{"keep": imessagewire.KeepContacts})
		imessageNotHanded(t, err)
	}
	// Status reads are not content: connector.list remains allowed while held.
	if _, err := callNodes(imessagewire.MethodList, map[string]any{}); err != nil {
		t.Fatalf("connector.list while held must stay allowed: %v", err)
	}
	// Re-enabling Hand to Persona releases the gate.
	if code, out := imessagePutAI(t, h, true); code != http.StatusOK {
		t.Fatalf("PUT ai=true: %d %v", code, out)
	}
	if _, err := callNodes(imessagewire.MethodChats, map[string]string{"keep": imessagewire.KeepContacts}); err != nil {
		t.Fatalf("connector.chats after re-enable: %v", err)
	}
}

// (e) Inbox visibility naming imessage blocks the source: imessageHeld is true even with the AI atomic on,
// enforceIMessageVisibility turns the surface AI off and applies the registry hold, and nodes.call answers
// not_handed.
func TestIMessageProviderAIVisibilityBlocks(t *testing.T) {
	ctx := context.Background()
	h, _, _ := imessageAIHoldHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	h.cfg.Inbox.Visibility = &assistantwire.InboxVisibilityConfig{
		Sources:     []string{imessagewire.ID},
		DirectChats: true,
	}
	if !h.inboxVisibilityBlocksSource(imessagewire.ID) {
		t.Fatal("precondition: visibility config must block imessage")
	}
	if !h.imessageHeld(imessagewire.ID) {
		t.Fatal("imessageHeld must be true while visibility blocks the source")
	}
	h.enforceIMessageVisibility()
	if p := h.imessageProviderSnapshot(); p == nil || p.AI() {
		t.Error("enforceIMessageVisibility must set the provider surface AI off")
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Error("the visibility block must hold the registry switch off")
	}
	raw, _ := json.Marshal(map[string]any{"machine": "mac", "method": imessagewire.MethodChats,
		"params": map[string]string{"keep": imessagewire.KeepContacts}})
	_, err := h.nodesCall(ctx, imessagewire.ID, raw)
	imessageNotHanded(t, err)
}

// (f) A restart with imessage.ai=false stored restores the hold from restoreConnectorSwitches: the startup order
// runs applyIMessage (which builds the bridge with the stored choice and applies the hold) and then
// restoreConnectorSwitches -> restoreSwitchesOf, whose effective value is the stored generic switch AND the hold.
func TestIMessageProviderAIRestoreSwitches(t *testing.T) {
	ctx := context.Background()
	h, _ := imessageMarketHub(t)
	imessageNode(t, h, imessageStatusAnswer("ok"))
	if err := h.store.PutSetting(ctx, imessageAIKey, false); err != nil {
		t.Fatal(err)
	}
	installOfficialIMessageRow(t, h, `{"machines":["mac"]}`)
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the install reconciliation with stored ai=false must already hold the switch off")
	}
	// A restart's switch restore starts from the registered default (the generic switch was applied at connector
	// registration before applyIMessage); re-run the exact startup restore and require the hold to win.
	if err := h.connectors.SetEnabled(imessagewire.ID, true); err != nil {
		t.Fatal(err)
	}
	h.restoreConnectorSwitches(ctx)
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("restoreConnectorSwitches restored the connector on despite stored imessage.ai=false")
	}
	if !h.imessageHeld(imessagewire.ID) {
		t.Fatal("the restored state must report imessageHeld")
	}
}

// (g) DELETE /api/v1/imessage/data with Hand to Persona off forgets the source through the same surface and
// assistant calls as the built-in: the KB and Inbox forget calls name source imessage and the route returns the
// counts.
func TestIMessageProviderAIDeleteForgets(t *testing.T) {
	h, _ := imessageProviderRouteHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	a := withAssistant(h)
	a.on(assistantwire.MethodKBForget, func(json.RawMessage) (any, error) {
		return assistantwire.KBForgotten{Chats: 1, People: 1}, nil
	})
	a.on(assistantwire.MethodInboxForget, func(json.RawMessage) (any, error) {
		return map[string]any{"deleted": 1}, nil
	})
	mux := h.routes()

	if code, out := imessagePutAI(t, h, false); code != http.StatusOK {
		t.Fatalf("PUT ai=false: %d %v", code, out)
	}
	code, out := call(t, mux, http.MethodDelete, "/api/v1/imessage/data", h.cfg.Token, "")
	if code != http.StatusOK || out["chats"] != float64(1) || out["people"] != float64(1) || out["inbox"] != float64(1) {
		t.Fatalf("DELETE data with AI off: %d %v", code, out)
	}
	for _, method := range []string{assistantwire.MethodKBForget, assistantwire.MethodInboxForget} {
		got := a.got(method)
		if len(got) != 1 || !strings.Contains(string(got[0]), `"source":"imessage"`) {
			t.Errorf("%s calls = %v, want one call naming source imessage", method, got)
		}
	}
}

// The positive control for the recording plugin: with Hand to Persona on, a full Inbox round does call
// inbox.collect on the package program and the imessage source is read (not Off), proving the negative assertion
// in TestIMessageProviderAIHoldOff observes a real boundary rather than a broken fixture.
func TestIMessageProviderAIInboxCollectsWhenOn(t *testing.T) {
	h, _, logPath := imessageAIHoldHub(t, imessageStatusAnswer("ok"))
	waitIMessageProviderStatus(t, h, string(imessagewire.ReaderStateOK))
	waitLong(t, "package connector status ok", func() bool {
		c := h.connectors.Get(imessagewire.ID)
		return c != nil && connector.StatusOf(context.Background(), c).State == connector.StateOK
	})
	withAssistant(h)
	if err := h.collectInbox(context.Background(), roundFull); err != nil {
		t.Fatalf("collectInbox with AI on: %v", err)
	}
	waitLong(t, "inbox.collect recorded", func() bool {
		return slicesContains(imessageAICallLines(t, logPath), "inbox.collect")
	})
}

// --- Fail-closed transitions, synchronized hand-offs and the atomic bridge race ---
//
// The regressions below are the Round-1 GPT verifier findings for PR #23067 (slice T16271-7), folded into this
// feature's test file per docs/operations/testing.md ("Test files by feature", #22918). They guard the same
// Hand-to-Persona hold as the cases above:
//
//   - the hold is applied immediately after every SetAI(false), before a fallible store write or archive fence
//     operation can return early (fail-closed);
//   - the built-in -> package forward hand-off registers the package off until the archive fence and the provider
//     bridge are reconciled (synchronized intermediate observation);
//   - the AI-off package -> built-in rollback must not inherit the registry hold and leave the module Remote
//     falsely disabled;
//   - the provider bridge pointer is published atomically and a race overlaps nodes.call / settings reads with
//     provider replacement and shutdown.
//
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

// --- Round 2 blocking finding: the pre-bridge restore must never enable the package switch mid-restore ---
//
// In the approved pre-bridge case the provider bridge is still nil when addExtensionConnector runs the preference
// restore, so imessageHeld is false and the default generic switch reads on. The Round-1 code let
// restoreSwitchesOf call Registry.SetEnabled(true) at that point; on a registry that is already Started (a runtime
// row change, unlike startup before Registry.Start) SetEnabled -> startOneLocked launches the package's Run and
// Watch workers immediately, and only the post-restore force-off cancelled them after the interval. The fix passes
// an explicit registration hold into the restore so the main switch computes off for the whole restoration.

// imessagePreBridgeWorkerProbe is a counting Runner+Events connector used to observe whether the registry starts a
// worker during a restore. Its Run/Watch signal an entered channel and block until their context is cancelled.
type imessagePreBridgeWorkerProbe struct {
	id           string
	runStarted   atomic.Int32
	watchStarted atomic.Int32
	runEntered   chan struct{}
	watchEntered chan struct{}
}

func newIMessagePreBridgeWorkerProbe(id string) *imessagePreBridgeWorkerProbe {
	return &imessagePreBridgeWorkerProbe{
		id:           id,
		runEntered:   make(chan struct{}, 1),
		watchEntered: make(chan struct{}, 1),
	}
}

func (p *imessagePreBridgeWorkerProbe) ID() string   { return p.id }
func (p *imessagePreBridgeWorkerProbe) Name() string { return "Messages pre-bridge worker probe" }
func (p *imessagePreBridgeWorkerProbe) Manifest() connector.Manifest {
	// It implements Events (Watch), so Check requires CapEvents; it implements no Accounts/Inbox/Archive interface.
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapEvents}}
}
func (p *imessagePreBridgeWorkerProbe) Run(ctx context.Context) {
	p.runStarted.Add(1)
	select {
	case p.runEntered <- struct{}{}:
	default:
	}
	<-ctx.Done()
}
func (p *imessagePreBridgeWorkerProbe) Watch(ctx context.Context, _ func(connector.Scope)) error {
	p.watchStarted.Add(1)
	select {
	case p.watchEntered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

// TestIMessageProviderPreBridgeHoldNoWorkerDuringRestore is the synchronized regression for the Round-2
// fail-open interval. It mirrors addExtensionConnector's registration sequence (StartOff then Add into an
// already-Started registry) with a counting Run/Watch probe and drives the same restore entry with the explicit
// pre-bridge hold. The held restore must leave the switch off and start neither worker; a positive control running
// the identical restore without the hold (the old nil-bridge calculation) must start both, proving the probe sees
// the worker start the bug produced.
func TestIMessageProviderPreBridgeHoldNoWorkerDuringRestore(t *testing.T) {
	const id = imessagewire.ID
	h := newTestManager(t)
	reg := connector.NewRegistry(nil)
	runCtx, cancelRun := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancelRun()
		reg.Stop()
	})
	reg.Start(runCtx, func(string, connector.Scope) {}, func(string, ...any) {})
	h.connectors = reg
	if h.imessageProviderSnapshot() != nil {
		t.Fatal("precondition: no imessage provider bridge in the pre-bridge window")
	}

	probe := newIMessagePreBridgeWorkerProbe(id)
	// Mirror addExtensionConnector: StartOff marks the id off before registration; Add inherits it and must not
	// launch the probe even though the registry is Started.
	reg.StartOff(id)
	if err := reg.Add(probe); err != nil {
		t.Fatalf("add pre-bridge probe: %v", err)
	}
	if reg.Enabled(id) {
		t.Fatal("precondition: the probe registers off after StartOff")
	}

	// Empty settings: the generic switch has no stored choice, so connectorOn defaults to true (the finding's case).
	cs := connectorSettings{}
	ch := h.connectorChange(id)

	// The fixed production path: the explicit pre-bridge hold is passed into the restore.
	h.restoreConnectorPreferences(probe, cs, nil, ch, true)
	if reg.Enabled(id) {
		t.Fatal("the pre-bridge-held restore left the registry switch enabled")
	}
	if got := probe.runStarted.Load(); got != 0 {
		t.Errorf("Run worker started during the held restoration: %d start(s)", got)
	}
	if got := probe.watchStarted.Load(); got != 0 {
		t.Errorf("Watch worker started during the held restoration: %d start(s)", got)
	}
	// Drain any wrongly-launched worker's entry signal for a bounded window; the held path must stay silent.
	select {
	case <-probe.runEntered:
		t.Fatal("the Run worker entered during the held restoration")
	case <-probe.watchEntered:
		t.Fatal("the Watch worker entered during the held restoration")
	case <-time.After(250 * time.Millisecond):
	}

	// Positive control: the same restore without the explicit hold reproduces the Round-1 calculation (nil bridge
	// => imessageHeld false; default generic switch on) and must enable the id and start both workers.
	h.restoreConnectorPreferences(probe, cs, nil, ch, false)
	if !reg.Enabled(id) {
		t.Fatal("positive control: the unheld restore should enable the default-on switch")
	}
	waitLong(t, "pre-bridge probe Run start", func() bool { return probe.runStarted.Load() == 1 })
	waitLong(t, "pre-bridge probe Watch start", func() bool { return probe.watchStarted.Load() == 1 })
	select {
	case <-probe.runEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("positive control: the Run entry signal was not observed")
	}
	select {
	case <-probe.watchEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("positive control: the Watch entry signal was not observed")
	}
	if err := reg.SetEnabled(id, false); err != nil {
		t.Fatalf("positive control switch off: %v", err)
	}
}

// imessageAIPreBridgeStagedHub stages the approved recording Messages package exactly like imessageAIHoldHub but
// does NOT fire the row-change callback, so the caller can drive applyRuntime (the registration half) and
// applyIMessage (fence + bridge + hold release) separately to observe the pre-bridge interval.
func imessageAIPreBridgeStagedHub(t *testing.T, answer func(string, json.RawMessage) (any, error)) (*Manager, *Machine, string) {
	t.Helper()
	h, _ := imessageMarketHub(t)
	m, _ := imessageNode(t, h, answer)
	m.mu.Lock()
	m.online = true
	m.info.Arch = "arm64"
	m.mu.Unlock()

	logPath := filepath.Join(t.TempDir(), "plugin-calls.log")
	dir := imessageAIPluginPackage(t, logPath)
	placeIMessagePackage(t, h, dir, imessageTestVersion)
	key := newMarketKey(t)
	useOfficialMarket(t, "github:example/plugins", key.text)
	row := officialIMessageRow(imessageTestMarket, true, `{"machines":["mac"]}`)
	if err := h.store.(extension.Store).PutExtension(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	reg := h.extensions.reg
	reg.AllowBuiltinHandoff(imessagewire.ID)
	if err := reg.Load(context.Background()); err != nil {
		t.Fatalf("reload registry with the official imessage row: %v", err)
	}
	seedIMessageOfficialMarket(h)
	return h, m, logPath
}

// TestIMessageProviderPreBridgeHandOffNoPackageCall drives the real production hand-off halves with the recording
// package. During the applyRuntime registration half (before the applyIMessage tail reconciles the fence and
// bridge and releases the hold) the package's connector program must receive no connector-namespace call: the
// explicit pre-bridge hold keeps the proc.Conn's Run/Watch from starting. After applyIMessage with Hand to Persona
// on by default the release starts the package loop and its refresh reaches the recording program (positive
// control), proving the empty log in the interval is a real boundary rather than a dead fixture.
func TestIMessageProviderPreBridgeHandOffNoPackageCall(t *testing.T) {
	ctx := context.Background()
	rec := &imessageRouteRecorder{}
	h, _, logPath := imessageAIPreBridgeStagedHub(t, rec.answer(true, "", imessageChatsPage, imessageProviderMessagesPage))
	imessageStopProviderCleanup(t, h)

	if _, hp := h.extensions.applyRuntime(ctx, imessageExtensionID, nil); hp == nil {
		t.Fatal("applyRuntime returned no hubExtension")
	}
	c := requireOneIMessage(t, h)
	if _, ok := c.(*proc.Conn); !ok {
		t.Fatalf("pre-bridge imessage connector is %T, want *proc.Conn", c)
	}
	if h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("the package connector is enabled in the pre-bridge window before reconciliation")
	}
	if lines := imessageAICallLines(t, logPath); len(lines) != 0 {
		t.Fatalf("the recording package received connector calls during pre-bridge restoration: %v", lines)
	}

	// The changed tail: initialize the fence, publish the AI-on bridge and apply the hold, which releases the
	// registry switch to the stored default (generic on, Hand to Persona on).
	h.applyIMessage()
	waitLong(t, "recording package connector calls after the hold release", func() bool {
		return slicesContains(imessageAICallLines(t, logPath), "status")
	})
	if !h.connectors.Enabled(imessagewire.ID) {
		t.Fatal("after AI-on reconciliation the package connector must be released enabled")
	}
}
