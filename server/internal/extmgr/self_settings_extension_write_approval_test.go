package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func extensionWriteApprovalSettingsHub(t *testing.T) (*Manager, *extensionStore) {
	t.Helper()
	h, store := extensionTestHub(t)
	reg := h.extensions.reg

	addBuiltin := func(id, name, manifestJSON string) {
		t.Helper()
		m, err := extension.Parse([]byte(manifestJSON))
		if err != nil {
			t.Fatalf("parse %s: %v", id, err)
		}
		if err := reg.AddBuiltin(m, "/opt/"+id, true); err != nil {
			t.Fatalf("AddBuiltin %s: %v", id, err)
		}
	}

	// Eligible: declares a non-outward write mcp_tools item (and an outward one).
	addBuiltin("write-ext", "Write Ext", `{
		"manifest_version": 1,
		"id": "write-ext",
		"name": "Write Ext",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {"linux-amd64": "bin/ext", "darwin-arm64": "bin/ext"}},
		"contributes": {
			"mcp_tools": [
				{"id": "writeext_save", "access": "write", "description": "Save a note", "input_schema": {"type": "object", "properties": {}}},
				{"id": "writeext_send", "access": "write", "audience": "human_external", "visible_text_fields": ["text"], "description": "Send external message", "input_schema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}}
			]
		}
	}`)
	// Not eligible: read-only mcp_tools.
	addBuiltin("read-ext", "Read Ext", `{
		"manifest_version": 1,
		"id": "read-ext",
		"name": "Read Ext",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {"linux-amd64": "bin/ext", "darwin-arm64": "bin/ext"}},
		"contributes": {
			"mcp_tools": [
				{"id": "readext_find", "access": "read", "description": "Find notes", "input_schema": {"type": "object", "properties": {}}}
			]
		}
	}`)
	// Not eligible: only outward write mcp_tools.
	addBuiltin("outward-ext", "Outward Ext", `{
		"manifest_version": 1,
		"id": "outward-ext",
		"name": "Outward Ext",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {"linux-amd64": "bin/ext", "darwin-arm64": "bin/ext"}},
		"contributes": {
			"mcp_tools": [
				{"id": "outwardext_send", "access": "write", "audience": "human_external", "visible_text_fields": ["text"], "description": "Send message", "input_schema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}}
			]
		}
	}`)
	// Read-only (manager.json): must not be exposed even though it has a non-outward write tool.
	fixedManifest, err := extension.Parse([]byte(`{
		"manifest_version": 1,
		"id": "fixed-write-ext",
		"name": "Fixed Write Ext",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {"linux-amd64": "bin/ext", "darwin-arm64": "bin/ext"}},
		"contributes": {
			"mcp_tools": [
				{"id": "fixedwriteext_save", "access": "write", "description": "Save", "input_schema": {"type": "object", "properties": {}}}
			]
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.AddHubJSON(fixedManifest, nil, true); err != nil {
		t.Fatal(err)
	}
	// SourceDev: must not be exposed even though it has a non-outward write tool.
	devDir := declarativePackage(t, `{
		"manifest_version": 1,
		"id": "dev-write-ext",
		"name": "Dev Write Ext",
		"version": "1.0.0",
		"engines": {"extension_protocol": 1},
		"runtime": {"command": {"linux-amd64": "bin/ext", "darwin-arm64": "bin/ext"}},
		"contributes": {
			"mcp_tools": [
				{"id": "devwriteext_save", "access": "write", "description": "Save", "input_schema": {"type": "object", "properties": {}}}
			]
		}
	}`)
	if err := os.MkdirAll(filepath.Join(devDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "bin", "ext"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.AddDev(devDir, nil, nil); err != nil {
		t.Fatal(err)
	}
	return h, store
}

func TestSelfSettingsExtensionWriteApprovalListAndGet(t *testing.T) {
	h, _ := extensionWriteApprovalSettingsHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Listed in HubSettingsList and in the "extension" category.
	out, err := h.hubCall(ctx, extwire.HubSettingsList, nil)
	if err != nil {
		t.Fatalf("HubSettingsList: %v", err)
	}
	raw, _ := json.Marshal(out)
	list := string(raw)
	if !strings.Contains(list, `"key":"extension.write-ext.skip_write_approval"`) {
		t.Fatalf("list missing extension.write-ext.skip_write_approval:\n%s", list)
	}
	for _, forbid := range []string{
		`"key":"extension.read-ext.skip_write_approval"`,
		`"key":"extension.outward-ext.skip_write_approval"`,
		`"key":"extension.fixed-write-ext.skip_write_approval"`,
		`"key":"extension.dev-write-ext.skip_write_approval"`,
	} {
		if strings.Contains(list, forbid) {
			t.Fatalf("list unexpectedly contains %s:\n%s", forbid, list)
		}
	}

	catalog, err := h.ListExtensionSettings(ctx, assistantwire.SettingsFilter{Category: "extension", Query: "skip_write_approval"})
	if err != nil {
		t.Fatalf("ListExtensionSettings: %v", err)
	}
	if len(catalog.Settings) != 1 || catalog.Settings[0].Key != "extension.write-ext.skip_write_approval" || catalog.Settings[0].Category != "extension" {
		t.Fatalf("filtered catalog = %+v, want single extension.write-ext.skip_write_approval", catalog)
	}

	// Default get reports false and explains the outward tool boundary.
	got, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"get","key":"extension.write-ext.skip_write_approval"}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(got, "Write Ext (write-ext) skip_write_approval: false") || !strings.Contains(got, "audience: human_external") {
		t.Fatalf("unexpected get output:\n%s", got)
	}

	// Ineligible, read-only, dev, and unknown keys fail with zero cards.
	for _, key := range []string{
		"extension.read-ext.skip_write_approval",
		"extension.outward-ext.skip_write_approval",
		"extension.fixed-write-ext.skip_write_approval",
		"extension.dev-write-ext.skip_write_approval",
		"extension.missing.skip_write_approval",
	} {
		if _, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"get","key":"`+key+`"}`)); err == nil {
			t.Fatalf("get %s succeeded unexpectedly", key)
		}
		if _, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"set","key":"`+key+`","value":true}`)); err == nil {
			t.Fatalf("set %s succeeded unexpectedly", key)
		}
	}
}

func TestSelfSettingsExtensionWriteApprovalSetCardAuditAndSecurity(t *testing.T) {
	h, store := extensionWriteApprovalSettingsHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var asked []proto.Interaction
	var askedOps []approval.Operation
	answer := func(proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes}
	}
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		asked = append(asked, ix)
		askedOps = append(askedOps, op)
		// Prove autonomous mode can never bypass the owner card for this setting.
		autoCaller := autonomy.EvaluateCallerTrust(autonomy.NewCallerContext(settings.OrchestrationAutonomous, ix.MachineID, ix.SessionID).WithRoles(true, false, false, false))
		if d := autonomy.EvaluatePreparedCard(autoCaller, ix, func() bool { return false }, nil, op); d.Allowed() {
			t.Fatalf("autonomous EvaluatePreparedCard unexpectedly allowed %s (%s)", ix.ToolInput, d.Reason())
		}
		if d := autonomy.EvaluateHubCard(autoCaller, ix, false, func() bool { return false }); d.Allowed() {
			t.Fatalf("autonomous EvaluateHubCard unexpectedly allowed %s (%s)", ix.ToolInput, d.Reason())
		}
		r := answer(ix)
		switch {
		case r.UserAllowed():
			text, err := op.Apply(ctx, r)
			return approval.Outcome{Text: text}, err
		case !op.OwnerOnly && proto.AutonomousAllowed(ix, r, time.Now()):
			text, err := op.Apply(ctx, r)
			return approval.Outcome{Text: text}, err
		case r.UserDenied():
			return approval.Outcome{Text: op.Denied}, nil
		default:
			return approval.Outcome{Text: op.Unanswered}, nil
		}
	}

	callSet := func(raw string) (string, error) {
		return h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(raw))
	}

	// Malformed values fail before any card.
	for _, bad := range []string{`"true"`, `1`, `null`, `[]`, `{}`, `{"skip":true}`} {
		if _, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":` + bad + `}`); err == nil {
			t.Errorf("bad value %s succeeded", bad)
		}
	}
	// grant_scope is rejected for skip_write_approval.
	if _, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":true,"grant_scope":true}`); err == nil {
		t.Fatal("grant_scope unexpectedly succeeded for skip_write_approval")
	}
	if len(asked) != 0 {
		t.Fatalf("invalid inputs opened %d cards", len(asked))
	}

	// No-op (already false) returns no change with zero cards.
	if out, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":false}`); err != nil || !strings.Contains(out, "没有变化") || len(asked) != 0 {
		t.Fatalf("no-op false: out=%q err=%v asked=%d", out, err, len(asked))
	}

	// Owner decline changes nothing.
	answer = func(proto.Interaction) proto.Resolution {
		no := false
		return proto.Resolution{Allow: &no}
	}
	out, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":true}`)
	if err != nil || !strings.Contains(out, "declined") {
		t.Fatalf("declined set: out=%q err=%v", out, err)
	}
	if h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("write-ext")) {
		t.Fatal("skip_write_approval changed despite owner decline")
	}
	if len(asked) != 1 {
		t.Fatalf("asked = %d, want 1", len(asked))
	}
	ix, op := asked[0], askedOps[0]
	if ix.ToolName != "persona_settings" || ix.Kind != proto.IxPermission || ix.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("unexpected card metadata: %+v", ix)
	}
	if !op.OwnerOnly || op.ScopedSwitch != nil {
		t.Fatalf("card operation must be OwnerOnly without ScopedSwitch: OwnerOnly=%v ScopedSwitch=%v", op.OwnerOnly, op.ScopedSwitch != nil)
	}
	if !strings.Contains(ix.Summary, "改Write Ext的写工具免审批：每次审批 → 免审批") || !strings.Contains(ix.Summary, "对外给他人发消息的工具仍会请求你的确认") {
		t.Fatalf("unexpected card summary:\n%s", ix.Summary)
	}

	// Non-human / autonomous resolutions must never apply.
	yes := true
	for name, res := range map[string]proto.Resolution{
		"dismissed":          {Dismiss: true},
		"cancelled":          {Cancel: true},
		"assistant-allowed":  {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant},
		"autonomous-allowed": autonomy.AutonomousCardResolution(proto.IxPermission),
	} {
		answer = func(proto.Interaction) proto.Resolution { return res }
		got, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":true}`)
		if err != nil || got != prompts.RenderSettingUnanswered() {
			t.Fatalf("%s: out=%q err=%v", name, got, err)
		}
		if h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("write-ext")) {
			t.Fatalf("%s: skip_write_approval enabled without owner approval", name)
		}
	}

	// Durable execution also refuses non-human / autonomous resolutions.
	if op.Durable == nil {
		t.Fatal("expected durable setting approval")
	}
	if _, err := h.executeDurableSetting(ctx, *op.Durable, autonomy.AutonomousCardResolution(proto.IxPermission)); err == nil {
		t.Fatal("executeDurableSetting accepted autonomous resolution for skip_write_approval")
	}

	// Owner approval turns skip_write_approval on and records assistant audit.
	answer = func(proto.Interaction) proto.Resolution {
		allow := true
		return proto.Resolution{Allow: &allow}
	}
	out, err = callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":true}`)
	if err != nil || !strings.Contains(out, "non-outward write tools now skip per-call approval cards") {
		t.Fatalf("approved enable: out=%q err=%v", out, err)
	}
	if !h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("write-ext")) {
		t.Fatal("skip_write_approval stayed false after owner approval")
	}
	gotAfterOn, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"get","key":"extension.write-ext.skip_write_approval"}`))
	if err != nil || !strings.Contains(gotAfterOn, "skip_write_approval: true") {
		t.Fatalf("get after on: %q %v", gotAfterOn, err)
	}

	// No-op (already true) returns no change with zero cards.
	beforeNoop := len(asked)
	if out, err := callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":true}`); err != nil || !strings.Contains(out, "没有变化") || len(asked) != beforeNoop {
		t.Fatalf("no-op true: out=%q err=%v asked=%d (was %d)", out, err, len(asked), beforeNoop)
	}

	// Owner approval turns skip_write_approval back off.
	out, err = callSet(`{"action":"set","key":"extension.write-ext.skip_write_approval","value":false}`)
	if err != nil || !strings.Contains(out, "require per-call approval cards again") {
		t.Fatalf("approved disable: out=%q err=%v", out, err)
	}
	if h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("write-ext")) {
		t.Fatal("skip_write_approval stayed true after disable approval")
	}
	lastCard := asked[len(asked)-1]
	if !strings.Contains(lastCard.Summary, "改Write Ext的写工具免审批：免审批 → 每次审批") {
		t.Fatalf("disable card summary = %q", lastCard.Summary)
	}

	// Verify audit entries recorded under actorAssistant.
	var sawTrue, sawFalse bool
	for _, a := range store.audits() {
		if a.plugin == "write-ext" && a.action == auditExtensionWriteApproval && a.actor == actorAssistant {
			var detail map[string]any
			if json.Unmarshal(a.detail, &detail) == nil {
				if detail["skip"] == true {
					sawTrue = true
				}
				if detail["skip"] == false {
					sawFalse = true
				}
			}
		}
	}
	if !sawTrue || !sawFalse {
		t.Fatalf("expected assistant audit entries for skip true & false, got %+v", store.audits())
	}
}

