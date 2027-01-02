package models

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type discoveredSettingsHost struct {
	*reviewPlanHost
}

func (h *discoveredSettingsHost) SavedLauncher(context.Context) (string, bool) { return "", true }
func (h *discoveredSettingsHost) SameMachine(a, b string) bool                 { return a == b }
func (h *discoveredSettingsHost) Canonical(m string) string                    { return m }
func (h *discoveredSettingsHost) DeviceLayer() DeviceLayer                     { return nil }
func (h *discoveredSettingsHost) PhysicalDeviceLayer() DeviceLayer             { return nil }
func (h *discoveredSettingsHost) HistoryTimeout() time.Duration                { return time.Second }
func (h *discoveredSettingsHost) TaskViews(context.Context) []assistantwire.TaskView {
	return nil
}

func newDiscoveredSettingsComponent(t *testing.T) (*Component, *reviewPlanHost) {
	t.Helper()
	_, baseHost := newReviewCodeComponent(t)
	planHost := &reviewPlanHost{reviewCodeHost: baseHost}
	planHost.mux = http.NewServeMux()
	h := &discoveredSettingsHost{reviewPlanHost: planHost}
	c := New(h)
	c.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "key")))
	c.discoveredAllowAll = false
	planHost.base.SetDevices(
		assistantwire.Device{ID: "box-a", Name: "Workstation A", Online: true},
		assistantwire.Device{ID: "box-b", Name: "Workstation B", Online: true},
	)
	c.models.Zshrc = map[string][]proto.Launcher{
		"box-a": {
			{Name: "claude", Agent: "claude", Source: "builtin"},
			{Name: "cursor", DisplayName: "Cursor", Agent: "cursor", Source: "zshrc"},
			{Name: "custom-wrap", DisplayName: "Custom Wrapper", Agent: "claude", Source: "path", Path: "~/bin/custom-wrap", BaseURL: "https://api.example.test", Model: "model-x"},
			{Name: "shell-alias", Agent: "codex", Source: "zshrc", ShellKind: proto.LauncherShellAlias},
			{Name: "dup-cli", Agent: "claude", Source: "path", Path: "~/bin/dup-cli"},
			{Name: "dup-cli", Agent: "claude", Source: "zshrc", ShellKind: proto.LauncherShellFunction},
			{Name: "dsh", DisplayName: "DSH Runtime", Agent: "dsh", Source: "dsh"},
			{Name: "hidden-cli", Agent: "claude", Source: "path", Path: "~/bin/hidden-cli"},
		},
		"box-b": {
			{Name: "pi", Agent: "pi", Source: "zshrc", ShellKind: proto.LauncherShellFunction},
		},
	}
	if err := h.Store().PutSetting(t.Context(), "launchers.hidden", []string{"hidden-cli"}); err != nil {
		t.Fatal(err)
	}
	return c, planHost
}

