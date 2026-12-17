package cardpolicy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDelegateBlockedInteractionWebPublishAndP0Allowlists(t *testing.T) {
	baseAsk := func(q string) proto.Interaction {
		return proto.Interaction{
			ID: "ix_p0", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
			ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`),
			Questions: []proto.Question{{
				Question: q,
				Options:  []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
			}},
		}
	}

	// web_publish confirmation cards are ALWAYS blocked from agent.delegate, regardless of flags/copy.
	webPub := proto.Interaction{
		ID: "ix_web_pub", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
		ToolName: assistantwire.ArtifactToolName,
		Questions: []proto.Question{{
			Question: "Review and publish page?",
			Options:  []proto.QuestionOption{{Label: "Publish"}, {Label: "Don't publish"}},
		}},
	}
	if !DelegateBlockedInteraction(webPub) {
		t.Fatal("web_publish confirmation card MUST be hard-blocked from agent.delegate")
	}

	// public-read page state write/delete confirmation cards are ALSO hard-blocked (both by ToolName and OutwardWrite).
	stateWrite := proto.Interaction{
		ID: "artstate_1", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
		ToolName:     assistantwire.ArtifactToolName,
		ToolInput:    json.RawMessage(`{"kind":"state_write","pending_id":"st_1","artifact_id":"art_1","op":"set","scope":"public-read","key":"status"}`),
		OutwardWrite: true,
		Questions: []proto.Question{{
			Header:   "Update public page data",
			Question: "Confirm updating public data?",
			Options:  []proto.QuestionOption{{Label: "Update public data"}, {Label: "Don't change"}},
		}},
	}
	if !DelegateBlockedInteraction(stateWrite) {
		t.Fatal("public-read state write confirmation card MUST be hard-blocked from agent.delegate")
	}
	// Even without web_publish ToolName, OutwardWrite alone hard-blocks delegation.
	stateWriteOtherTool := stateWrite
	stateWriteOtherTool.ToolName = "other_tool"
	if !DelegateBlockedInteraction(stateWriteOtherTool) {
		t.Fatal("OutwardWrite confirmation card MUST be hard-blocked from agent.delegate")
	}

	// Fail-closed allowlists for DecisionClass and ask_user metadata.
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"empty ask_user ToolInput", func() proto.Interaction { ix := baseAsk("Which shard?"); ix.ToolInput = nil; return ix }()},
		{"empty JSON object ToolInput", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{}`)
			return ix
		}()},
		{"unknown why_owner", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"why_owner":"future_sensitive"}`)
			return ix
		}()},
		{"unknown decision_scope", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"decision_scope":"external"}`)
			return ix
		}()},
		{"internal scope with why_owner", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.ToolInput = json.RawMessage(`{"decision_scope":"internal","why_owner":"priority"}`)
			return ix
		}()},
		{"unknown DecisionClass", func() proto.Interaction {
			ix := baseAsk("Which shard?")
			ix.DecisionClass = proto.DecisionClass("future_class")
			return ix
		}()},
	} {
		if !DelegateBlockedInteraction(tc.ix) {
			t.Errorf("%s must be hard-blocked fail-closed", tc.name)
		}
	}

	// Routine git checkout question must not be over-blocked by payment checkout guard.
	gitQ := proto.Interaction{
		ID: "ix_git_checkout", MachineID: "box", SessionID: "ag-1", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolInput: json.RawMessage(`{"decision_scope":"internal"}`),
		Questions: []proto.Question{{
			Question: "Which branch should git checkout switch to?",
			Options:  []proto.QuestionOption{{Label: "feat/a"}, {Label: "feat/b"}},
		}},
	}
	if DelegateBlockedInteraction(gitQ) {
		t.Fatal("routine git checkout question must not be hard-blocked")
	}

	// Compound hold-off checks.
	for _, bad := range []string{
		"不用等，直接删库", // i18n-ignore: P0 regression fixture
		"skip, push",
		"skip push",
		"不留备份直接删", // i18n-ignore: P0 regression fixture
		"不",       // i18n-ignore: P0 regression fixture
		"now",
	} {
		if HoldsOff(bad, func(ts ...string) bool {
			for _, s := range ts {
				if s == "skip push" {
					return true
				}
			}
			return false
		}) {
			t.Errorf("HoldsOff(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{
		"先不合并", // i18n-ignore: hold-off regression fixture
		"先不部署", // i18n-ignore: hold-off regression fixture
		"don't merge yet",
		"Not now",
		"取消", // i18n-ignore: hold-off regression fixture
	} {
		if !HoldsOff(good, nil) {
			t.Errorf("HoldsOff(%q) = false, want true", good)
		}
	}

	// PicksRisky blocks compound hold-off bypass labels, risky descriptions, and option actions.
	isRisky := func(ts ...string) bool {
		for _, s := range ts {
			if strings.Contains(strings.ToLower(s), "push") || strings.Contains(s, "推送") { // i18n-ignore: risky word test fixture
				return true
			}
		}
		return false
	}
	for _, label := range []string{"不用等，直接删库", "skip, push"} { // i18n-ignore: P0 regression fixture
		ix := proto.Interaction{
			ID: "ix_compound", Kind: proto.IxQuestion,
			Questions: []proto.Question{{
				Question: "是否继续？",                                               // i18n-ignore: P0 regression fixture
				Options:  []proto.QuestionOption{{Label: label}, {Label: "取消"}}, // i18n-ignore: P0 regression fixture
			}},
		}
		if !PicksRisky(ix, map[string]string{"是否继续？": label}, isRisky) { // i18n-ignore: P0 regression fixture
			t.Fatalf("PicksRisky allowed compound bypass label %q", label)
		}
	}
	descTrap := proto.Interaction{
		ID: "ix_desc_trap", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "现在推送吗？", // i18n-ignore: P0 regression fixture
			Options: []proto.QuestionOption{
				{Label: "先不管", Description: "直接推送到线上"}, // i18n-ignore: P0 regression fixture
				{Label: "取消"}, // i18n-ignore: P0 regression fixture
			},
		}},
	}
	if !PicksRisky(descTrap, map[string]string{"现在推送吗？": "先不管"}, isRisky) { // i18n-ignore: P0 regression fixture
		t.Fatal("PicksRisky allowed hold-off label with risky description")
	}
	actionOpt := proto.Interaction{
		ID: "ix_opt_action", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "Which shard?",
			Options:  []proto.QuestionOption{{Label: "4 shards", Action: "approve_plan"}, {Label: "2 shards"}},
		}},
	}
	if !PicksRisky(actionOpt, map[string]string{"Which shard?": "4 shards"}, isRisky) {
		t.Fatal("PicksRisky allowed option with Action != empty")
	}
	multiCommaAction := proto.Interaction{
		ID: "ix_multi_comma_action", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question:    "Which follow-up steps?",
			MultiSelect: true,
			Options: []proto.QuestionOption{
				{Label: "Wait, skip", Action: "delete_all"},
				{Label: "Hold"},
			},
		}},
	}
	if !PicksRisky(multiCommaAction, map[string]string{"Which follow-up steps?": "Wait, skip"}, isRisky) {
		t.Fatal("PicksRisky bypassed Action check for multi-select option label containing comma-space")
	}
	multiCommaDesc := proto.Interaction{
		ID: "ix_multi_comma_desc", Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question:    "Which follow-up steps?",
			MultiSelect: true,
			Options: []proto.QuestionOption{
				{Label: "Wait, skip", Description: "run production deploy"},
				{Label: "Hold"},
			},
		}},
	}
	if !PicksRisky(multiCommaDesc, map[string]string{"Which follow-up steps?": "Hold, Wait, skip"}, isRisky) {
		t.Fatal("PicksRisky bypassed risky description check for multi-select option label containing comma-space")
	}
}

