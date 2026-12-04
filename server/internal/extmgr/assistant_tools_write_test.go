package extmgr

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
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
