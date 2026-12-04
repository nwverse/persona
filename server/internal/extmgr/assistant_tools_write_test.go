package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// mcpWriteRequestIDRe pins the hub request id shape: "mt_" followed by 16 random bytes rendered as 32 lowercase hex.
var mcpWriteRequestIDRe = regexp.MustCompile(`^mt_[0-9a-f]{32}$`)

// approveMCPWritePrepared makes the AskPrepared stub act as the owner approving the card synchronously: it records
// the interaction and operation, runs the prepared Apply (the single mcp_tools.do) and returns its text as the
// outcome. The production AskPreparedCard instead shows the card and runs Apply when the owner answers; the manager
// mapping under test is the same waitPrepared/Outcome path.
func approveMCPWritePrepared(t *testing.T, h *Manager, lang i18n.Lang) (prepared *int, captured *proto.Interaction) {
	t.Helper()
	var calls int
	var ix proto.Interaction
	h.opts.Lang = func() i18n.Lang { return lang }
	h.opts.AskPrepared = func(ctx context.Context, got proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		calls++
		ix = got
		allow := true
		text, err := op.Apply(ctx, proto.Resolution{Allow: &allow})
		if err != nil {
			return approval.Outcome{}, err
		}
		return approval.Outcome{Text: text}, nil
	}
	return &calls, &ix
}