func TestSelfSettingsExtensionWriteApprovalStaleAfterReinstall(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Install a real packaged extension with a non-outward write tool.
	installMCPToolsExtension(t, h)
	first := h.extensions.reg.Snapshot("mcptest")
	if first == nil || first.Record.InstalledAt.IsZero() {
		t.Fatalf("initial mcptest snapshot missing InstalledAt: %+v", first)
	}

	// Simulate the approval card staying pending while the extension is uninstalled and reinstalled
	// with the exact same ID, display name, and version.
	var capturedDurable *approval.Durable
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		capturedDurable = op.Durable
		if err := h.extensions.reg.Uninstall(ctx, "mcptest", true, "owner"); err != nil {
			t.Fatalf("Uninstall while card pending: %v", err)
		}
		// Ensure InstalledAt (microsecond precision) advances before reinstalling.
		for !time.Now().UTC().Truncate(time.Microsecond).After(first.Record.InstalledAt) {
			runtime.Gosched()
		}
		installMCPToolsExtension(t, h)
		reinstalled := h.extensions.reg.Snapshot("mcptest")
		if reinstalled == nil || reinstalled.Record.StorageKey() != first.Record.StorageKey() {
			t.Fatalf("expected reinstalled mcptest to keep StorageKey %q, got %+v", first.Record.StorageKey(), reinstalled)
		}
		if reinstalled.Record.InstalledAt.Equal(first.Record.InstalledAt) {
			t.Fatalf("expected reinstalled InstalledAt to differ from %v", first.Record.InstalledAt)
		}
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}

	_, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"set","key":"extension.mcptest.skip_write_approval","value":true}`))
	if !errors.Is(err, approval.ErrStale) {
		t.Fatalf("approving old card after uninstall/reinstall: err = %v, want approval.ErrStale", err)
	}
	if h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("mcptest")) {
		t.Fatal("stale card enabled skip_write_approval on the reinstalled package generation")
	}

	// Durable replay of the same pre-reinstall card must also fail with approval.ErrStale.
	if capturedDurable == nil {
		t.Fatal("expected durable setting approval")
	}
	allow := true
	if _, err := h.executeDurableSetting(ctx, *capturedDurable, proto.Resolution{Allow: &allow}); !errors.Is(err, approval.ErrStale) {
		t.Fatalf("durable replay after uninstall/reinstall: err = %v, want approval.ErrStale", err)
	}
	if h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("mcptest")) {
		t.Fatal("durable replay of stale card enabled skip_write_approval on the reinstalled package generation")
	}

	// A fresh card created for the reinstalled generation applies normally.
	h.opts.AskPrepared = func(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		return approval.Outcome{Text: text}, err
	}
	out, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"set","key":"extension.mcptest.skip_write_approval","value":true}`))
	if err != nil || !strings.Contains(out, "non-outward write tools now skip per-call approval cards") {
		t.Fatalf("fresh card on reinstalled generation: out=%q err=%v", out, err)
	}
	if !h.extensions.skipWriteApproval(ctx, h.extensions.reg.Snapshot("mcptest")) {
		t.Fatal("fresh card did not enable skip_write_approval on reinstalled generation")
	}
}