func TestDiscoveredOptInSettingGetAndPrepareApply(t *testing.T) {
	c, h := newDiscoveredSettingsComponent(t)
	ctx := t.Context()

	rawGet, err := c.GetDiscoveredOptInSetting(ctx)
	if err != nil {
		t.Fatalf("GetDiscoveredOptInSetting: %v", err)
	}
	var view discoveredSettingGetView
	if err := json.Unmarshal([]byte(rawGet), &view); err != nil {
		t.Fatalf("unmarshal get view: %v\n%s", err, rawGet)
	}
	foundWrap := false
	for _, tool := range view.Tools {
		if tool.Machine == "box-a" && tool.Launcher == "custom-wrap" {
			foundWrap = true
			if tool.Path != "~/bin/custom-wrap" || tool.BaseURL != "https://api.example.test" || tool.Model != "model-x" || tool.Enabled {
				t.Fatalf("unexpected custom-wrap tool view: %+v", tool)
			}
		}
		if tool.Launcher == "claude" || tool.Launcher == "cursor" {
			t.Fatalf("core launcher %q must not appear in discovered tools: %+v", tool.Launcher, tool)
		}
	}
	if !c.IsDiscoveredAllowed(ctx, "box-a", proto.Launcher{Name: "cursor", Agent: "cursor", Source: "zshrc", DisplayName: "Cursor"}) {
		t.Fatal("core cursor launcher must be allowed without opt-in")
	}
	if !foundWrap {
		t.Fatalf("custom-wrap missing from get view: %+v", view.Tools)
	}

	// Enable via machine display name.
	prop, err := c.PrepareDiscoveredOptInSetting(ctx, json.RawMessage(`{"machine":"Workstation A","launcher":"custom-wrap","enabled":true,"reason":"owner asked in chat"}`))
	if err != nil {
		t.Fatalf("PrepareDiscoveredOptInSetting enable: %v", err)
	}
	if !prop.HasApply() {
		t.Fatal("expected apply func for enable proposal")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		card := prop.CardText(lang)
		if strings.Contains(card, "box-a") {
			t.Errorf("lang=%s card shows the raw computer ID: %q", lang, card)
		}
		for _, want := range []string{"Workstation A", "Custom Wrapper (custom-wrap)", "~/bin/custom-wrap", "https://api.example.test"} {
			if !strings.Contains(card, want) {
				t.Errorf("lang=%s card %q missing %q", lang, card, want)
			}
		}
	}
	if !strings.Contains(prop.PreviewBefore(), "enabled: false") || !strings.Contains(prop.PreviewAfter(), "enabled: true") ||
		!strings.Contains(prop.PreviewBefore(), "machine: box-a\n") || !strings.Contains(prop.PreviewAfter(), "machine: box-a\n") {
		t.Fatalf("unexpected before/after preview:\nbefore=%s\nafter=%s", prop.PreviewBefore(), prop.PreviewAfter())
	}
	// Before Apply, launcher must remain disallowed.
	if c.IsDiscoveredAllowed(ctx, "box-a", proto.Launcher{Name: "custom-wrap", Source: "path", Agent: "claude"}) {
		t.Fatal("prepare must not mutate opt-in state before Apply")
	}

	appliedText, err := prop.Apply(ctx)
	if err != nil {
		t.Fatalf("Apply enable: %v", err)
	}
	if !strings.Contains(appliedText, "Enabled") || !strings.Contains(appliedText, "custom-wrap") {
		t.Fatalf("unexpected apply text: %q", appliedText)
	}
	if h.profileChanges == 0 {
		t.Fatal("expected ProfileChanged refresh on opt-in update")
	}
	if !c.IsDiscoveredAllowed(ctx, "box-a", proto.Launcher{Name: "custom-wrap", Source: "path", Agent: "claude"}) {
		t.Fatal("custom-wrap should be allowed after Apply")
	}

	// Repeating enable is a no-op with no apply callback.
	noop, err := c.PrepareDiscoveredOptInSetting(ctx, json.RawMessage(`{"machine":"box-a","launcher":"custom-wrap","enabled":true}`))
	if err != nil {
		t.Fatalf("PrepareDiscoveredOptInSetting no-op: %v", err)
	}
	if noop.HasApply() || !strings.Contains(noop.Summary(), "already enabled") {
		t.Fatalf("expected no-op summary, got hasApply=%v summary=%q", noop.HasApply(), noop.Summary())
	}

	// Disable proposal clears access on Apply.
	disableProp, err := c.PrepareDiscoveredOptInSetting(ctx, json.RawMessage(`{"machine":"box-a","launcher":"custom-wrap","enabled":false}`))
	if err != nil {
		t.Fatalf("PrepareDiscoveredOptInSetting disable: %v", err)
	}
	if !disableProp.HasApply() {
		t.Fatal("expected apply func for disable proposal")
	}
	if _, err := disableProp.Apply(ctx); err != nil {
		t.Fatalf("Apply disable: %v", err)
	}
	if c.IsDiscoveredAllowed(ctx, "box-a", proto.Launcher{Name: "custom-wrap", Source: "path", Agent: "claude"}) {
		t.Fatal("custom-wrap should be disallowed after disable Apply")
	}
}

