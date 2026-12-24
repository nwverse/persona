package larkgateport

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDocWriteInterceptProperty(t *testing.T) {
	bodyWrites := []string{
		`lark-cli docs +create --title 'Spec' --markdown 'body'`,
		`lark-cli docs +update --doc doxcn123 --markdown 'body'`,
		`lark-cli docs +block-replace --doc doxcn123 --xml '<p>hi</p>'`,
		`lark-cli docs +block_replace --doc doxcn123 --xml '<p>hi</p>'`,
		`lark-cli api POST /open-apis/docx/v1/documents -d '{"title":"t"}'`,
		`lark-cli api PATCH /open-apis/docx/v1/documents/doxcn123/blocks/blk1 -d '{}'`,
		`lark-cli api PUT /open-apis/doc/v2/doccn123/batch_update -d '{}'`,
		`/usr/local/bin/lark-cli docs +update --doc doxcn123 --markdown 'x'`,
	}
	nonBodyOps := []string{
		`lark-cli docs +fetch --doc doxcn123`,
		`lark-cli docs +get --doc doxcn123`,
		`lark-cli docs +search --query 'plan'`,
		`lark-cli docs +create --title 'Dry' --dry-run`,
		`lark-cli docs +update --help`,
		`lark-cli drive +add-comment --doc doxcn123 --content 'lgtm'`,
		`lark-cli drive +add-reply --comment c1 --content 'ack'`,
		`lark-cli drive file.comments create_v2 --file-token doxcn123`,
		`lark-cli api GET /open-apis/docx/v1/documents/doxcn123`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn123/comments -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn123/permission -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn123/permissions -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn123/share -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn123/export -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/blocks/convert -d '{}'`,
		`lark-cli im +messages-send --chat-id oc_1 --text 'hello'`,
		`lark-cli mail +send --to a@example.com --subject 'hi'`,
		`lark-cli sheets +update --spreadsheet sht1 --values '[]'`,
		`lark-cli base +record-create --app app1 --table tbl1`,
		`lark-cli wiki +move --node wik1`,
		`echo "lark-cli docs +update --doc doxcn123"`,
		`git status && go test ./...`,
	}
	validIDTokens := []string{
		"obe_0123456789abcdef0123456789abcdef",
		"obe_0123456789ABCDEF0123456789ABCDEF",
		"obe_aAbBcCdDeEfF00112233445566778899",
	}
	invalidIDTokens := []string{
		"",
		"obe_0123456789abcdef0123456789abcde",   // 31 hex chars
		"obe_0123456789abcdef0123456789abcdef0", // 33 hex chars
		"abc_0123456789abcdef0123456789abcdef",  // wrong prefix
		"OBE_0123456789abcdef0123456789abcdef",  // uppercase prefix
		"obe_0123456789abcdef0123456789abcdeg",  // non-hex char 'g'
	}

	var denyCount, allowCount int
	rapid.Check(t, func(t *rapid.T) {
		// Clean-base + weighted mutations so wantDeny == true fires ~35-50% of trials instead of
		// collapsing into a sparse corner of the cross-product.
		isBody := rapid.SampledFrom([]bool{true, true, true, false}).Draw(t, "isBody")
		var baseCmd string
		if isBody {
			baseCmd = rapid.SampledFrom(bodyWrites).Draw(t, "bodyWrite")
		} else {
			baseCmd = rapid.SampledFrom(nonBodyOps).Draw(t, "nonBodyOp")
		}
		secondBody := rapid.SampledFrom(bodyWrites).Draw(t, "secondBody")
		validID := rapid.SampledFrom(validIDTokens).Draw(t, "validID")
		invalidID := rapid.SampledFrom(invalidIDTokens).Draw(t, "invalidID")

		style := rapid.SampledFrom([]string{
			"none",
			"none",
			"inline_valid",
			"inline_invalid",
			"inline_append",
			"export_semicolon",
			"export_and",
			"two_step_export",
			"unexported_semicolon",
			"export_then_unset",
			"export_then_unexport",
			"export_then_append",
			"env_valid",
			"env_unset",
			"env_ignore",
			"sh_c_valid",
			"sh_c_missing",
			"inherited_only",
			"compound_covered_then_uncovered",
			"compound_export_both",
			"compound_export_unset_second",
		}).Draw(t, "idStyle")

		var cmd string
		var inherited proto.OutboundActionID
		var wantUncovered bool
		switch style {
		case "none":
			cmd = baseCmd
			wantUncovered = isBody
		case "inline_valid":
			cmd = "PERSONA_OUTBOUND_ACTION_ID=" + validID + " " + baseCmd
		case "inline_invalid":
			cmd = "PERSONA_OUTBOUND_ACTION_ID=" + invalidID + " " + baseCmd
			wantUncovered = isBody
		case "inline_append":
			cmd = "PERSONA_OUTBOUND_ACTION_ID+=" + validID + " " + baseCmd
			wantUncovered = isBody
		case "export_semicolon":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; " + baseCmd
		case "export_and":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + " && " + baseCmd
		case "two_step_export":
			cmd = "PERSONA_OUTBOUND_ACTION_ID=" + validID + "; export PERSONA_OUTBOUND_ACTION_ID; " + baseCmd
		case "unexported_semicolon":
			cmd = "PERSONA_OUTBOUND_ACTION_ID=" + validID + "; " + baseCmd
			wantUncovered = isBody
		case "export_then_unset":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; unset PERSONA_OUTBOUND_ACTION_ID; " + baseCmd
			wantUncovered = isBody
		case "export_then_unexport":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; export -n PERSONA_OUTBOUND_ACTION_ID; " + baseCmd
			wantUncovered = isBody
		case "export_then_append":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; export PERSONA_OUTBOUND_ACTION_ID+=x; " + baseCmd
			wantUncovered = isBody
		case "env_valid":
			cmd = "env PERSONA_OUTBOUND_ACTION_ID=" + validID + " " + baseCmd
		case "env_unset":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; env -u PERSONA_OUTBOUND_ACTION_ID " + baseCmd
			wantUncovered = isBody
		case "env_ignore":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; env -i " + baseCmd
			wantUncovered = isBody
		case "sh_c_valid":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + " && sh -c " + shellQuoteForTest(baseCmd)
		case "sh_c_missing":
			cmd = "sh -c " + shellQuoteForTest(baseCmd)
			wantUncovered = isBody
		case "inherited_only":
			cmd = baseCmd
			inherited = proto.OutboundActionID(validID)
		case "compound_covered_then_uncovered":
			cmd = "PERSONA_OUTBOUND_ACTION_ID=" + validID + " " + baseCmd + " && " + secondBody
			wantUncovered = true
		case "compound_export_both":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; " + baseCmd + " && " + secondBody
		case "compound_export_unset_second":
			cmd = "export PERSONA_OUTBOUND_ACTION_ID=" + validID + "; " + baseCmd + " && unset PERSONA_OUTBOUND_ACTION_ID && " + secondBody
			wantUncovered = true
		}

		// Clean-base gate preconditions with weighted single-axis fail-open mutations.
		mode := proto.OutboundComposeModeEnforce
		hubConnected := true
		restricted := false
		toolVisible := true
		switch rapid.SampledFrom([]string{
			"clean", "clean", "clean", "clean", "clean", "clean", "clean", "clean",
			"mode", "hub", "restricted", "invisible",
		}).Draw(t, "gateMutation") {
		case "mode":
			mode = rapid.SampledFrom([]proto.OutboundComposeMode{
				"",
				proto.OutboundComposeModeOff,
				proto.OutboundComposeModeShadow,
				proto.OutboundComposeMode("unknown"),
			}).Draw(t, "nonEnforceMode")
		case "hub":
			hubConnected = false
		case "restricted":
			restricted = true
		case "invisible":
			toolVisible = false
		}

		if gotUncovered := HasUncoveredCLIDocWriteWithActionID(cmd, inherited); gotUncovered != wantUncovered {
			t.Fatalf("HasUncoveredCLIDocWriteWithActionID(%q, %q) = %v, want %v (isBody=%v style=%s)",
				cmd, inherited, gotUncovered, wantUncovered, isBody, style)
		}

		reason, deny := EvaluateDocWriteIntercept(NewDocWriteInterceptCheck(mode, hubConnected, restricted, toolVisible, cmd, inherited))
		wantDeny := mode == proto.OutboundComposeModeEnforce && hubConnected && !restricted && toolVisible && wantUncovered
		if deny != wantDeny {
			t.Fatalf("EvaluateDocWriteIntercept(mode=%q hub=%v restricted=%v visible=%v cmd=%q) = (%q, %v), want deny=%v",
				mode, hubConnected, restricted, toolVisible, cmd, reason, deny, wantDeny)
		}
		if deny {
			denyCount++
			low := strings.ToLower(reason)
			if !strings.Contains(reason, "outbound_doc_prepare") || !strings.Contains(reason, "PERSONA_OUTBOUND_ACTION_ID") || !strings.Contains(reason, "verbatim: true") {
				t.Fatalf("redirect guidance missing actionable instructions: %q", reason)
			}
			for _, forbidden := range []string{"feishu", "lark"} {
				if strings.Contains(low, forbidden) {
					t.Fatalf("redirect guidance leaked vendor name %q: %q", forbidden, reason)
				}
			}
		} else {
			allowCount++
			if reason != "" {
				t.Fatalf("non-deny returned unexpected reason: %q", reason)
			}
		}
	})
	if denyCount < 20 || allowCount < 20 {
		t.Fatalf("property distribution too skewed: denyCount=%d allowCount=%d (want both >= 20)", denyCount, allowCount)
	}
}

func TestDocWriteInterceptSavedRegressions(t *testing.T) {
	const id = "obe_0123456789abcdef0123456789abcdef"

	// 1. Multi-block pipeline: first command covered, second uncovered -> MUST flag uncovered!
	mixed := "PERSONA_OUTBOUND_ACTION_ID=" + id + " lark-cli docs +create --title A && lark-cli docs +block-replace --doc doxcn1"
	if !HasUncoveredCLIDocWrite(mixed) {
		t.Fatal("inline assignment on first command must NOT cover second chained command")
	}

	// 2. Shared export covers BOTH chained commands in multi-block sequence.
	sharedExport := "export PERSONA_OUTBOUND_ACTION_ID=" + id + " && lark-cli docs +create --title A && lark-cli docs +block-replace --doc doxcn1"
	if HasUncoveredCLIDocWrite(sharedExport) {
		t.Fatal("shared export must cover all subsequent chained doc writes")
	}
	inJSON, _ := json.Marshal(map[string]any{"command": sharedExport})
	evs, _ := PostToolLarkWriteEvents("Bash", inJSON, []byte(`{"exit_code":0}`), "s1")
	if len(evs) != 2 || evs[0].OutboundActionID != id || evs[1].OutboundActionID != id {
		t.Fatalf("PostToolLarkWriteEvents export propagation mismatch: %+v", evs)
	}

	// 3. Export inside subshell must NOT leak to outer command.
	subshellLeak := "(export PERSONA_OUTBOUND_ACTION_ID=" + id + "; lark-cli docs +create --title A); lark-cli docs +update --doc doxcn1"
	if !HasUncoveredCLIDocWrite(subshellLeak) {
		t.Fatal("export inside subshell must not leak to outer doc write")
	}

	// 4. Pipe subshell export must NOT leak across pipe.
	pipeLeak := "export PERSONA_OUTBOUND_ACTION_ID=" + id + " | lark-cli docs +update --doc doxcn1"
	if !HasUncoveredCLIDocWrite(pipeLeak) {
		t.Fatal("export on LHS of pipe must not leak to RHS doc write")
	}

	// 5. Command substitution under exported scope vs inline prefix env (POSIX expands $(...) BEFORE
	//    exporting prefix assignments to the invoked command).
	cmdSubstCovered := "export PERSONA_OUTBOUND_ACTION_ID=" + id + "; echo $(lark-cli docs +create --title A)"
	if HasUncoveredCLIDocWrite(cmdSubstCovered) {
		t.Fatal("command substitution under exported action_id must be covered")
	}
	cmdSubstInlinePrefix := "PERSONA_OUTBOUND_ACTION_ID=" + id + " echo $(lark-cli docs +create --title A)"
	if !HasUncoveredCLIDocWrite(cmdSubstInlinePrefix) {
		t.Fatal("POSIX expands $(...) before prefix env export; inline prefix must NOT cover $(lark-cli ...)")
	}
	cmdSubstUncovered := "DOC=$(lark-cli docs +create --title A)"
	if !HasUncoveredCLIDocWrite(cmdSubstUncovered) {
		t.Fatal("command substitution without action_id must be flagged uncovered")
	}

	// 6. AST constructs that previously could escape a narrow switch: ProcSubst, ForClause.Loop,
	//    unquoted Redirect.Hdoc (vs quoted heredoc), TestClause, and ArithmCmd.
	for _, uncovered := range []string{
		`cat <(lark-cli docs +create --title A)`,
		`tee >(lark-cli docs +update --doc doxcn1)`,
		`for x in $(lark-cli docs +create --title A); do echo "$x"; done`,
		"cat <<EOF\n$(lark-cli docs +update --doc doxcn1)\nEOF",
		`[[ $(lark-cli docs +update --doc doxcn1) == ok ]]`,
		`(( $(lark-cli docs +update --doc doxcn1) + 1 ))`,
		`PERSONA_OUTBOUND_ACTION_ID+=` + id + ` lark-cli docs +update --doc doxcn1`,
		`export PERSONA_OUTBOUND_ACTION_ID=` + id + `; export PERSONA_OUTBOUND_ACTION_ID+=x; lark-cli docs +update --doc doxcn1`,
	} {
		if !HasUncoveredCLIDocWrite(uncovered) {
			t.Fatalf("uncovered AST/append form escaped detection: %q", uncovered)
		}
	}
	// Quoted heredoc does NOT execute $(...) in POSIX shell -> must NOT trigger!
	quotedHdoc := "cat <<'EOF'\n$(lark-cli docs +update --doc doxcn1)\nEOF"
	if HasUncoveredCLIDocWrite(quotedHdoc) {
		t.Fatalf("quoted heredoc falsely flagged as uncovered doc write: %q", quotedHdoc)
	}
	// Exported action_id covers ProcSubst and ForClause.Loop too.
	for _, covered := range []string{
		`export PERSONA_OUTBOUND_ACTION_ID=` + id + `; cat <(lark-cli docs +create --title A)`,
		`export PERSONA_OUTBOUND_ACTION_ID=` + id + `; for x in $(lark-cli docs +create --title A); do echo "$x"; done`,
	} {
		if HasUncoveredCLIDocWrite(covered) {
			t.Fatalf("exported action_id should cover %q", covered)
		}
	}

	// 7. Nested docx non-body API paths (permission/permissions/share/export/comments/convert) MUST never trigger.
	for _, nonBody := range []string{
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/permission -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/permissions -d '{}'`,
		`lark-cli api PATCH /open-apis/docx/v1/documents/doxcn1/share -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/export -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/comments -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/blocks/convert -d '{}'`,
	} {
		if HasUncoveredCLIDocWrite(nonBody) {
			t.Fatalf("non-body docx API op falsely flagged: %q", nonBody)
		}
	}

	// 8. IsReadOnlyPrepareMCPTool matches ONLY outbound_doc_prepare (direct or folded).
	for _, tc := range []struct {
		tool  string
		input string
		want  bool
	}{
		{"mcp__persona__outbound_doc_prepare", `{"raw_body":"x"}`, true},
		{"mcp__jarvis__outbound_doc_prepare", `{"raw_body":"x"}`, true},
		{"mcp__persona__persona_tool_call", `{"name":"outbound_doc_prepare","arguments":{"raw_body":"x"}}`, true},
		{"mcp__persona__persona_tool_call", `{"name":"message_send","arguments":{"text":"hi"}}`, false},
		{"mcp__persona__file_transfer", `{}`, false},
		{"mcp__other__outbound_doc_prepare", `{}`, false},
		{"Bash", `{"command":"echo outbound_doc_prepare"}`, false},
	} {
		if got := IsReadOnlyPrepareMCPTool(tc.tool, json.RawMessage(tc.input)); got != tc.want {
			t.Fatalf("IsReadOnlyPrepareMCPTool(%q, %s) = %v, want %v", tc.tool, tc.input, got, tc.want)
		}
	}
}

func shellQuoteForTest(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