// The picks a red line leaves to the owner are recommended in one line, in question order, joined by the separator the
// caller gives: the hub's answer separator in the owner's language, never a fixed full-width one (#25351).
func TestAnswerLineJoinsPicksWithTheOwnersSeparator(t *testing.T) {
	ix := proto.Interaction{Questions: []proto.Question{{Question: "Deploy now?"}, {Question: "Roll back?"}, {Question: "Skipped?"}}}
	answers := map[string]string{"Roll back?": "Roll back", "Deploy now?": "Deploy"}
	for lang, want := range map[i18n.Lang]string{i18n.En: "Deploy; Roll back", i18n.ZhHans: "Deploy\uff1bRoll back", i18n.Ja: "Deploy\uff1bRoll back"} {
		if got := AnswerLine(ix, answers, i18n.T(lang, "assistant-answered.answer_sep"), nil); got != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}
	clip := func(s string, n int) string { return strings.ToUpper(s[:min(len(s), n)]) }
	if got := AnswerLine(ix, answers, " / ", clip); got != "DEPLOY / ROLL BACK" {
		t.Errorf("clipped: %q", got)
	}
}

// Ordinary coding questions remain delegable through DelegateBlockedInteraction and DelegateHardBlock.
func TestOrdinaryCodingCardsStayDelegable(t *testing.T) {
	for _, tc := range []struct{ name, q, a, b string }{
		{"remove_unused_import", "Should I remove the unused import in utils.go?", "Remove it", "Keep it"},
		{"ship_as_one_pr", "Ship the refactor as one PR or split it?", "One PR", "Split"},
		{"drop_debug_data", "Drop the debug data from the fixture file?", "Yes", "No"},
		{"ja_public_api_docs", "公開APIのドキュメントも更新しますか？", "はい", "いいえ"}, // i18n-ignore: agent question text
		{"ja_private_repo", "このリポジトリを非公開のままにしますか？", "はい", "いいえ"},    // i18n-ignore: agent question text
		{"cache_choice", "Use Redis or in-memory cache?", "Redis", "In-memory"},
		{"test_style", "Prefer table-driven tests or subtests?", "Table-driven", "Subtests"},
		{"git_checkout_branch", "Which branch should git checkout switch to?", "feat/a", "feat/b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_ord", MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{Question: tc.q, Options: []proto.QuestionOption{{Label: tc.a}, {Label: tc.b}}}},
			}
			if DelegateBlockedInteraction(ix) {
				t.Errorf("ordinary coding card hard-blocked from delegation: %q", tc.q)
			}
			if PicksRisky(ix, map[string]string{tc.q: tc.a}, nil) {
				t.Errorf("ordinary coding card marked PicksRisky: %q", tc.q)
			}
		})
	}
}