func TestDiscoveredOptInSettingValidationErrors(t *testing.T) {
	c, _ := newDiscoveredSettingsComponent(t)
	ctx := t.Context()

	cases := []struct {
		name    string
		payload string
		wantErr string
	}{
		{"invalid_json", `{`, "invalid value"},
		{"unknown_field", `{"machine":"box-a","launcher":"custom-wrap","enabled":true,"extra":1}`, "invalid value"},
		{"trailing_tokens", `{"machine":"box-a","launcher":"custom-wrap","enabled":true}{}`, "trailing"},
		{"missing_machine", `{"launcher":"custom-wrap","enabled":true}`, "machine is required"},
		{"wildcard_machine", `{"machine":"*","launcher":"custom-wrap","enabled":true}`, "wildcard machine"},
		{"missing_launcher", `{"machine":"box-a","enabled":true}`, "launcher is required"},
		{"wildcard_launcher", `{"machine":"box-a","launcher":"*","enabled":true}`, "wildcard launcher"},
		{"missing_enabled", `{"machine":"box-a","launcher":"custom-wrap"}`, "enabled must be true or false"},
		{"unknown_machine", `{"machine":"box-missing","launcher":"custom-wrap","enabled":true}`, "unknown computer"},
		{"undiscovered_launcher", `{"machine":"box-a","launcher":"does-not-exist","enabled":true}`, "was not found"},
		{"core_launcher", `{"machine":"box-a","launcher":"claude","enabled":true}`, "core or Persona-managed"},
		{"core_cursor_launcher", `{"machine":"box-a","launcher":"cursor","enabled":true}`, "core or Persona-managed"},
		{"ambiguous_source", `{"machine":"box-a","launcher":"dup-cli","enabled":true}`, "multiple sources"},
		{"mismatched_source", `{"machine":"box-a","launcher":"custom-wrap","source":"zshrc","enabled":true}`, "was not found with source"},
		{"hidden_launcher_enable", `{"machine":"box-a","launcher":"hidden-cli","enabled":true}`, "hidden in launchers.hidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := c.PrepareDiscoveredOptInSetting(ctx, json.RawMessage(tc.payload)); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("PrepareDiscoveredOptInSetting(%s) err = %v, want substring %q", tc.payload, err, tc.wantErr)
			}
		})
	}

	// Disambiguating with source succeeds.
	prop, err := c.PrepareDiscoveredOptInSetting(ctx, json.RawMessage(`{"machine":"box-a","launcher":"dup-cli","source":"zshrc","enabled":true}`))
	if err != nil {
		t.Fatalf("disambiguated dup-cli failed: %v", err)
	}
	if !strings.Contains(prop.CardText(i18n.En), "function dup-cli") {
		t.Fatalf("expected shell kind in card text, got %q", prop.CardText(i18n.En))
	}
}