func TestExtensionWriteApprovalCLICommand(t *testing.T) {
	t.Setenv("PERSONA_LANG", "en")
	h, store := extensionWriteApprovalSettingsHub(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h.routes()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	b, _ := json.Marshal(map[string]any{"listen": ln.Addr().String(), "token": h.cfg.Token})
	if err := os.WriteFile(filepath.Join(home, "hub.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		err := ExtensionCommand(context.Background(), args, strings.NewReader(""), &out, &errOut)
		return out.String(), err
	}

	// Read-only inspect does not print write target banner and reports current state.
	got, err := run("write-approval", "write-ext")
	if err != nil {
		t.Fatalf("inspect write-ext: %v", err)
	}
	if strings.Contains(got, "PERSONA_HOME:") || !strings.Contains(got, "write-ext: write tool approval required") {
		t.Fatalf("unexpected inspect output:\n%s", got)
	}

	// Inspect ineligible extension reports no skippable write tools.
	got, err = run("write-approval", "read-ext")
	if err != nil || !strings.Contains(got, "read-ext: no write tools that can skip approval") {
		t.Fatalf("inspect read-ext: err=%v out=%q", err, got)
	}
	got, err = run("write-approval", "outward-ext")
	if err != nil || !strings.Contains(got, "outward-ext: no write tools that can skip approval") {
		t.Fatalf("inspect outward-ext: err=%v out=%q", err, got)
	}

	// Turn on with --expect-home and --expect-hub.
	hubAddr := ln.Addr().String()
	got, err = run("write-approval", "write-ext", "on", "--expect-home", home, "--expect-hub", hubAddr)
	if err != nil {
		t.Fatalf("write-approval on: %v\n%s", err, got)
	}
	if !strings.HasPrefix(got, "PERSONA_HOME: "+home+"\nHub: http://"+hubAddr+"\n") || !strings.Contains(got, "write-ext: write tool approval skipped") {
		t.Fatalf("unexpected on output:\n%s", got)
	}

	// Inspect reflects on state.
	got, err = run("write-approval", "write-ext")
	if err != nil || !strings.Contains(got, "write-ext: write tool approval skipped") {
		t.Fatalf("inspect after on: err=%v out=%q", err, got)
	}

	// Turn back off.
	got, err = run("write-approval", "write-ext", "off")
	if err != nil || !strings.Contains(got, "write-ext: write tool approval required") {
		t.Fatalf("write-approval off: err=%v out=%q", err, got)
	}

	// Reject turning on for an extension without non-outward write tools.
	if _, err := run("write-approval", "outward-ext", "on"); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("outward-ext on err = %v, want HTTP 400", err)
	}

	// Verify CLI audit entries were recorded via the same server endpoint.
	var sawTrue, sawFalse bool
	for _, a := range store.audits() {
		if a.plugin == "write-ext" && a.action == auditExtensionWriteApproval {
			var detail map[string]any
			if json.Unmarshal(a.detail, &detail) == nil {
				if detail["skip"] == true {
					sawTrue = true
				}
				if detail["skip"] == false {
					sawFalse = true
				}
			}
		}
	}
	if !sawTrue || !sawFalse {
		t.Fatalf("expected CLI audit entries for skip true & false, got %+v", store.audits())
	}
}