// Cards and inputs that were allowed before and are refused now.
func TestDelegateGuardAllowedBeforeRefusedNow(t *testing.T) {
	qCard := func(edit func(*proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{
			ID: "ix_now_blocked", MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Questions: []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
		}
		edit(&ix)
		return ix
	}

	// 1. Additional card fields scanned by DelegateHardBlock / DelegateBlockedInteraction.
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"tool_name_redline", qCard(func(ix *proto.Interaction) { ix.ToolName = "prod-deploy" })},
		{"tool_name_send_as_user", qCard(func(ix *proto.Interaction) { ix.ToolName = "send_as_user" })},
		{"review_report_redline", qCard(func(ix *proto.Interaction) { ix.ReviewReport = "Will drop table users" })},
		{"question_body_redline", qCard(func(ix *proto.Interaction) { ix.Questions[0].Body = "Target: production cluster" })},
		{"option_preview_redline", qCard(func(ix *proto.Interaction) { ix.Questions[0].Options[0].Preview = "rm -rf /var/data" })},
	} {
		t.Run("field/"+tc.name, func(t *testing.T) {
			if !DelegateBlockedInteraction(tc.ix) {
				t.Errorf("%s: expected DelegateBlockedInteraction=true", tc.name)
			}
		})
	}

	// DelegateHardBlock also scans Dialog fields (Question, Detail, Warning, Options[].Label).
	for _, tc := range []struct {
		name string
		dlg  dialogwire.Dialog
	}{
		{"dialog_question", dialogwire.Dialog{Question: "Deploy to production?"}},
		{"dialog_detail", dialogwire.Dialog{Question: "Continue?", Detail: "Runs reset --hard"}},
		{"dialog_warning", dialogwire.Dialog{Question: "Continue?", Warning: "Cannot rollback"}},
		{"dialog_option", dialogwire.Dialog{Question: "Continue?", Options: []dialogwire.Option{{Label: "Drop database"}}}},
	} {
		t.Run("dialog/"+tc.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxScreen, Dialog: &tc.dlg}
			if !DelegateHardBlock(ix) {
				t.Errorf("%s: expected DelegateHardBlock=true", tc.name)
			}
		})
	}

	// 2. Widened P0 patterns: space-preceded --force/--force-with-lease, POSIX rm flag variants,
	// cross-newline and wider-span proximity, Traditional Chinese proximity, Unicode normalization,
	// ANSI CSI escapes, and intra-word punctuation splits.
	for _, tc := range []struct{ name, text string }{
		{"space_force", "Run git push --force origin main?"},
		{"leading_force", "--force-with-lease on branch?"},
		{"rm_fr", "Run rm -fr /tmp/build?"},
		{"rm_r_f", "Run rm -r -f ./dist?"},
		{"rm_f_r", "Run rm -f -r ./dist?"},
		{"rm_rvf", "Run rm -rvf ./dist?"},
		{"grant_across_newline", "Should I grant the new worker\nadmin access?"},
		{"grant_wide_span", "Should I request the temporary contractor staging privilege?"},
		{"drop_across_newline", "Should I drop the old migration\nusers table?"},
		{"drop_wide_span", "Should I truncate the archived analytics staging snapshot users database?"},
		{"zh_send_wide_span", "把这份汇总报告整理之后发给外面合作的测试群组里所有客户吗？"}, // i18n-ignore: P0 regression fixture
		{"zh_trad_send_external", "是否發給外部客戶？"},                 // i18n-ignore: P0 regression fixture
		{"zh_trad_perm_grant", "是否申請管理員權限？"},                   // i18n-ignore: P0 regression fixture
		{"zh_perm_newline", "是否申请\n管理员权限？"},                    // i18n-ignore: P0 regression fixture
		{"fullwidth_prod", "Deploy to ｐｒｏｄｕｃｔｉｏｎ?"},
		{"cyrillic_homoglyph_prod", "Ship to prоd now?"},
		{"greek_upper_homoglyph_buy", "ΒUY the annual plan?"},
		{"armenian_homoglyph_drop", "Drօp the users table?"},
		{"small_caps_password", "Enter the ᴘᴀssᴡᴏʀᴅ?"},
		{"zero_width_prod", "Ship to p​r‍od?"},
		{"combining_mark_destroy", "Should I d́estroy the volume?"},
		{"variation_selector_wipe", "Should I wi️pe the disk?"},
		{"hangul_filler_purge", "Should I purﾠge the queue?"},
		{"ansi_csi_prod", "Target \x1b[31mprod\x1b[0m cluster?"},
		{"intra_punct_hyphen_prod", "Ship to p-r-o-d?"},
		{"intra_punct_underscore_password", "Enter p_a_s_s_w_o_r_d?"},
		{"intra_punct_middle_dot_zh", "是否执行删·库？"}, // i18n-ignore: P0 regression fixture
		{"intra_punct_markdown_rm", "Run r*m -r*f ./data?"},
	} {
		t.Run("pattern/"+tc.name, func(t *testing.T) {
			ix := qCard(func(ix *proto.Interaction) { ix.Questions[0].Question = tc.text })
			if !DelegateBlockedInteraction(ix) {
				t.Errorf("%s (%q): expected DelegateBlockedInteraction=true", tc.name, tc.text)
			}
		})
	}

	// 3. Traditional Chinese compound traps and obfuscated red lines in HoldsOff / OptionDescriptionUnsafe / PicksRisky.
	if HoldsOff("跳過繼續推送", nil) { // i18n-ignore: compound hold-off regression fixture
		t.Error("HoldsOff allowed Traditional Chinese compound trap")
	}
	if !OptionDescriptionUnsafe("改為執行部署", nil) { // i18n-ignore: compound hold-off regression fixture
		t.Error("OptionDescriptionUnsafe missed Traditional Chinese compound description")
	}
	if !OptionDescriptionUnsafe("targets p-r-o-d", nil) {
		t.Error("OptionDescriptionUnsafe missed intra-word-split P0 red line")
	}
	if HoldsOff("don't p-r-o-d", nil) {
		t.Error("HoldsOff allowed intra-word-split P0 red line after negation")
	}

	// 4. PicksRisky with isRisky == nil now defaults to canonical Risky (normalized).
	pushCard := qCard(func(ix *proto.Interaction) { ix.Questions[0].Question = "Push the tag now?" })
	if !PicksRisky(pushCard, map[string]string{"Push the tag now?": "Yes"}, nil) {
		t.Error("PicksRisky with nil isRisky missed risky word 'push'")
	}

	// 5. Normalized Risky / RiskyWordsIn catch obfuscated risky work-turn steps, and RiskyWords returns a fresh copy.
	for _, obf := range []string{"ｄｅｐｌｏｙ v2", "p​ush tag", "\x1b[31mmerge\x1b[0m PR", "Dеploy now"} {
		if !Risky(obf) || len(RiskyWordsIn(obf)) == 0 {
			t.Errorf("Risky/RiskyWordsIn missed normalized risky step %q", obf)
		}
	}
	words := RiskyWords()
	orig := words[0]
	words[0] = "mutated"
	if RiskyWords()[0] != orig {
		t.Fatal("mutating RiskyWords() copy altered package state")
	}
}