func TestDiscoveredOptInSettingGetScoped(t *testing.T) {
	c, _ := newDiscoveredSettingsComponent(t)
	ctx := t.Context()

	full, err := c.GetDiscoveredOptInSetting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := c.GetDiscoveredOptInSettingScoped(ctx, nil); err != nil || same != full {
		t.Fatalf("nil selector must keep the full read: err=%v same=%v", err, same == full)
	}

	scoped, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"Workstation A","launcher":"custom-wrap"}`))
	if err != nil {
		t.Fatalf("GetScoped: %v", err)
	}
	if len(scoped) >= len(full) {
		t.Fatalf("scoped %d bytes must be smaller than full %d", len(scoped), len(full))
	}
	t.Logf("discovered bytes full=%d scoped=%d", len(full), len(scoped))

	// The registered get entry receives the selector through the settings input context.
	viaCtx, err := c.GetDiscoveredOptInSetting(assistantwire.WithPersonaSettingsGetInput(ctx,
		json.RawMessage(`{"machine":"Workstation A","launcher":"custom-wrap"}`)))
	if err != nil || viaCtx != scoped {
		t.Fatalf("GetDiscoveredOptInSetting through input context err=%v same=%v", err, viaCtx == scoped)
	}
	var view discoveredSettingGetView
	if err := json.Unmarshal([]byte(scoped), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Tools) != 1 || view.Tools[0].Machine != "box-a" || view.Tools[0].Launcher != "custom-wrap" {
		t.Fatalf("scoped tools = %+v", view.Tools)
	}
	if strings.Contains(scoped, "dup-cli") || strings.Contains(scoped, "Workstation B") {
		t.Fatalf("unrelated launchers/machines leaked:\n%s", scoped)
	}

	// The same launcher name under two sources stays distinguishable.
	dup, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-a","launcher":"dup-cli"}`))
	if err != nil {
		t.Fatal(err)
	}
	var dupView discoveredSettingGetView
	if err := json.Unmarshal([]byte(dup), &dupView); err != nil {
		t.Fatal(err)
	}
	sources := map[string]bool{}
	for _, tool := range dupView.Tools {
		sources[tool.Source] = true
	}
	if len(dupView.Tools) != 2 || len(sources) != 2 {
		t.Fatalf("ambiguous launcher should keep both sources: %+v", dupView.Tools)
	}
	one, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-a","launcher":"dup-cli","source":"zshrc"}`))
	if err != nil {
		t.Fatal(err)
	}
	var oneView discoveredSettingGetView
	if err := json.Unmarshal([]byte(one), &oneView); err != nil {
		t.Fatal(err)
	}
	if len(oneView.Tools) != 1 || oneView.Tools[0].Source != "zshrc" {
		t.Fatalf("source filter = %+v", oneView.Tools)
	}

	// A source mismatch gives the bounded source list; a total miss errors and
	// never returns the catalog.
	if _, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-a","launcher":"custom-wrap","source":"zshrc"}`)); err == nil ||
		!strings.Contains(err.Error(), "discovered sources: path") {
		t.Fatalf("source mismatch err = %v", err)
	}
	if missing, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-a","launcher":"does-not-exist"}`)); err == nil {
		t.Fatalf("missing match returned %d bytes instead of an error", len(missing))
	}
	if _, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-missing","launcher":"custom-wrap"}`)); err == nil ||
		!strings.Contains(err.Error(), "unknown computer") {
		t.Fatalf("unknown machine err = %v", err)
	}
	for _, bad := range []string{`{}`, `{"machine":"box-a","launcher":"x","extra":1}`, `{"launcher":123}`} {
		if _, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(bad)); err == nil {
			t.Fatalf("accepted invalid selector %s", bad)
		}
	}
}

func TestDiscoveredOptInSettingGetScopedKeepsWildcardEntries(t *testing.T) {
	c, h := newDiscoveredSettingsComponent(t)
	ctx := t.Context()

	// A machine-wide launcher rule with no source, and a source-wide rule with
	// no launcher, both cover custom-wrap on box-a/path under matchDiscoveredEntry.
	store := discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled: []discoveredOptInEntry{
			{Machine: "*", Launcher: "custom-wrap", Enabled: true, Reason: "machine wildcard"},
			{Machine: "box-a", Source: "path", Enabled: true, Reason: "source wildcard"},
		},
	}
	if err := h.Store().PutSetting(ctx, discoveredOptInKey, store); err != nil {
		t.Fatal(err)
	}

	scoped, err := c.GetDiscoveredOptInSettingScoped(ctx, json.RawMessage(`{"machine":"box-a","launcher":"custom-wrap","source":"path"}`))
	if err != nil {
		t.Fatal(err)
	}
	var view discoveredSettingGetView
	if err := json.Unmarshal([]byte(scoped), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Tools) != 1 || view.Tools[0].Launcher != "custom-wrap" {
		t.Fatalf("tools = %+v", view.Tools)
	}
	if len(view.Entries) != 2 {
		t.Fatalf("entries = %+v, want both wildcard-covering rules", view.Entries)
	}
	sawMachineWildcard, sawSourceWildcard := false, false
	for _, entry := range view.Entries {
		if entry.Machine == "*" && entry.Launcher == "custom-wrap" && entry.Source == "" {
			sawMachineWildcard = true
		}
		if entry.Machine == "box-a" && entry.Launcher == "" && entry.Source == "path" {
			sawSourceWildcard = true
		}
	}
	if !sawMachineWildcard || !sawSourceWildcard {
		t.Fatalf("wildcard rules missing: machine=%v source=%v entries=%+v", sawMachineWildcard, sawSourceWildcard, view.Entries)
	}
}