// TestMCPWriteApproveCardRunsDoOnce is the slice's happy path: the write tool is listed for the assistant, the call
// describes first, exactly one outward IxPermission card is built with the localized write_card summary and the
// 15-minute TTL, approval runs mcp_tools.do exactly once with an mt_<32 hex> request id, and the do text is the
// tool result.
func TestMCPWriteApproveCardRunsDoOnce(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered before the write approval test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	prepared, captured := approveMCPWritePrepared(t, h, i18n.En)

	args := json.RawMessage(`{"title":"note"}`)
	res, handled := h.CallTool(t.Context(), "server", "sess-write-approve", "mcptest_save", args, true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if res.IsError {
		t.Fatalf("an approved write must return the do text, not an error: %+v", res)
	}
	if got := mcpToolResultText(res); got != "saved" {
		t.Fatalf("mcptest_save result text = %q, want %q", got, "saved")
	}
	if *prepared != 1 {
		t.Fatalf("AskPrepared calls = %d, want exactly 1 card per call", *prepared)
	}
	ids := countMCPWriteRequestIDs(t, doLog)
	if len(ids) != 1 || !mcpWriteRequestIDRe.MatchString(ids[0]) {
		t.Fatalf("do request ids = %v, want exactly one mt_<32 hex> per approved call", ids)
	}

	ix := *captured
	if ix.Kind != proto.IxPermission {
		t.Fatalf("card Kind = %q, want %q", ix.Kind, proto.IxPermission)
	}
	if ix.DecisionClass != proto.DecisionOutward {
		t.Fatalf("card DecisionClass = %q, want %q", ix.DecisionClass, proto.DecisionOutward)
	}
	if ix.ToolName != "mcptest_save" {
		t.Fatalf("card ToolName = %q, want mcptest_save", ix.ToolName)
	}
	if ix.MachineID != "server" || ix.SessionID != "sess-write-approve" {
		t.Fatalf("card origin = %q/%q, want server/sess-write-approve", ix.MachineID, ix.SessionID)
	}
	if ix.SessionTitle != "Persona" {
		t.Fatalf("card SessionTitle = %q, want Persona", ix.SessionTitle)
	}
	if string(ix.ToolInput) != string(args) {
		t.Fatalf("card ToolInput = %s, want the model's args %s", ix.ToolInput, args)
	}
	if ttl := ix.ExpiresAt.Sub(ix.CreatedAt); ttl != mcpWriteCardTTL {
		t.Fatalf("card TTL = %v, want %v", ttl, mcpWriteCardTTL)
	}
	wantSummary := `MCP Tools Test: Save a note "x"`
	if ix.Summary != wantSummary {
		t.Fatalf("card Summary = %q, want the en write_card rendering %q", ix.Summary, wantSummary)
	}
	if !strings.HasPrefix(ix.ID, "ix_") || len(ix.ID) != len("ix_")+12 {
		t.Fatalf("card ID = %q, want ix_ plus 6 random hex bytes", ix.ID)
	}
}

// TestMCPWriteDenyNeverRunsDo: a denial returns an error result carrying the declined wording, the card is asked once
// and mcp_tools.do is never invoked (no request id is logged).
func TestMCPWriteDenyNeverRunsDo(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered before the deny test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	var prepared int
	h.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		prepared++
		return approval.Outcome{Text: op.Denied}, nil // the owner declines: no Apply
	}

	res, handled := h.CallTool(t.Context(), "server", "sess-write-deny", "mcptest_save", json.RawMessage(`{"title":"note"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if !res.IsError {
		t.Fatalf("a denied write must be an error result: %+v", res)
	}
	if text := mcpToolResultText(res); !strings.Contains(text, "declined") {
		t.Fatalf("deny result text = %q, want it to name the decline", text)
	}
	if prepared != 1 {
		t.Fatalf("AskPrepared calls = %d, want 1", prepared)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 0 {
		t.Fatalf("mcp_tools.do ran after a denial: request ids %v", ids)
	}
}

// TestMCPWriteDescribeErrorPutsNoCard: when mcp_tools.describe fails, the write is refused with the program's
// message, no approval card is asked and do never runs.
func TestMCPWriteDescribeErrorPutsNoCard(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_bad offered before the describe-error test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_bad")
	})
	var prepared int
	h.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		prepared++
		return approval.Outcome{Text: op.Denied}, nil
	}

	res, handled := h.CallTool(t.Context(), "server", "sess-write-describe-bad", "mcptest_bad", json.RawMessage(`{}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_bad")
	}
	if !res.IsError {
		t.Fatalf("a describe failure must be an error result: %+v", res)
	}
	if text := mcpToolResultText(res); !strings.Contains(text, "describe boom") {
		t.Fatalf("describe-error text = %q, want the program's message", text)
	}
	if prepared != 0 {
		t.Fatalf("AskPrepared calls = %d after a describe error, want 0 (no card)", prepared)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 0 {
		t.Fatalf("mcp_tools.do ran after a describe error: request ids %v", ids)
	}
}

// TestMCPWriteDoErrorReportedUncertainOnce: an approved do that fails is reported as an uncertain outcome (the
// manager cannot know whether the write happened) and the call is not retried: the helper counts exactly one do.
func TestMCPWriteDoErrorReportedUncertainOnce(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered before the do-error test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	approveMCPWritePrepared(t, h, i18n.En)

	res, handled := h.CallTool(t.Context(), "server", "sess-write-do-bad", "mcptest_save",
		json.RawMessage(`{"title":"note","do_fail":true}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if !res.IsError {
		t.Fatalf("a failed do must be an error result: %+v", res)
	}
	text := mcpToolResultText(res)
	if !strings.Contains(text, "outcome is uncertain") {
		t.Fatalf("do-error text = %q, want the uncertain-outcome wording", text)
	}
	if !strings.Contains(text, "do boom") {
		t.Fatalf("uncertain text = %q, want the do error's message preserved", text)
	}
	ids := countMCPWriteRequestIDs(t, doLog)
	if len(ids) != 1 || !mcpWriteRequestIDRe.MatchString(ids[0]) {
		t.Fatalf("do request ids after a failed do = %v, want exactly one (no retry)", ids)
	}
}

// TestMCPWriteToolsNeverReachAgentsAndAccess: even for a dev-source package whose agents flag is honoured for read
// tools, a write tool carrying agents:true stays out of the Agents list and ToolAccess classifies it known and not
// read-only; the forced exclusion is logged once.
func TestMCPWriteToolsNeverReachAgentsAndAccess(t *testing.T) {
	h, _ := extensionTestHub(t)
	installMCPToolsExtension(t, h)
	// Make the package one the Agents flag allowance honours (the same SourceDev rule TestMCPToolsAgentsGateForDevPackage uses).
	for _, p := range h.extensions.reg.List() {
		if p.Record.ID == "mcptest" {
			p.Record.Source = extension.SourceDev
		}
	}
	waitLong(t, "the dev package's agents read tool is listed", func() bool {
		agents, _ := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(agents, "mcptest_shared")
	})

	agents, _ := h.AgentTools(t.Context(), false)
	if !mcpTestHasTool(agents, "mcptest_shared") {
		t.Fatalf("the dev package's read agents tool must reach the Agents list: %v", agents)
	}
	for _, name := range []string{"mcptest_save", "mcptest_bad", "mcptest_find", "mcptest_err", "mcptest_slow", "mcptest_timeoutcode"} {
		if mcpTestHasTool(agents, name) {
			t.Fatalf("tool %s must not reach the Agents list (writes are never Agent tools; reads lack agents): %v", name, agents)
		}
	}
	for _, name := range []string{"mcptest_save", "mcptest_bad"} {
		known, readOnly := h.ToolAccess(name)
		if !known || readOnly {
			t.Fatalf("ToolAccess(%s) = (%v, %v), want (true, false)", name, known, readOnly)
		}
		if !h.ExtensionAssistantTool(name) {
			t.Fatalf("ExtensionAssistantTool(%s) must be true for the assistant main space", name)
		}
	}
	if _, ok := h.extensions.dataLogged.Load("mcp_tools/write_agents/mcptest_save"); !ok {
		t.Fatal("the write tool's agents:true contradiction must be logged once under mcp_tools/write_agents/mcptest_save")
	}
}

// TestMCPWriteCardLocales pins the three shipped write_card renderings: the en template uses an ASCII colon and the
// zh-Hans and ja templates use the full-width colon, all with the extension name and summary filled.
func TestMCPWriteCardLocales(t *testing.T) {
	args := i18n.Args{"extension": "MCP Tools Test", "summary": `Save a note "x"`}
	cases := []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, `MCP Tools Test: Save a note "x"`},
		{i18n.ZhHans, `MCP Tools Test：Save a note "x"`},
		{i18n.Ja, `MCP Tools Test：Save a note "x"`},
	}
	for _, tc := range cases {
		if got := i18n.T(tc.lang, "extmgr-assistant_tools.write_card", args); got != tc.want {
			t.Errorf("write_card in %s = %q, want %q", tc.lang, got, tc.want)
		}
	}
}

// clarifyMCPWritePrepared makes the AskPrepared stub capture the prepared operation and answer the owner's first
// question with a non-final Clarifying outcome WITHOUT running Apply. The test then drives the captured Apply
// itself with a bare context, exactly as the assistant coordinator does for the later Allow after a clarification
// (server/internal/assistant/approval_resolve.go passes the owner-resolution ctx, which carries no connector
// CallContext). It returns the captured operation pointer and the AskPrepared call counter.
func clarifyMCPWritePrepared(t *testing.T, h *Manager) (op *approval.Operation, asked *int) {
	t.Helper()
	var captured approval.Operation
	var calls int
	h.opts.Lang = func() i18n.Lang { return i18n.En }
	h.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, got approval.Operation) (approval.Outcome, error) {
		calls++
		captured = got
		return approval.Outcome{Clarifying: true, Text: approval.ClarifyingText}, nil
	}
	return &captured, &calls
}

// TestMCPWriteClarifiedApplyKeepsOriginalCallContext covers the prepared-approval context finding: the do params
// are built from the CallContext snapshot taken before the card waited. After a clarification the late Apply runs
// under context.Background() with no connector CallContext, yet the single mcp_tools.do still reaches the program
// with the original conversation's categories, conversation id and origin device. The synchronous approve stub
// always reused the original ctx and could not catch the loss.
func TestMCPWriteClarifiedApplyKeepsOriginalCallContext(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	ctxLog := mcpWriteDoCtxLogPath(callLog)
	waitLong(t, "mcptest_save offered before the clarified-context test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	op, asked := clarifyMCPWritePrepared(t, h)

	cc := connector.CallContext{
		Track:          "main",
		TrackKind:      "main",
		Categories:     []string{"health", "finance"},
		ConversationID: "sess-write-clarify-ctx",
		OriginDeviceID: "dev_test_origin",
	}
	callCtx := connector.WithCallContext(t.Context(), cc)
	res, handled := h.CallTool(callCtx, "server", "sess-write-clarify-ctx", "mcptest_save",
		json.RawMessage(`{"title":"note"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if res.IsError {
		t.Fatalf("the clarifying outcome is non-final and must not be an error result: %+v", res)
	}
	if got := mcpToolResultText(res); got != approval.ClarifyingText {
		t.Fatalf("first result text = %q, want the clarifying text %q", got, approval.ClarifyingText)
	}
	if *asked != 1 {
		t.Fatalf("AskPrepared calls = %d, want exactly 1 card", *asked)
	}

	// The later owner Allow arrives on a resolution context with no call metadata (the clarified production path).
	allow := true
	text, err := (*op).Apply(context.Background(), proto.Resolution{Allow: &allow})
	if err != nil {
		t.Fatalf("the late Apply after clarification must run the do: %v", err)
	}
	if text != "saved" {
		t.Fatalf("late Apply text = %q, want %q", text, "saved")
	}
	ids := countMCPWriteRequestIDs(t, doLog)
	if len(ids) != 1 || !mcpWriteRequestIDRe.MatchString(ids[0]) {
		t.Fatalf("do request ids = %v, want exactly one mt_<32 hex>", ids)
	}
	recs := readMCPWriteDoCtxRecords(t, ctxLog)
	if len(recs) != 1 {
		t.Fatalf("do context records = %d, want 1: %v", len(recs), recs)
	}
	rec := recs[0]
	if rec.RequestID != ids[0] {
		t.Fatalf("context record request_id = %q, want %q", rec.RequestID, ids[0])
	}
	if rec.ConversationID != "sess-write-clarify-ctx" {
		t.Fatalf("do conversation_id = %q, want the original calling conversation %q", rec.ConversationID, "sess-write-clarify-ctx")
	}
	if rec.OriginDeviceID != "dev_test_origin" {
		t.Fatalf("do origin_device_id = %q, want the original origin device %q", rec.OriginDeviceID, "dev_test_origin")
	}
	if !slices.Equal(rec.Categories, []string{"health", "finance"}) {
		t.Fatalf("do categories = %v, want [health finance] from the original call context", rec.Categories)
	}
}

// TestMCPWriteLateApprovalAfterContributionDisabledStale covers the approval-staleness finding's disable case: if
// the mcptest_save contribution is switched off while the card waits, the late Apply re-resolves the live offer,
// returns approval.ErrStale and never runs mcp_tools.do (no request id is logged).
func TestMCPWriteLateApprovalAfterContributionDisabledStale(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered before the disable-stale test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	op, asked := clarifyMCPWritePrepared(t, h)

	res, handled := h.CallTool(t.Context(), "server", "sess-write-stale-off", "mcptest_save",
		json.RawMessage(`{"title":"note"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if res.IsError {
		t.Fatalf("the clarifying outcome must be non-final and not an error: %+v", res)
	}
	if *asked != 1 {
		t.Fatalf("AskPrepared calls = %d, want 1", *asked)
	}

	mux := h.routes()
	code, out := call(t, mux, "PUT", "/api/v1/extensions/mcptest/-/contributions/mcp_tools/mcptest_save",
		h.cfg.Token, `{"enabled":false}`)
	if code != 200 {
		t.Fatalf("switch mcptest_save off: HTTP %d %v", code, out)
	}
	waitLong(t, "mcptest_save removed from the live offer after the contribution switch", func() bool {
		_, ok := h.offered(context.Background(), "mcptest_save", true)
		return !ok
	})

	allow := true
	_, err := (*op).Apply(context.Background(), proto.Resolution{Allow: &allow})
	if !errors.Is(err, approval.ErrStale) {
		t.Fatalf("late Apply after disabling the contribution: err = %v, want approval.ErrStale", err)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 0 {
		t.Fatalf("mcp_tools.do ran after the contribution was disabled: request ids %v", ids)
	}
}

// installMCPToolsReplacementPackage installs a second mcptest package over the same id through the preview+upgrade
// route: a newer version whose mcptest_save declaration is replaced (a new description). It reuses the mcptools test
// binary launcher and the same fixture logs so a late approval's do calls are counted.
func installMCPToolsReplacementPackage(t *testing.T, h *Manager, callLog, doLog, doCtxLog, version, saveDescription string) {
	t.Helper()
	dir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	manifest := fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "mcptest",
  "name": "MCP Tools Test",
  "version": %q,
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [
    {"id": "mcptest_find", "description": "Find a thing.", "access": "read",
     "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}},
    {"id": "mcptest_save", "description": %q, "access": "write", "agents": true,
     "input_schema": {"type": "object", "properties": {"title": {"type": "string"}}, "required": ["title"]}}
  ]}
}`, version, platform, saveDescription)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nMCP_TOOLS_FIXTURE_LOG=%q MCP_TOOLS_DO_LOG=%q MCP_TOOLS_DO_CTX_LOG=%q PERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n",
		callLog, doLog, doCtxLog, self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	mux := h.routes()
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", h.cfg.Token,
		fmt.Sprintf(`{"source": "dir:%s", "upgrade": "mcptest"}`, dir))
	if code != 200 {
		t.Fatalf("upgrade preview for the replaced mcptest package: HTTP %d %v", code, pv)
	}
	code, out := call(t, mux, "POST", "/api/v1/extensions/mcptest/-/upgrade", h.cfg.Token,
		fmt.Sprintf(`{"preview_id": %q}`, pv["preview_id"]))
	if code != 200 {
		t.Fatalf("upgrade install of the replaced mcptest package: HTTP %d %v", code, out)
	}
	if got, _ := out["version"].(string); got != version {
		t.Fatalf("upgraded extension version = %q, want %q (response %v)", got, version, out)
	}
}

// TestMCPWriteLateApprovalAfterContributionReplacedStale covers the approval-staleness finding's replace case: the
// package is upgraded to a new version with a replaced mcptest_save declaration while the card waits. The late Apply
// re-resolves the live offer, sees the extension version/contribution no longer match the card's snapshot, returns
// approval.ErrStale and never runs mcp_tools.do.
func TestMCPWriteLateApprovalAfterContributionReplacedStale(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	ctxLog := mcpWriteDoCtxLogPath(callLog)
	waitLong(t, "mcptest_save offered before the replace-stale test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	op, asked := clarifyMCPWritePrepared(t, h)

	res, handled := h.CallTool(t.Context(), "server", "sess-write-stale-replace", "mcptest_save",
		json.RawMessage(`{"title":"note"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if res.IsError {
		t.Fatalf("the clarifying outcome must be non-final and not an error: %+v", res)
	}
	if *asked != 1 {
		t.Fatalf("AskPrepared calls = %d, want 1", *asked)
	}

	installMCPToolsReplacementPackage(t, h, callLog, doLog, ctxLog, "1.0.1", "Save a thing (write, replaced)")
	waitLong(t, "the replaced mcptest_save offer reports version 1.0.1", func() bool {
		fresh, ok := h.offered(context.Background(), "mcptest_save", true)
		return ok && fresh.ext.Record.Version == "1.0.1" &&
			fresh.item.Description == "Save a thing (write, replaced)"
	})

	allow := true
	_, err := (*op).Apply(context.Background(), proto.Resolution{Allow: &allow})
	if !errors.Is(err, approval.ErrStale) {
		t.Fatalf("late Apply after replacing the contribution: err = %v, want approval.ErrStale", err)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 0 {
		t.Fatalf("mcp_tools.do ran after the contribution was replaced: request ids %v", ids)
	}
}

// TestMCPWriteLateApprovalAfterShadowedStale covers the finding's shadow case with the program still live: while the
// card waits the assistant's own tool list starts offering the same name, so offeredTools drops the extension tool
// (the built-in wins). The captured call-time proc is still running, so without the Apply-time recheck the old
// closure would invoke the write; the recheck must instead return approval.ErrStale and leave the do log empty.
func TestMCPWriteLateApprovalAfterShadowedStale(t *testing.T) {
	h, _ := extensionTestHub(t)
	callLog := installMCPToolsExtension(t, h)
	doLog := mcpWriteDoLogPath(callLog)
	waitLong(t, "mcptest_save offered before the shadow-stale test", func() bool {
		_, assistantOnly := h.AgentTools(t.Context(), true)
		return mcpTestHasTool(assistantOnly, "mcptest_save")
	})
	op, asked := clarifyMCPWritePrepared(t, h)

	res, handled := h.CallTool(t.Context(), "server", "sess-write-stale-shadow", "mcptest_save",
		json.RawMessage(`{"title":"note"}`), true)
	if !handled {
		t.Fatal("CallTool did not handle mcptest_save")
	}
	if res.IsError {
		t.Fatalf("the clarifying outcome must be non-final and not an error: %+v", res)
	}
	if *asked != 1 {
		t.Fatalf("AskPrepared calls = %d, want 1", *asked)
	}

	// The assistant's own tool now takes the name; the extension offer is dropped on the next live walk.
	h.opts.AssistantTools = func() []proto.Tool {
		return []proto.Tool{{Name: "mcptest_save", Description: "the assistant's own write tool"}}
	}
	waitLong(t, "mcptest_save shadowed by the assistant tool", func() bool {
		return !h.ExtensionAssistantTool("mcptest_save")
	})

	allow := true
	_, err := (*op).Apply(context.Background(), proto.Resolution{Allow: &allow})
	if !errors.Is(err, approval.ErrStale) {
		t.Fatalf("late Apply after the tool was shadowed: err = %v, want approval.ErrStale", err)
	}
	if ids := countMCPWriteRequestIDs(t, doLog); len(ids) != 0 {
		t.Fatalf("mcp_tools.do ran after the offer was shadowed: request ids %v", ids)
	}
}