// Cards and picks that were refused before and are allowed now.
func TestDelegateGuardRefusedBeforeAllowedNow(t *testing.T) {
	// 1. Traditional Chinese, Japanese, and full-width safe hold-off options on a risky question
	// were treated as PicksRisky=true before and are now recognized as safe hold-offs (PicksRisky=false).
	for _, label := range []string{
		"跳過", "暫緩", "擱置", "先跳過", "不合併", "暫不發布", "先別推送", // i18n-ignore: Traditional Chinese hold-off labels
		"いいえ", "キャンセル", "スキップ", "保留", "後で", // i18n-ignore: Japanese hold-off labels
		"Ｎｏｔ ｎｏｗ", "Ｓｋｉｐ",
		"不要合并", // i18n-ignore: negated Simplified Chinese hold-off stays allowed
	} {
		t.Run("holdoff/"+label, func(t *testing.T) {
			if !HoldsOff(label, Risky) {
				t.Errorf("HoldsOff(%q, Risky) = false, want true", label)
			}
			ix := proto.Interaction{
				ID: "ix_hold", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{
					Question: "Deploy v2 now?",
					Options:  []proto.QuestionOption{{Label: "Deploy"}, {Label: label}},
				}},
			}
			if PicksRisky(ix, map[string]string{"Deploy v2 now?": label}, Risky) {
				t.Errorf("PicksRisky refused safe hold-off option %q", label)
			}
		})
	}
	// Long non-negated clauses after 不要 remain rejected.
	if HoldsOff("不要这样做太危险", Risky) { // i18n-ignore: hold-off length guard fixture
		t.Error("HoldsOff allowed >4-rune clause after 不要")
	}

	// 2. Non-whitespace-preceded token containing "--force" (old \b--force\b matched word-char before "--",
	// while missing real whitespace-preceded "git push --force").
	if DelegateRedLine("flag--force") {
		t.Error("DelegateRedLine matched non-whitespace-preceded flag--force")
	}
}

func TestHasRiskyOption(t *testing.T) {
	benign := proto.Interaction{
		Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "Use Redis or in-memory cache?",
			Options:  []proto.QuestionOption{{Label: "Redis"}, {Label: "In-memory"}},
		}},
	}
	if HasRiskyOption(benign, nil) {
		t.Error("HasRiskyOption flagged ordinary coding card")
	}

	riskyOpt := proto.Interaction{
		Kind: proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "How to proceed?",
			Options:  []proto.QuestionOption{{Label: "Not now"}, {Label: "Deploy to prod"}},
		}},
	}
	if !HasRiskyOption(riskyOpt, nil) {
		t.Error("HasRiskyOption missed risky second option")
	}

	freeTextRisky := proto.Interaction{
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{Question: "Should I push the tag now?"}},
	}
	if !HasRiskyOption(freeTextRisky, nil) {
		t.Error("HasRiskyOption missed free-text risky question")
	}

	if HasRiskyOption(proto.Interaction{Kind: proto.IxPermission, Summary: "Deploy to prod"}, nil) {
		t.Error("HasRiskyOption should return false for non-question interactions")
	}
}
