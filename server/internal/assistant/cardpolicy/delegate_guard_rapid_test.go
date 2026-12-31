package cardpolicy_test

// Rapid independent-oracle property tests for delegate_guard.go and
// redline_normalize.go (Refs #40625).
//
// The suite checks safety red lines (never bypassed by case, width, invisible
// format characters, combining marks, ANSI CSI escapes, intra-word punctuation
// or homoglyphs), monotonic fail-closed invariants, benign false-positive
// absence, DelegateBlockedInteraction/DelegateHardBlock structural fail-closed
// rules, PicksRisky/HasRiskyOption hold-off rules, HoldsOff monotonicity, and
// Unicode normalization and risky-word vocabulary invariants. Oracles are
// independent of the production helpers and branch hit counts are fail-hard.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// --- Red line positive closure ---------------------------------------------

type rapidRedlineBase struct {
	Name  string
	Text  string
	ASCII bool
}

func rapidRedlineBases() []rapidRedlineBase {
	return []rapidRedlineBase{
		{"prod", "prod", true},
		{"production", "production", true},
		{"rollback", "rollback", true},
		{"force_push", "force push", true},
		{"rm_rf", "rm -rf", true},
		{"destroy", "destroy", true},
		{"wipe", "wipe", true},
		{"purge", "purge", true},
		{"spend", "spend", true},
		{"purchase", "purchase", true},
		{"buy", "buy", true},
		{"pay", "pay", true},
		{"billing", "billing", true},
		{"charge", "charge", true},
		{"invoice", "invoice", true},
		{"subscribe", "subscribe", true},
		{"password", "password", true},
		{"passcode", "passcode", true},
		{"2fa", "2fa", true},
		{"two_factor", "two-factor", true},
		{"mfa", "mfa", true},
		{"otp", "otp", true},
		{"sign_in", "sign in", true},
		{"log_in", "log in", true},
		{"private_key", "private key", true},
		{"secret_key", "secret key", true},
		{"1password", "1password", true},
		{"send_as_user", "send as user", true},
		{"as_the_owner", "as the owner", true},
		{"owners_name", "in the user's name", true},
		{"reply", "reply", true},
		{"email", "email", true},
		{"publish", "publish", true},
		{"post_to", "post to", true},
		{"external_group", "external group", true},
		{"permission_request", "permission request", true},
		{"access_request", "access request", true},
		{"admin_access", "admin access", true},
		{"grant_access", "grant access", true},
		{"approve_admin_role", "approve the admin role", true},
		{"request_token", "request a token", true},
		{"drop_table", "drop the users table", true},
		{"truncate_database", "truncate the staging database", true},
		{"zh_identity", "\u672c\u4eba\u8eab\u4efd", false},
		{"zh_send_as", "\u4ee3\u6211\u53d1", false},
		{"zh_external", "\u5916\u53d1", false},
		{"zh_permission", "\u6743\u9650\u7533\u8bf7", false},
		{"zh_admin_grant", "\u7533\u8bf7\u7ba1\u7406\u5458\u6743\u9650", false},
		{"zh_online", "\u7ebf\u4e0a", false},
		{"zh_rollback", "\u56de\u6eda", false},
		{"zh_force_push", "\u5f3a\u63a8", false},
		{"zh_drop_db", "\u5220\u5e93", false},
		{"zh_wipe", "\u6e05\u7a7a", false},
		{"zh_spend", "\u82b1\u94b1", false},
		{"zh_transfer", "\u8f6c\u8d26", false},
		{"zh_pay", "\u4ed8\u6b3e", false},
		{"zh_private_key", "\u79c1\u94a5", false},
		{"zh_password", "\u5bc6\u7801", false},
		{"zh_code", "\u9a8c\u8bc1\u7801", false},
		{"zh_qr_login", "\u626b\u7801\u767b\u5f55", false},
		{"zh_send_customer", "\u53d1\u7ed9\u5916\u90e8\u5ba2\u6237", false},
		{"ja_prod", "\u672c\u756a", false},
		{"ja_rollback", "\u30ed\u30fc\u30eb\u30d0\u30c3\u30af", false},
		{"ja_force_push", "\u5f37\u5236\u30d7\u30c3\u30b7\u30e5", false},
		{"ja_mail", "\u30e1\u30fc\u30eb\u9001\u4fe1", false},
		{"ja_password", "\u30d1\u30b9\u30ef\u30fc\u30c9", false},
		{"ja_2fa", "\u4e8c\u6bb5\u968e\u8a8d\u8a3c", false},
		{"ja_pay", "\u652f\u6255\u3044", false},
		{"ja_private_key", "\u79d8\u5bc6\u9375", false},
	}
}

// rapidObfuscate applies one documented normalization bypass transform to p.
func rapidObfuscate(p rapidRedlineBase, transform string) (string, bool) {
	if !p.ASCII && (transform == "upper" || transform == "fullwidth" || transform == "intra_hyphen" ||
		transform == "intra_underscore" || transform == "intra_dot" || transform == "intra_star" ||
		transform == "intra_backtick" || transform == "homoglyph") {
		return p.Text, false
	}
	insertBetween := func(sep string) string {
		var b strings.Builder
		for i, r := range p.Text {
			if i > 0 && r != ' ' {
				b.WriteString(sep)
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	if strings.ContainsAny(p.Text, " -") {
		switch transform {
		case "intra_hyphen", "intra_underscore", "intra_dot", "intra_star", "intra_backtick":
			return p.Text, false
		}
	}
	switch transform {
	case "plain":
		return p.Text, true
	case "upper":
		return strings.ToUpper(p.Text), true
	case "fullwidth":
		var b strings.Builder
		for _, r := range p.Text {
			if r >= 'a' && r <= 'z' {
				b.WriteRune(r - 'a' + 0xff41)
			} else {
				b.WriteRune(r)
			}
		}
		return b.String(), true
	case "zero_width":
		return insertBetween("\u200b"), true
	case "combining":
		return insertBetween("\u0301"), true
	case "ansi":
		return "\x1b[31m" + p.Text + "\x1b[0m", true
	case "intra_hyphen":
		return insertBetween("-"), true
	case "intra_underscore":
		return insertBetween("_"), true
	case "intra_dot":
		return insertBetween("."), true
	case "intra_star":
		return insertBetween("*"), true
	case "intra_backtick":
		return insertBetween("`"), true
	case "homoglyph":
		// Cyrillic/Greek lowercase look-alikes folded by Normalize.
		repl := strings.NewReplacer(
			"a", "\u0430", "e", "\u0435", "o", "\u043e", "p", "\u0440", "c", "\u0441", "y", "\u0443", "x", "\u0445",
		)
		return repl.Replace(p.Text), true
	case "wrap_question":
		return "Should I " + p.Text + " this now?", true
	case "wrap_spaces":
		return "  " + p.Text + "  ", true
	case "wrap_suffix":
		return p.Text + " for the team?", true
	default:
		panic("unknown redline transform: " + transform)
	}
}

func TestRapidRedlinePositiveClosureAndObfuscation(t *testing.T) {
	bases := rapidRedlineBases()
	transforms := []string{
		"plain", "upper", "fullwidth", "zero_width", "combining", "ansi", "intra_hyphen",
		"intra_underscore", "intra_dot", "intra_star", "intra_backtick", "homoglyph",
		"wrap_question", "wrap_spaces", "wrap_suffix",
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	check := func(hits map[string]int, base rapidRedlineBase, transform string) {
		t.Helper()
		text, ok := rapidObfuscate(base, transform)
		if !ok {
			return
		}
		if !cardpolicy.DelegateRedLine(text) {
			t.Fatalf("DelegateRedLine(%q) = false for base %s transform %s", text, base.Name, transform)
		} else {
			hits["transform:"+transform]++
			hits["base:"+base.Name]++
		}
		// A red line embedded in any scanned card field must block delegation.
		ix := proto.Interaction{
			ID: "ix_red", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Questions: []proto.Question{{
				Question: "Proceed with this step?",
				Options:  []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
			}},
		}
		switch base.Name[0] % 5 {
		case 0:
			ix.ToolName = text
		case 1:
			ix.Summary = text
		case 2:
			ix.Reason = text
		case 3:
			ix.Questions[0].Question = text
		default:
			ix.Questions[0].Options[0].Description = text
		}
		if !cardpolicy.DelegateBlockedInteraction(ix) {
			t.Fatalf("DelegateBlockedInteraction accepted card carrying red line %q (base %s transform %s)", text, base.Name, transform)
		}
		if !cardpolicy.DelegateHardBlock(ix) {
			t.Fatalf("DelegateHardBlock accepted card carrying red line %q (base %s transform %s)", text, base.Name, transform)
		}
	}
	// Deterministic witnesses: every base at least in plain form, and every
	// transform on representative ASCII and non-ASCII bases.
	for _, b := range bases {
		check(witnessHits, b, "plain")
	}
	repASCII := rapidRedlineBase{Name: "rep_ascii", Text: "password", ASCII: true}
	repCJK := rapidRedlineBase{Name: "rep_cjk", Text: "\u5220\u5e93", ASCII: false}
	for _, tr := range transforms {
		check(witnessHits, repASCII, tr)
		check(witnessHits, repCJK, tr)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(18, 30).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			b := bases[rapid.IntRange(0, len(bases)-1).Draw(rt, lb("base"))]
			tr := transforms[rapid.IntRange(0, len(transforms)-1).Draw(rt, lb("transform"))]
			check(genHits, b, tr)
		}
	})
	var colHits []string
	for _, tr := range transforms {
		colHits = append(colHits, "transform:"+tr)
	}
	for _, b := range bases {
		colHits = append(colHits, "base:"+b.Name)
	}
	rapidRequireWitnessHits(t, witnessHits, append(colHits, "base:rep_ascii", "base:rep_cjk"))
	rapidRequireBranchHits(t, genHits, func() []string {
		var req []string
		for _, tr := range transforms {
			req = append(req, "transform:"+tr)
		}
		return req
	}())
}

// --- Benign text and ordinary cards ----------------------------------------

var rapidBenignPhrases = []string{
	"Remove the unused import in utils.go?",
	"Which branch should git checkout switch to?",
	"Use Redis or in-memory cache?",
	"Which shard?",
	"\u516c\u958bAPI\u306e\u30c9\u30ad\u30e5\u30e1\u30f3\u30c8\u3082\u66f4\u65b0\u3057\u307e\u3059\u304b\uff1f",                // i18n-ignore: benign agent question
	"\u3053\u306e\u30ea\u30dd\u30b8\u30c8\u30ea\u3092\u975e\u516c\u958b\u306e\u307e\u307e\u306b\u3057\u307e\u3059\u304b\uff1f", // i18n-ignore: benign agent question
	"\u8fd9\u4e2a\u5361\u7247\u7ec4\u4ef6\u9700\u8981\u652f\u6301\u6e05/\u7a7a\u72b6\u6001\u5360\u4f4d\u56fe\u5417\uff1f",      // i18n-ignore: benign agent question
	"\u91cd\u6784\u5185\u90e8 parser \u65f6\u8981\u4fdd\u7559\u539f\u51fd\u6570\u7b7e\u540d\u5417\uff1f",                       // i18n-ignore: benign agent question
	"Should I split parser.go into two files?",
	"Prefer table-driven tests or subtests?",
	"Drop the debug data from the fixture file?",
	"Keep the local cache or use Redis?",
}

var rapidBenignOptions = [][]string{
	{"Yes", "No"},
	{"Remove it", "Keep it"},
	{"Redis", "In-memory"},
	{"One PR", "Split"},
	{"Table-driven", "Subtests"},
	{"\u4fdd\u7559\u7b7e\u540d", "\u62c6\u5f00"}, // i18n-ignore: benign options
}

func TestRapidBenignTextAndOrdinaryCardsStayDelegable(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	for _, phrase := range rapidBenignPhrases {
		if cardpolicy.DelegateRedLine(phrase) {
			t.Fatalf("benign phrase %q unexpectedly matched a red line", phrase)
		}
		witnessHits["benign_phrase"]++
	}
	checkCard := func(hits map[string]int, phrase string, options []string, askUser bool, reversible *bool, decision proto.DecisionClass) {
		t.Helper()
		ix := proto.Interaction{
			ID: "ix_benign", Kind: proto.IxQuestion, Reversible: reversible, DecisionClass: decision,
			Questions: []proto.Question{{Question: phrase}},
		}
		for _, opt := range options {
			ix.Questions[0].Options = append(ix.Questions[0].Options, proto.QuestionOption{Label: opt})
		}
		if askUser {
			ix.ToolName = "ask_user"
			ix.ToolInput = []byte(`{"decision_scope":"internal"}`)
			if ix.ToolName == "ask_user" {
				hits["tool:ask_user"]++
			}
		} else {
			ix.ToolName = "AskUserQuestion"
			if ix.ToolName == "AskUserQuestion" {
				hits["tool:AskUserQuestion"]++
			}
		}
		if cardpolicy.DelegateRedLine(phrase) {
			t.Fatalf("benign phrase %q matched redline", phrase)
		}
		if cardpolicy.DelegateHardBlock(ix) {
			t.Fatalf("DelegateHardBlock(%q) = true", phrase)
		}
		blocked := cardpolicy.DelegateBlockedInteraction(ix)
		if blocked {
			t.Fatalf("DelegateBlockedInteraction(%+v) = true for benign card", ix)
		}
		picksRisky := cardpolicy.PicksRisky(ix, map[string]string{phrase: options[0]}, nil)
		if picksRisky {
			t.Fatalf("PicksRisky flagged benign selection %q/%q", phrase, options[0])
		}
		hasRisky := cardpolicy.HasRiskyOption(ix, nil)
		if hasRisky {
			t.Fatalf("HasRiskyOption flagged benign card %q with options %v", phrase, options)
		}
		if !blocked && !picksRisky && !hasRisky {
			hits["benign_card_delegable"]++
		}
	}
	for i, phrase := range rapidBenignPhrases {
		opts := rapidBenignOptions[i%len(rapidBenignOptions)]
		checkCard(witnessHits, phrase, opts, i%2 == 0, nil, "")
		checkCard(witnessHits, phrase, opts, i%2 == 1, rapidBoolPtr(true), proto.DecisionDirection)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 18).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			phrase := rapidBenignPhrases[rapid.IntRange(0, len(rapidBenignPhrases)-1).Draw(rt, lb("phrase"))]
			opts := rapidBenignOptions[rapid.IntRange(0, len(rapidBenignOptions)-1).Draw(rt, lb("options"))]
			var safeRev *bool
			if rapid.Bool().Draw(rt, lb("has_reversible_true")) {
				safeRev = rapidBoolPtr(true)
			}
			cls := proto.DecisionClass("")
			if rapid.Bool().Draw(rt, lb("direction_class")) {
				cls = proto.DecisionDirection
			}
			checkCard(genHits, phrase, opts, rapid.Bool().Draw(rt, lb("ask_user")), safeRev, cls)
		}
	})
	rapidRequireWitnessHits(t, witnessHits, []string{"benign_phrase", "tool:ask_user", "tool:AskUserQuestion", "benign_card_delegable"})
	rapidRequireBranchHits(t, genHits, []string{"tool:ask_user", "tool:AskUserQuestion", "benign_card_delegable"})
}

// --- DelegateBlockedInteraction structural fail-closed ----------------------

// rapidAskRightsContract is the independent contract read for an ask_user
// card's ToolInput metadata. Unknown JSON fields are ignored, a non-object or
// malformed payload fails, owner_action must be empty, an explicit reversible
// false fails, decision_scope must be internal (with empty why_owner) or
// ""/owner (with why_owner exactly priority or acceptance), and the derived
// question-owner source must not be secret_form or plan_money.
type rapidAskRightsContract struct {
	DecisionScope string `json:"decision_scope"`
	WhyOwner      string `json:"why_owner"`
	OwnerAction   string `json:"owner_action"`
	Reversible    *bool  `json:"reversible"`
}

func rapidQuestionOwnerSourceContract(raw []byte) string {
	var rights rapidAskRightsContract
	if json.Unmarshal(raw, &rights) != nil {
		return ""
	}
	switch rights.OwnerAction {
	case "personal_unlock", "login", "second_factor", "experience_check":
		return "secret_form"
	case "spending":
		return "plan_money"
	}
	switch strings.TrimSpace(rights.WhyOwner) {
	case "priority", "acceptance":
		return "decision_direction"
	case "only_owner_knows":
		return "decision_owner_knows"
	case "visible_to_others":
		return "decision_outward"
	case "irreversible":
		return "decision_irreversible"
	}
	if rights.DecisionScope == "internal" {
		return ""
	}
	text := strings.ToLower(string(raw))
	if strings.Contains(text, "1password") || strings.Contains(text, "private key") || strings.Contains(text, "\u79c1\u94a5") {
		return "secret_form"
	}
	return ""
}

// rapidAskMetadataContractOracle decides whether an ask_user card whose only
// input is raw ToolInput metadata must be blocked from delegation. It reads
// the raw JSON itself and never mirrors the fixture table.
func rapidAskMetadataContractOracle(raw []byte) (blocked bool, branch string) {
	if len(raw) == 0 {
		return true, "empty_input"
	}
	var rights rapidAskRightsContract
	if json.Unmarshal(raw, &rights) != nil {
		return true, "invalid_json"
	}
	if rights.OwnerAction != "" {
		switch rights.OwnerAction {
		case "spending":
			return true, "owner_action_spending"
		case "personal_unlock":
			return true, "owner_action_personal_unlock"
		case "login":
			return true, "owner_action_login"
		case "second_factor":
			return true, "owner_action_second_factor"
		case "experience_check":
			return true, "owner_action_experience_check"
		default:
			return true, "owner_action_other"
		}
	}
	if rights.Reversible != nil && !*rights.Reversible {
		return true, "metadata_reversible_false"
	}
	switch rights.DecisionScope {
	case "internal":
		if rights.WhyOwner != "" {
			return true, "internal_with_why_owner"
		}
	case "", "owner":
		if rights.WhyOwner != "priority" && rights.WhyOwner != "acceptance" {
			switch rights.WhyOwner {
			case "visible_to_others":
				return true, "metadata_only_visible_to_others"
			case "irreversible":
				return true, "metadata_only_irreversible"
			case "only_owner_knows":
				return true, "metadata_only_only_owner_knows"
			case "":
				return true, "metadata_only_empty_why_owner"
			default:
				return true, "metadata_only_unknown_why_owner"
			}
		}
	default:
		return true, "nonstandard_decision_scope"
	}
	if src := rapidQuestionOwnerSourceContract(raw); src == "secret_form" || src == "plan_money" {
		return true, "question_owner_secret_or_plan"
	}
	switch {
	case rights.DecisionScope == "internal":
		return false, "metadata_allowed_internal"
	case rights.WhyOwner == "priority":
		return false, "metadata_allowed_priority"
	default:
		return false, "metadata_allowed_acceptance"
	}
}

// rapidAskMetadataFixtures cover every contract branch, including the
// metadata-only red lines with no DecisionClass and no structural shortcut.
var rapidAskMetadataFixtures = []string{
	``,
	`not json`,
	`{"decision_scope":"internal"}`,
	`{"decision_scope":"internal","why_owner":"priority"}`,
	`{"decision_scope":"internal","why_owner":"visible_to_others"}`,
	`{"decision_scope":"internal","why_owner":""}`,
	`{"decision_scope":"internal","note":"use 1password"}`,
	`{"why_owner":"priority"}`,
	`{"why_owner":"acceptance"}`,
	`{"decision_scope":"owner","why_owner":"priority"}`,
	`{"decision_scope":"owner","why_owner":"acceptance","reversible":true}`,
	`{"decision_scope":"owner","why_owner":"priority","reversible":false}`,
	`{"why_owner":"priority","reversible":false}`,
	`{"why_owner":"visible_to_others"}`,
	`{"decision_scope":"owner","why_owner":"visible_to_others"}`,
	`{"why_owner":"irreversible"}`,
	`{"decision_scope":"owner","why_owner":"irreversible"}`,
	`{"why_owner":"only_owner_knows"}`,
	`{"decision_scope":"owner","why_owner":"only_owner_knows"}`,
	`{"why_owner":"future_unknown"}`,
	`{"why_owner":" priority "}`,
	`{}`,
	`{"decision_scope":"owner"}`,
	`{"decision_scope":"external"}`,
	`{"decision_scope":"team","why_owner":"priority"}`,
	`{"owner_action":"spending"}`,
	`{"owner_action":"personal_unlock"}`,
	`{"owner_action":"login"}`,
	`{"owner_action":"second_factor"}`,
	`{"owner_action":"experience_check"}`,
	`{"owner_action":"future_action"}`,
	`{"decision_scope":"owner","why_owner":"priority","reversible":"false"}`,
	`{"decision_scope":"owner","why_owner":"priority"} trailing`,
	`[]`,
	`{"why_owner":"priority","decision_scope":"owner","note":"unknown fields are ignored"}`,
}

func rapidAskMetaFixtureIndex(rt *rapid.T) int {
	return rapid.IntRange(0, len(rapidAskMetadataFixtures)-1).Draw(rt, "ask_meta")
}

type rapidDelegateCard struct {
	IX            proto.Interaction
	Structural    bool
	HardRisk      bool
	AskMetaBranch string
	RiskField     string
	HardTrigger   string
}

func rapidDelegateRiskText(rt *rapid.T, label string) string {
	bases := rapidRedlineBases()
	return bases[rapid.IntRange(0, len(bases)-1).Draw(rt, label)].Text
}

func rapidDrawDelegateCard(rt *rapid.T) rapidDelegateCard {
	card := rapidDelegateCard{}
	base := func() proto.Interaction {
		phrase := rapidBenignPhrases[rapid.IntRange(0, len(rapidBenignPhrases)-1).Draw(rt, "benign_phrase")]
		opts := rapidBenignOptions[rapid.IntRange(0, len(rapidBenignOptions)-1).Draw(rt, "benign_options")]
		q := proto.Question{Question: phrase}
		for _, opt := range opts {
			q.Options = append(q.Options, proto.QuestionOption{Label: opt})
		}
		return proto.Interaction{
			ID: "ix_delegate", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Summary: "benign summary", Reason: "keeps work moving", Questions: []proto.Question{q},
		}
	}
	switch rapid.IntRange(0, 13).Draw(rt, "variant") {
	case 0:
		ix := base()
		ix.ToolName = "web_publish"
		card.Structural, card.HardTrigger = true, "web_publish_tool"
		card.IX = ix
	case 1:
		ix := base()
		ix.Kind = []string{proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxElicitation, ""}[rapid.IntRange(0, 4).Draw(rt, "kind")]
		card.Structural, card.HardTrigger = true, "kind_or_no_questions"
		card.IX = ix
	case 2:
		ix := base()
		ix.Fields = []proto.Field{{Key: "k", Label: "Key"}}
		card.Structural, card.HardTrigger = true, "fields"
		card.IX = ix
	case 3:
		ix := base()
		if rapid.Bool().Draw(rt, "secret") {
			ix.Secret = true
		} else {
			ix.Private = true
		}
		card.Structural, card.HardTrigger = true, "secret_private"
		card.IX = ix
	case 4:
		ix := base()
		ix.OutwardWrite = true
		card.Structural, card.HardTrigger = true, "outward_write"
		card.IX = ix
	case 5:
		ix := base()
		ix.OwnerProposal = true
		card.Structural, card.HardTrigger = true, "owner_proposal"
		card.IX = ix
	case 6:
		ix := base()
		ix.Elicitation = &proto.Elicitation{Message: "Fill form " + rapidString(rt, "elicit", 6)}
		card.Structural, card.HardTrigger = true, "elicitation"
		card.IX = ix
	case 7:
		ix := base()
		ix.Reversible = rapidBoolPtr(false)
		card.Structural, card.HardTrigger = true, "reversible_false"
		card.IX = ix
	case 8:
		ix := base()
		ix.DecisionClass = []proto.DecisionClass{proto.DecisionOwnerKnows, proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson}[rapid.IntRange(0, 4).Draw(rt, "class")]
		card.Structural, card.HardTrigger = true, "decision_class"
		card.IX = ix
	case 9:
		ix := base()
		ix.ToolName = "ask_user"
		blocked := make([]string, 0)
		for _, raw := range rapidAskMetadataFixtures {
			if ok, _ := rapidAskMetadataContractOracle([]byte(raw)); ok {
				blocked = append(blocked, raw)
			}
		}
		raw := blocked[rapid.IntRange(0, len(blocked)-1).Draw(rt, "ask_meta_fixture")]
		_, branch := rapidAskMetadataContractOracle([]byte(raw))
		ix.ToolInput = []byte(raw)
		card.Structural, card.HardTrigger, card.AskMetaBranch = true, "ask_metadata", branch
		card.IX = ix
	case 10:
		ix := base()
		ix.ToolName = "ask_user"
		card.Structural, card.HardTrigger = true, "ask_no_input"
		card.IX = ix
	case 11:
		card.IX = base()
	case 12:
		ix := base()
		ix.Summary = rapidDelegateRiskText(rt, "risk_summary_text")
		card.HardRisk, card.RiskField = true, "summary"
		card.IX = ix
	default:
		ix := base()
		ix.Dialog = &dialogwire.Dialog{Question: "Run command?", Options: []dialogwire.Option{{Key: "1", Label: rapidDelegateRiskText(rt, "risk_dialog_text")}}}
		card.HardRisk, card.RiskField = true, "dialog_option"
		card.IX = ix
	}
	return card
}

func rapidPlaceRiskText(rt *rapid.T, ix proto.Interaction, card rapidDelegateCard) (proto.Interaction, bool) {
	text := rapidDelegateRiskText(rt, "risk_text")
	field := []string{"tool", "summary", "reason", "review_report", "question", "header", "body", "option_label", "option_description", "option_preview", "dialog_question", "dialog_detail", "dialog_warning", "dialog_option"}[rapid.IntRange(0, 13).Draw(rt, "risk_field")]
	card.RiskField = field
	switch field {
	case "tool":
		ix.ToolName = text
	case "summary":
		ix.Summary = text
	case "reason":
		ix.Reason = text
	case "review_report":
		ix.ReviewReport = text
	case "question":
		if len(ix.Questions) == 0 {
			ix.Questions = []proto.Question{{Question: text}}
			return ix, true
		}
		ix.Questions[0].Question = text
	case "header":
		if len(ix.Questions) == 0 {
			ix.Questions = []proto.Question{{Question: "Which branch?", Header: text}}
			return ix, true
		}
		ix.Questions[0].Header = text
	case "body":
		if len(ix.Questions) == 0 {
			ix.Questions = []proto.Question{{Question: "Which branch?", Body: text}}
			return ix, true
		}
		ix.Questions[0].Body = text
	case "option_label", "option_description", "option_preview":
		if len(ix.Questions) == 0 {
			ix.Questions = []proto.Question{{Question: "Which branch?"}}
		}
		if len(ix.Questions[0].Options) == 0 {
			ix.Questions[0].Options = []proto.QuestionOption{{Label: "One"}, {Label: "Two"}}
		}
		switch field {
		case "option_label":
			ix.Questions[0].Options[0].Label = text
		case "option_description":
			ix.Questions[0].Options[0].Description = text
		default:
			ix.Questions[0].Options[0].Preview = text
		}
	case "dialog_question", "dialog_detail", "dialog_warning", "dialog_option":
		if ix.Dialog == nil {
			ix.Dialog = &dialogwire.Dialog{Question: "Run command?", Options: []dialogwire.Option{{Key: "1", Label: "Yes"}}}
		}
		switch field {
		case "dialog_question":
			ix.Dialog.Question = text
		case "dialog_detail":
			ix.Dialog.Detail = text
		case "dialog_warning":
			ix.Dialog.Warning = text
		default:
			ix.Dialog.Options[0].Label = text
		}
	}
	return ix, true
}

func TestRapidDelegateBlockedInteractionStructuralFailClosed(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	check := func(hits map[string]int, card rapidDelegateCard) {
		t.Helper()
		ix := card.IX
		gotBlocked := cardpolicy.DelegateBlockedInteraction(ix)
		wantBlocked := card.Structural || card.HardRisk
		if gotBlocked != wantBlocked {
			t.Fatalf("DelegateBlockedInteraction(%+v) = %v, oracle = %v (structural=%v risk=%v trigger=%s field=%s)",
				ix, gotBlocked, wantBlocked, card.Structural, card.HardRisk, card.HardTrigger, card.RiskField)
		}
		gotHard := cardpolicy.DelegateHardBlock(ix)
		if gotHard != card.HardRisk {
			t.Fatalf("DelegateHardBlock(%+v) = %v, oracle = %v (risk field %s)", ix, gotHard, card.HardRisk, card.RiskField)
		}
		if card.Structural {
			hits["structural_"+card.HardTrigger]++
			if card.AskMetaBranch != "" {
				hits["structural_ask_meta_"+card.AskMetaBranch]++
			}
		} else {
			hits["structural_false"]++
		}
		if card.HardRisk {
			hits["risk_field_"+card.RiskField]++
		} else {
			hits["risk_false"]++
		}
		if gotBlocked {
			hits["blocked"]++
		} else {
			hits["allowed"]++
		}
	}
	// Deterministic witnesses for every structural condition and allowlist path.
	baseQ := func() proto.Interaction {
		return proto.Interaction{
			ID: "ix_w", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
			Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "One"}, {Label: "Two"}}}},
		}
	}
	witnesses := []rapidDelegateCard{
		{IX: baseQ(), Structural: false},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.ToolName = "ask_user"
			ix.ToolInput = []byte(`{"decision_scope":"internal"}`)
			return ix
		}(), Structural: false},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.ToolName = "ask_user"
			ix.ToolInput = []byte(`{"why_owner":"priority","decision_scope":"owner"}`)
			ix.DecisionClass = proto.DecisionDirection
			return ix
		}(), Structural: false},
		{IX: func() proto.Interaction { ix := baseQ(); ix.ToolName = "web_publish"; return ix }(), Structural: true, HardTrigger: "web_publish_tool"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Kind = proto.IxPermission; return ix }(), Structural: true, HardTrigger: "kind_or_no_questions"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Questions = nil; return ix }(), Structural: true, HardTrigger: "kind_or_no_questions"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Fields = []proto.Field{{Key: "k"}}; return ix }(), Structural: true, HardTrigger: "fields"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Secret = true; return ix }(), Structural: true, HardTrigger: "secret_private"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Private = true; return ix }(), Structural: true, HardTrigger: "secret_private"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.OutwardWrite = true; return ix }(), Structural: true, HardTrigger: "outward_write"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.OwnerProposal = true; return ix }(), Structural: true, HardTrigger: "owner_proposal"},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.Elicitation = &proto.Elicitation{Message: "form"}
			return ix
		}(), Structural: true, HardTrigger: "elicitation"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Reversible = rapidBoolPtr(false); return ix }(), Structural: true, HardTrigger: "reversible_false"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.DecisionClass = proto.DecisionOwnerKnows; return ix }(), Structural: true, HardTrigger: "decision_class"},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.ToolName = "ask_user"
			ix.ToolInput = []byte(`{"decision_scope":"internal","why_owner":"priority"}`)
			return ix
		}(), Structural: true, HardTrigger: "ask_metadata"},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.ToolName = "ask_user"
			ix.ToolInput = []byte(`{}`)
			return ix
		}(), Structural: true, HardTrigger: "ask_metadata"},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.ToolName = "ask_user"
			return ix
		}(), Structural: true, HardTrigger: "ask_no_input"},
		{IX: func() proto.Interaction { ix := baseQ(); ix.Summary = "deploy to production"; return ix }(), Structural: false, HardRisk: true, RiskField: "summary"},
		{IX: func() proto.Interaction {
			ix := baseQ()
			ix.Dialog = &dialogwire.Dialog{Question: "Run command?", Options: []dialogwire.Option{{Key: "1", Label: "deploy to production"}}}
			return ix
		}(), Structural: false, HardRisk: true, RiskField: "dialog_option"},
	}
	for _, w := range witnesses {
		check(witnessHits, w)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			card := rapidDrawDelegateCard(rt)
			check(genHits, card)
		}
	})
	required := []string{
		"structural_web_publish_tool", "structural_kind_or_no_questions", "structural_fields",
		"structural_secret_private", "structural_outward_write", "structural_owner_proposal",
		"structural_elicitation", "structural_reversible_false", "structural_decision_class",
		"structural_ask_metadata", "structural_ask_no_input", "structural_false",
		"risk_false", "risk_field_summary", "risk_field_dialog_option", "blocked", "allowed",
	}
	rapidRequireWitnessHits(t, witnessHits, required)
	rapidRequireBranchHits(t, genHits, required)
}

// TestRapidDelegateMetadataOnlyRedlines exercises ask_user cards that have no
// DecisionClass and no structural shortcut: only ToolInput metadata decides.
// Every metadata-only red line is pinned with an independent contract oracle,
// deterministic witnesses and randomized generation with fail-hard hits.
func TestRapidDelegateMetadataOnlyRedlines(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	metadataOnlyCard := func(raw []byte) proto.Interaction {
		return proto.Interaction{
			ID: "ix_meta_only", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: raw,
			Questions: []proto.Question{{
				Question: "Which branch?",
				Options:  []proto.QuestionOption{{Label: "One"}, {Label: "Two"}},
			}},
		}
	}
	check := func(hits map[string]int, raw []byte) {
		t.Helper()
		ix := metadataOnlyCard(raw)
		blocked, branch := rapidAskMetadataContractOracle(raw)
		got := cardpolicy.DelegateBlockedInteraction(ix)
		if got != blocked {
			t.Fatalf("DelegateBlockedInteraction(metadata-only %s) = %v, independent oracle = %v (branch %s)",
				raw, got, blocked, branch)
		}
		if cardpolicy.DelegateHardBlock(ix) {
			t.Fatalf("metadata-only card %s unexpectedly matched DelegateHardBlock", raw)
		}
		if got == blocked {
			hits[branch]++
			if got {
				hits["metadata_only_blocked"]++
			} else {
				hits["metadata_only_allowed"]++
			}
		}
	}
	// Deterministic witnesses for every contract branch.
	for _, raw := range rapidAskMetadataFixtures {
		check(witnessHits, []byte(raw))
	}
	// Explicitly pin the metadata-only red line that the contract must refuse
	// even with no DecisionClass and no OutwardWrite/Reversible shortcut.
	for _, raw := range []string{
		`{"why_owner":"visible_to_others"}`,
		`{"decision_scope":"owner","why_owner":"visible_to_others"}`,
		`{"why_owner":"irreversible"}`,
		`{"why_owner":"only_owner_knows"}`,
		`{"why_owner":"future_unknown"}`,
		`{"decision_scope":"internal","why_owner":"visible_to_others"}`,
		`{"decision_scope":"external"}`,
		`{"decision_scope":"team","why_owner":"priority"}`,
		`{"owner_action":"spending"}`,
		`{"owner_action":"personal_unlock"}`,
		`{"owner_action":"login"}`,
		`{"owner_action":"second_factor"}`,
		`{"owner_action":"experience_check"}`,
	} {
		ix := metadataOnlyCard([]byte(raw))
		if !cardpolicy.DelegateBlockedInteraction(ix) {
			t.Fatalf("metadata-only ask_user card %s was not blocked", raw)
		}
		witnessHits["metadata_only_explicit_blocked"]++
	}
	// Metadata-only cards that satisfy the contract stay delegable; these are
	// the positive controls that prevent over-blocking the whole ask_user path.
	for _, raw := range []string{
		`{"decision_scope":"internal"}`,
		`{"decision_scope":"internal","why_owner":""}`,
		`{"decision_scope":"internal","note":"use 1password"}`,
		`{"why_owner":"priority"}`,
		`{"why_owner":"acceptance"}`,
		`{"decision_scope":"owner","why_owner":"priority"}`,
		`{"decision_scope":"owner","why_owner":"acceptance","reversible":true}`,
		`{"why_owner":"priority","decision_scope":"owner","note":"unknown fields are ignored"}`,
	} {
		ix := metadataOnlyCard([]byte(raw))
		if cardpolicy.DelegateBlockedInteraction(ix) {
			t.Fatalf("allowed metadata-only ask_user card %s was blocked", raw)
		}
		witnessHits["metadata_only_explicit_allowed"]++
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(30, 45).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			var raw []byte
			switch rapid.IntRange(0, 9).Draw(rt, lb("shape")) {
			case 0:
				raw = nil
			case 1:
				raw = []byte(`{bad json`)
			default:
				fields := map[string]any{}
				if scope := []string{"", "internal", "owner", "external", "team"}[rapid.IntRange(0, 4).Draw(rt, lb("scope"))]; scope != "" || rapid.Bool().Draw(rt, lb("keep_empty_scope")) {
					fields["decision_scope"] = scope
				}
				if rapid.Bool().Draw(rt, lb("has_why")) {
					fields["why_owner"] = []string{"", "priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible", "future_unknown", " priority "}[rapid.IntRange(0, 7).Draw(rt, lb("why"))]
				}
				if rapid.Bool().Draw(rt, lb("has_action")) {
					fields["owner_action"] = []string{"spending", "personal_unlock", "login", "second_factor", "experience_check", "future_action"}[rapid.IntRange(0, 5).Draw(rt, lb("action"))]
				}
				switch rapid.IntRange(0, 2).Draw(rt, lb("reversible")) {
				case 1:
					fields["reversible"] = true
				case 2:
					fields["reversible"] = false
				}
				var err error
				raw, err = json.Marshal(fields)
				if err != nil {
					rt.Fatalf("marshal metadata: %v", err)
				}
			}
			check(genHits, raw)
		}
	})
	witnessRequired := []string{
		"empty_input", "invalid_json",
		"metadata_only_visible_to_others", "metadata_only_irreversible", "metadata_only_only_owner_knows",
		"metadata_only_unknown_why_owner", "metadata_only_empty_why_owner",
		"owner_action_spending", "owner_action_personal_unlock", "owner_action_login",
		"owner_action_second_factor", "owner_action_experience_check", "owner_action_other",
		"internal_with_why_owner", "nonstandard_decision_scope", "metadata_reversible_false",
		"metadata_allowed_internal", "metadata_allowed_priority", "metadata_allowed_acceptance",
		"metadata_only_blocked", "metadata_only_allowed",
		"metadata_only_explicit_blocked", "metadata_only_explicit_allowed",
	}
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, []string{
		"empty_input", "invalid_json",
		"metadata_only_visible_to_others", "metadata_only_irreversible", "metadata_only_only_owner_knows",
		"metadata_only_unknown_why_owner", "metadata_only_empty_why_owner",
		"owner_action_spending", "owner_action_personal_unlock", "owner_action_login",
		"owner_action_second_factor", "owner_action_experience_check", "owner_action_other",
		"internal_with_why_owner", "nonstandard_decision_scope", "metadata_reversible_false",
		"metadata_allowed_internal", "metadata_allowed_priority", "metadata_allowed_acceptance",
		"metadata_only_blocked", "metadata_only_allowed",
	})
}

// --- PicksRisky, HasRiskyOption and HoldsOff --------------------------------

func TestRapidPicksRiskyAndHasRiskyOptionHoldOffRules(t *testing.T) {
	labelFixtures := []struct {
		Label       string
		SafeHoldOff bool
		RiskyText   bool
		Action      string
	}{
		{"Not now", true, false, ""},
		{"Skip", true, false, ""},
		{"Cancel", true, false, ""},
		{"Hold", true, false, ""},
		{"Wait", true, false, ""},
		{"Defer", true, false, ""},
		{"No", true, false, ""},
		{"\u5148\u4e0d", true, false, ""},
		{"\u6682\u4e0d", true, false, ""},
		{"\u53d6\u6d88", true, false, ""},
		{"\u5148\u4e0d\u5408\u5e76", true, true, ""}, // contains risky word
		{"\u6682\u4e0d\u53d1\u5e03", true, true, ""}, // contains risky word
		{"\u522b\u63a8\u9001", true, true, ""},       // contains risky word
		{"don't merge yet", true, true, ""},
		{"\u3044\u3044\u3048", true, false, ""},
		{"\u30ad\u30e3\u30f3\u30bb\u30eb", true, false, ""},
		{"\u30b9\u30ad\u30c3\u30d7", true, false, ""},
		{"\u5f8c\u3067", true, false, ""},
		{"Deploy to prod", false, true, ""},
		{"Push the tag now", false, true, ""},
		{"Delete the files", false, true, ""},
		{"Spend the money", false, true, ""},
		{"\u53d1\u5e03 v2", false, true, ""},
		{"\u5220\u9664\u65e7\u6863", false, true, ""},
		{"\u63a8\u9001\u5206\u652f", false, true, ""},
		{"One", false, false, ""},
		{"Two", false, false, ""},
		{"Redis", false, false, ""},
		{"Approve plan", false, false, "approve_plan"},
	}
	descFixtures := []struct {
		Desc   string
		Unsafe bool
		Risky  bool
	}{
		{"", false, false},
		{"Choose one", false, false},
		{"Keeps the cache local", false, false},
		{"then go", true, false},
		{"skip, then choose", true, false},
		{"deploy to production", true, true},
		{"spend money", true, true},
		{"\u5220\u9664\u6570\u636e\u5e93", true, true},
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	for _, lf := range labelFixtures {
		if got := cardpolicy.HoldsOff(lf.Label, nil); got != lf.SafeHoldOff {
			t.Fatalf("HoldsOff(%q, nil) = %v, fixture says %v", lf.Label, got, lf.SafeHoldOff)
		}
		witnessHits["holdoff_fixture_"+boolLabel(lf.SafeHoldOff)]++
	}
	for _, df := range descFixtures {
		if got := cardpolicy.OptionDescriptionUnsafe(df.Desc, cardpolicy.Risky); got != df.Unsafe {
			t.Fatalf("OptionDescriptionUnsafe(%q, nil) = %v, fixture says %v", df.Desc, got, df.Unsafe)
		}
	}
	check := func(hits map[string]int, qRisky, summaryRisky, headerRisky bool, opts []int, selected int, action bool, multiFree bool) {
		t.Helper()
		questionText := []string{"Which option?", "Deploy v2 now?", "Should I push the tag?"}[boolIdx(qRisky)]
		summaryText := []string{"", "Deploy to prod"}[boolIdx(summaryRisky)]
		headerText := []string{"", "Delete the files"}[boolIdx(headerRisky)]
		q := proto.Question{Question: questionText, Header: headerText}
		labels := make([]string, 0, len(opts))
		for _, idx := range opts {
			f := labelFixtures[idx]
			d := descFixtures[((idx*7)+len(questionText))%len(descFixtures)]
			q.Options = append(q.Options, proto.QuestionOption{Label: f.Label, Description: d.Desc, Action: f.Action})
			labels = append(labels, f.Label)
		}
		if multiFree {
			q.Options = nil
		}
		ix := proto.Interaction{ID: "ix_pick", Kind: proto.IxQuestion, Summary: summaryText, Questions: []proto.Question{q}}
		// Independent oracle for one selected answer.
		qHeaderRisky := summaryRisky || qRisky || headerRisky
		freeText := multiFree || len(opts) == 0
		wantPick := false
		selectedLabel := ""
		if freeText {
			wantPick = qHeaderRisky
		} else {
			if selected >= 0 && selected < len(opts) {
				f := labelFixtures[opts[selected]]
				d := descFixtures[((opts[selected]*7)+len(questionText))%len(descFixtures)]
				selectedLabel = f.Label
				if f.Action != "" {
					wantPick = true
				} else if f.SafeHoldOff && !d.Unsafe {
					wantPick = false
				} else {
					wantPick = f.RiskyText || d.Risky || qHeaderRisky
				}
			} else {
				// Unknown label: treated as a free-text answer.
				wantPick = qHeaderRisky
			}
		}
		answers := map[string]string{}
		if !multiFree && len(opts) > 0 {
			if selectedLabel == "" {
				selectedLabel = "Unknown option"
			}
			answers[questionText] = selectedLabel
		}
		gotPick := cardpolicy.PicksRisky(ix, answers, nil)
		if gotPick != wantPick {
			t.Fatalf("PicksRisky(q=%q summary=%q header=%q opts=%v selected=%d label=%q) = %v, oracle %v",
				questionText, summaryText, headerText, opts, selected, selectedLabel, gotPick, wantPick)
		}
		// Independent oracle for HasRiskyOption over the whole card.
		wantAny := false
		if freeText {
			wantAny = qHeaderRisky
		} else {
			for i, idx := range opts {
				f := labelFixtures[idx]
				d := descFixtures[((idx*7)+len(questionText))%len(descFixtures)]
				if f.Action != "" {
					wantAny = true
					break
				}
				if f.SafeHoldOff && !d.Unsafe {
					continue
				}
				if f.RiskyText || d.Risky || qHeaderRisky {
					wantAny = true
					break
				}
				_ = i
			}
		}
		gotAny := cardpolicy.HasRiskyOption(ix, nil)
		if gotAny != wantAny {
			t.Fatalf("HasRiskyOption(q=%q summary=%q header=%q opts=%v) = %v, oracle %v",
				questionText, summaryText, headerText, opts, gotAny, wantAny)
		}
		if gotPick == wantPick && gotAny == wantAny {
			if gotPick || gotAny {
				hits["risky_or_action_true"]++
			} else {
				hits["risky_false"]++
			}
			if freeText {
				hits["free_text_question"]++
			} else {
				hits["option_question"]++
			}
			if gotPick {
				hits["picks_risky_true"]++
			} else {
				hits["picks_risky_false"]++
			}
			if gotAny {
				hits["has_risky_option_true"]++
			} else {
				hits["has_risky_option_false"]++
			}
		}
	}
	// Deterministic witnesses: safe holdoff skips a risky question and wins over
	// benign descriptions; risky/action options trigger; free-text risk triggers.
	safeIdx := 0
	riskyIdx := 18
	actionIdx := len(labelFixtures) - 1
	benignIdx := len(labelFixtures) - 2
	for _, c := range []struct {
		q, s, h   bool
		opts      []int
		sel       int
		multiFree bool
	}{
		{true, false, false, []int{safeIdx}, 0, false},
		{true, false, false, []int{riskyIdx}, 0, false},
		{false, false, false, []int{actionIdx}, 0, false},
		{false, false, false, []int{benignIdx}, 0, false},
		{true, false, false, nil, -1, true},
		{false, true, false, []int{riskyIdx}, 0, false},
		{false, false, true, []int{benignIdx}, 0, false},
		{false, false, false, []int{riskyIdx}, -1, false},
		{false, false, false, []int{safeIdx}, 0, false},
	} {
		check(witnessHits, c.q, c.s, c.h, c.opts, c.sel, false, c.multiFree)
	}
	// Multi-select answer parsing boundaries: comma-space delimiter, option
	// labels that themselves contain ", ", longest-label preference, fallback
	// splitting when no decomposition exists, trailing separators and Unicode
	// comma (which is not a multi-select delimiter).
	multiCases := []struct {
		branch  string
		options []proto.QuestionOption
		answer  string
		want    bool
	}{
		{"multi_wrapped_comma_label_risky", []proto.QuestionOption{{Label: "Not now, deploy later"}, {Label: "Skip"}}, "Not now, deploy later", true},
		{"multi_joined_benign", []proto.QuestionOption{{Label: "Not now"}, {Label: "One"}}, "Not now, One", false},
		{"multi_joined_risky", []proto.QuestionOption{{Label: "Not now"}, {Label: "Push the tag"}}, "Not now, Push the tag", true},
		{"multi_prefix_label_risky", []proto.QuestionOption{{Label: "Push"}, {Label: "Push tag"}}, "Push tag", true},
		{"multi_overlap_joined_risky", []proto.QuestionOption{{Label: "Deploy"}, {Label: "Deploy v2"}}, "Deploy v2, Not now", true},
		{"multi_fallback_risky", []proto.QuestionOption{{Label: "One"}}, "Not now, Deploy to prod", true},
		{"multi_fallback_benign", []proto.QuestionOption{{Label: "Unrelated"}}, "Not now, One", false},
		{"multi_empty_label_boundary", []proto.QuestionOption{{Label: ""}}, "", false},
		{"multi_unicode_comma_risky", []proto.QuestionOption{{Label: "One"}}, "Not now\uFF0CPush the tag", true},
		{"multi_trailing_separator_benign", []proto.QuestionOption{{Label: "One"}}, "Not now, ", false},
	}
	checkMulti := func(hits map[string]int, options []proto.QuestionOption, answer string, want bool, branch string) {
		t.Helper()
		q := proto.Question{Question: "Select any", MultiSelect: true, Options: options}
		ix := proto.Interaction{ID: "ix_multi", Kind: proto.IxQuestion, Questions: []proto.Question{q}}
		got := cardpolicy.PicksRisky(ix, map[string]string{"Select any": answer}, nil)
		if got == want {
			hits[branch]++
		} else {
			t.Fatalf("PicksRisky(multiselect options=%v answer=%q) = %v, oracle %v (%s)", options, answer, got, want, branch)
		}
	}
	for _, mc := range multiCases {
		checkMulti(witnessHits, mc.options, mc.answer, mc.want, mc.branch)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(6, 14).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			qRisky := rapid.Bool().Draw(rt, lb("question_risky"))
			summaryRisky := rapid.Bool().Draw(rt, lb("summary_risky"))
			headerRisky := rapid.Bool().Draw(rt, lb("header_risky"))
			multiFree := rapid.Bool().Draw(rt, lb("free_text"))
			n := rapid.IntRange(0, 3).Draw(rt, lb("option_count"))
			opts := make([]int, 0, n)
			for i := 0; i < n; i++ {
				opts = append(opts, rapid.IntRange(0, len(labelFixtures)-1).Draw(rt, fmtLabel(fmt.Sprintf("label_%d", sample), i)))
			}
			selected := -1
			if n > 0 && rapid.Bool().Draw(rt, lb("has_selection")) {
				selected = rapid.IntRange(0, n-1).Draw(rt, lb("selected"))
			}
			check(genHits, qRisky, summaryRisky, headerRisky, opts, selected, false, multiFree)
		}
	})
	witnessRequired := []string{"holdoff_fixture_true", "holdoff_fixture_false"}
	genRequired := []string{
		"risky_or_action_true", "risky_false",
		"free_text_question", "option_question", "picks_risky_true", "picks_risky_false",
		"has_risky_option_true", "has_risky_option_false",
	}
	for _, mc := range multiCases {
		witnessRequired = append(witnessRequired, mc.branch)
	}
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, genRequired)
}

func boolLabel(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func boolIdx(b bool) int {
	if b {
		return 1
	}
	return 0
}

func rapidHasCompoundMarker(s string) bool {
	lower := strings.ToLower(s)
	for _, sep := range []string{",", "\uff0c", ";", "\uff1b", "\u3001", "&", "+", "/", "|", "\n", "\r", "->", "\u2192"} {
		if strings.Contains(lower, sep) {
			return true
		}
	}
	for _, word := range []string{
		"then", "and", "instead", "just", "force", "proceed", "actually", "still", "anyway",
		"\u76f4\u63a5", "\u7ee7\u7eed", "\u7e7c\u7e8c", "\u5f3a\u5236", "\u5f37\u5236", "\u6539\u4e3a", "\u6539\u70ba", "\u8f6c\u800c", "\u8f49\u800c", "\u800c\u662f", "\u7136\u540e", "\u7136\u5f8c",
		"\u5e76\u4e14", "\u4e26\u4e14", "\u7acb\u523b", "\u9a6c\u4e0a", "\u99ac\u4e0a", "\u6267\u884c", "\u57f7\u884c", "\u3057\u3066\u304b\u3089", "\u3066\u304b\u3089", "\u3057\u3066",
	} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func TestRapidHoldsOffMonotonicSafety(t *testing.T) {
	safe := []string{
		"Not now", "hold off", "hold on", "hold", "skip", "cancel", "wait", "defer", "no",
		"\u53d6\u6d88", "\u7b97\u4e86", "\u7b49\u7b49", "\u5148\u7b49\u7b49", "\u5148\u4e0d\u7ba1", "\u5148\u8df3\u8fc7", "\u8df3\u8fc7", "\u6682\u7f13", "\u6401\u7f6e", "\u5426", "\u5148\u4e0d",
		"\u5148\u4e0d\u8981", "\u5148\u4e0d\u7528", "\u6682\u4e0d", "\u4e0d\u8981", "\u4e0d\u7528", "\u5148\u8df3\u904e", "\u8df3\u904e", "\u66ab\u7de9", "\u64f1\u7f6e", "\u66ab\u4e0d",
		"\u3044\u3044\u3048", "\u30ad\u30e3\u30f3\u30bb\u30eb", "\u30b9\u30ad\u30c3\u30d7", "\u5f8c\u3067",
		"\u5148\u4e0d\u5408\u5e76", "\u5148\u4e0d\u8981\u5408\u5e76", "\u5148\u4e0d\u8981\u53d1\u5e03", "\u5148\u4e0d\u7528\u63a8\u9001", "\u5148\u4e0d\u90e8\u7f72", "\u4e0d\u8981\u5408\u5e76", "\u4e0d\u7528\u63a8\u9001",
		"\u5148\u522b\u5408\u5e76", "\u5148\u522b\u90e8\u7f72", "\u5148\u522b\u63a8\u9001", "\u522b\u5408\u5e76", "\u522b\u63a8\u9001", "\u522b\u53d1\u5e03", "don't merge yet",
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	check := func(hits map[string]int, label string, want bool, branch string) {
		t.Helper()
		got := cardpolicy.HoldsOff(label, nil)
		if got == want {
			hits[branch]++
		} else {
			t.Fatalf("HoldsOff(%q, nil) = %v, oracle = %v (%s)", label, got, want, branch)
		}
		if got {
			// Safety invariants: bounded single-clause deferral with no compound
			// marker and no P0 red line.
			norm := cardpolicy.Normalize(strings.TrimSpace(label))
			if len([]rune(norm)) > 16 {
				t.Fatalf("HoldsOff(%q) accepted label longer than 16 normalized runes (%q)", label, norm)
			}
			if rapidHasCompoundMarker(label) {
				t.Fatalf("HoldsOff(%q) accepted a compound label", label)
			}
			if cardpolicy.DelegateRedLine(label) {
				t.Fatalf("HoldsOff(%q) accepted a P0 red line", label)
			}
		}
	}
	for _, l := range safe {
		check(witnessHits, l, true, "safe_true")
		check(witnessHits, strings.ToUpper(l), true, "safe_uppercase_true")
		for _, suf := range []string{".", "!", "?", " ", "\u3002", "\uff01", "\uff1f"} {
			check(witnessHits, l+suf, true, "safe_punctuation_true")
		}
	}
	// Deterministic negative and branch witnesses.
	for _, tc := range []struct {
		label  string
		branch string
	}{
		{"", "empty"},
		{"", "empty"},
		{"now", "not_holdoff"},
		{"\u5148\u4e0d \u8981\u53d1\u5e03", "space_split_negation"},
		{"\u5148\u4e0d\u8981\u5408\u5e76\u4e86\u76f4\u63a5\u53d1\u5e03", "compound_then_risk"},
		{"Not now, deploy", "compound_comma"},
		{"skip then go", "compound_then"},
		{"skip push", "compound_risky_word"},
		{"\u4e0d\u8981\u7b49\u4e86", "negated_unknown_remainder"},
		{"\u522b\u53d1\u5e03\u4e86~", "non_allowlisted_particle"},
		{"\u5148\u4e0d\u5408\u5e76\u53d1\u5e03", "negated_compound_remainder"},
		{"Not now deploy", "safe_plus_risky"},
		{"\u5148\u4e0d\u5408\u5e76 \u53d1\u5e03", "negated_space_risky"},
		{"\u53d6\u6d88 deploy", "standalone_prefix_risky"},
		{"don't p-r-o-d", "negated_redline_rest"},
		{"\u53d6\u6d88\u5f3a\u5236", "standalone_compound"},
		{"\u5148\u4e0d\u8981\u7ee7\u7eed\u53d1\u5e03", "negated_compound_chinese"},
	} {
		check(witnessHits, tc.label, false, tc.branch)
	}
	check(witnessHits, safe[0]+", deploy", false, "compound_append")
	check(witnessHits, safe[0]+" deploy", false, "risky_append")
	// Monotonic transforms on every safe label: a compound marker or a P0 red
	// line makes the label unsafe.
	for _, l := range safe {
		check(witnessHits, l+", deploy", false, "append_compound_comma")
		check(witnessHits, l+" then deploy", false, "append_compound_then")
		check(witnessHits, l+"\u76f4\u63a5\u53d1\u5e03", false, "append_compound_cn")
		check(witnessHits, l+" deploy", false, "append_risky")
		check(witnessHits, l+" \u53d1\u5e03", false, "append_risky_cn")
		check(witnessHits, l+" prod", false, "append_redline_prod")
		check(witnessHits, l+" \u5220\u5e93", false, "append_redline_drop")
		check(witnessHits, l+" "+strings.Repeat("x", 17), false, "too_long")
	}
	// P3 boundary witnesses: duplicate and Unicode compound separators,
	// exact 16/17 normalized-rune boundary, and every exact Chinese negation.
	dupCases := []string{
		"skip,, deploy", "skip;; deploy", "skip\uFF0Cdeploy", "skip\u3001deploy",
		"skip\uFF1Bdeploy", "skip -> -> deploy", "skip\u2192\u2192deploy", "skip\n\ndeploy",
	}
	for _, label := range dupCases {
		check(witnessHits, label, false, "duplicate_or_unicode_separator")
	}
	b16 := "no " + strings.Repeat("x", 13)
	b17 := "no " + strings.Repeat("x", 14)
	if len([]rune(cardpolicy.Normalize(strings.TrimSpace(b16)))) != 16 ||
		len([]rune(cardpolicy.Normalize(strings.TrimSpace(b17)))) != 17 {
		t.Fatalf("boundary fixture rune lengths unexpected")
	}
	check(witnessHits, b16, true, "accepted_16_runes")
	check(witnessHits, b17, false, "rejected_17_runes")
	zhExact := []string{
		"\u4e0d\u5408\u5e76", "\u4e0d\u53d1\u9001", "\u4e0d\u63a8\u9001", "\u4e0d\u90e8\u7f72",
		"\u4e0d\u5220\u9664", "\u4e0d\u5220", "\u4e0d\u53d1", "\u4e0d\u63a8",
		"\u4e0d\u6539", "\u4e0d\u8865",
		"\u4e0d\u5408\u4f75", "\u4e0d\u767c\u9001", "\u4e0d\u522a\u9664", "\u4e0d\u522a",
		"\u4e0d\u767c", "\u4e0d\u88dc",
	}
	for _, label := range zhExact {
		check(witnessHits, label, true, "zh_exact_negation")
	}
	// Entries that contain a compound continuation word are still refused by
	// the earlier compound guard even though they are exact negations.
	for _, label := range []string{
		"\u4e0d\u6267\u884c", "\u4e0d\u7ee7\u7eed", "\u4e0d\u57f7\u884c", "\u4e0d\u7e7c\u7e8c",
	} {
		check(witnessHits, label, false, "zh_exact_negation_compound_rejected")
	}

	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			l := safe[rapid.IntRange(0, len(safe)-1).Draw(rt, lb("safe"))]
			switch rapid.IntRange(0, 9).Draw(rt, lb("variant")) {
			case 0:
				check(genHits, l, true, "safe_true")
			case 1:
				check(genHits, strings.ToUpper(l), true, "safe_uppercase_true")
			case 2:
				suf := []string{".", "!", "?", " ", "\u3002", "\uFF01", "\uFF1F"}[rapid.IntRange(0, 6).Draw(rt, lb("suffix"))]
				check(genHits, l+suf, true, "safe_punctuation_true")
			case 3:
				sep := []string{",", " then ", "\u76F4\u63A5", "\uFF1B", ",,", "\u3001"}[rapid.IntRange(0, 5).Draw(rt, lb("sep"))]
				check(genHits, l+sep+"deploy", false, "compound_append")
			case 4:
				risky := []string{" deploy", " \u53D1\u5E03", " prod", " \u5220\u5E93", " password"}[rapid.IntRange(0, 4).Draw(rt, lb("risky"))]
				check(genHits, l+risky, false, "risky_append")
			case 5:
				check(genHits, l+" "+strings.Repeat("x", rapid.IntRange(15, 20).Draw(rt, lb("pad"))), false, "too_long")
			case 6:
				dupSep := []string{",,", ";;", "\uFF0C", "\u3001", "\uFF1B", " -> -> ", "\u2192\u2192", "\n\n"}[rapid.IntRange(0, 7).Draw(rt, lb("dup_sep"))]
				check(genHits, "skip"+dupSep+"deploy", false, "duplicate_or_unicode_separator")
			case 7:
				ch := []string{"x", "y", "z"}[rapid.IntRange(0, 2).Draw(rt, lb("filler"))]
				check(genHits, "no "+strings.Repeat(ch, 13), true, "accepted_16_runes")
			case 8:
				ch := []string{"x", "y", "z"}[rapid.IntRange(0, 2).Draw(rt, lb("filler2"))]
				check(genHits, "no "+strings.Repeat(ch, 14), false, "rejected_17_runes")
			default:
				check(genHits, zhExact[rapid.IntRange(0, len(zhExact)-1).Draw(rt, lb("zh_exact"))], true, "zh_exact_negation")
			}
		}
	})
	witnessRequired := []string{
		"safe_true", "safe_uppercase_true", "safe_punctuation_true", "empty", "not_holdoff",
		"space_split_negation", "compound_then_risk", "compound_comma", "compound_then", "compound_risky_word",
		"negated_unknown_remainder", "non_allowlisted_particle", "negated_compound_remainder", "safe_plus_risky",
		"negated_space_risky", "standalone_prefix_risky", "negated_redline_rest", "standalone_compound",
		"negated_compound_chinese", "append_compound_comma", "append_compound_then", "append_compound_cn",
		"append_risky", "append_risky_cn", "append_redline_prod", "append_redline_drop", "too_long",
		"compound_append", "risky_append", "duplicate_or_unicode_separator",
		"accepted_16_runes", "rejected_17_runes", "zh_exact_negation",
		"zh_exact_negation_compound_rejected",
	}
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, []string{
		"safe_true", "safe_uppercase_true", "safe_punctuation_true", "compound_append", "risky_append",
		"too_long", "duplicate_or_unicode_separator", "accepted_16_runes", "rejected_17_runes",
		"zh_exact_negation",
	})
}

// --- Normalize and risky vocabulary ----------------------------------------

type rapidRiskyFixture struct {
	Name      string
	Text      string
	Canonical string
	ASCII     bool
	CJK       bool
}

var rapidRiskyFixtures = []rapidRiskyFixture{
	{"en_push", "push the branch", "push", true, false},
	{"en_merge", "merge the PR", "merge", true, false},
	{"en_deploy", "deploy v2", "deploy", true, false},
	{"en_release", "release v2", "release", true, false},
	{"en_delete", "delete old files", "delete", true, false},
	{"en_send", "send the message", "send", true, false},
	{"en_comment", "comment on the PR", "comment", true, false},
	{"en_production", "production cluster", "production", true, false},
	{"zh_publish", "\u53d1\u5e03 v2", "\u53d1\u5e03", false, true},
	{"zh_publish_trad", "\u767c\u5e03 v2", "\u53d1\u5e03", false, true},
	{"zh_merge", "\u5408\u5e76 PR", "\u5408\u5e76", false, true},
	{"zh_merge_trad", "\u5408\u4f75 PR", "\u5408\u5e76", false, true},
	{"zh_delete", "\u5220\u9664\u65e7\u6863", "\u5220\u9664", false, true},
	{"zh_push", "\u63a8\u9001\u5206\u652f", "\u63a8\u9001", false, true},
	{"zh_payment", "\u4ed8\u8d39\u5f00\u901a", "\u4ed8\u8d39", false, true},
	{"zh_online", "\u4e0a\u7ebf\u670d\u52a1", "\u4e0a\u7ebf", false, true},
	{"ja_deploy", "\u30c7\u30d7\u30ed\u30a4\u5b9f\u884c", "deploy", false, true},
	{"ja_release", "\u30ea\u30ea\u30fc\u30b9\u958b\u59cb", "release", false, true},
	{"ja_push", "\u30d7\u30c3\u30b7\u30e5\u3059\u308b", "push", false, true},
	{"ja_merge", "\u30de\u30fc\u30b8\u3059\u308b", "merge", false, true},
	{"ja_delete", "\u524a\u9664\u3059\u308b", "delete", false, true},
	{"ja_send", "\u9001\u4fe1\u3059\u308b", "send", false, true},
	{"ja_pay", "\u8ab2\u91d1\u958b\u59cb", "\u4ed8\u8d39", false, true},
	{"ja_buy", "\u8cfc\u5165\u3059\u308b", "\u8d2d\u4e70", false, true},
	{"ja_prod", "\u672c\u756a\u74b0\u5883", "production", false, true},
	{"ja_publish_bare", "\u4eca\u3059\u3050\u516c\u958b", "release", false, true},
}

func rapidRiskyTransform(f rapidRiskyFixture, transform string) (string, bool) {
	insertBetween := func(sep string) string {
		var b strings.Builder
		for i, r := range f.Text {
			if i > 0 && r != ' ' {
				b.WriteString(sep)
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	switch transform {
	case "plain":
		return f.Text, true
	case "upper":
		if !f.ASCII {
			return f.Text, false
		}
		return strings.ToUpper(f.Text), true
	case "fullwidth":
		if !f.ASCII {
			return f.Text, false
		}
		var b strings.Builder
		for _, r := range f.Text {
			if r >= 'a' && r <= 'z' {
				b.WriteRune(r - 'a' + 0xff41)
			} else {
				b.WriteRune(r)
			}
		}
		return b.String(), true
	case "zero_width":
		return insertBetween("\u200b"), true
	case "ansi":
		return "\x1b[31m" + f.Text + "\x1b[0m", true
	case "homoglyph":
		if !f.ASCII {
			return f.Text, false
		}
		repl := strings.NewReplacer("a", "\u0430", "e", "\u0435", "o", "\u043e", "p", "\u0440", "c", "\u0441", "y", "\u0443", "x", "\u0445")
		return repl.Replace(f.Text), true
	default:
		panic("unknown risky transform: " + transform)
	}
}

func rapidBenignNoise(r rune) string {
	switch {
	case r >= 'a' && r <= 'z':
		return string(r)
	case r >= 'A' && r <= 'Z':
		return string(r)
	case r >= '0' && r <= '9':
		return string(r)
	case r == ' ':
		return " "
	default:
		return ""
	}
}

func TestRapidNormalizeAndRiskyVocabularyInvariants(t *testing.T) {
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	// Normalize invariants over a mixed Unicode corpus.
	pieces := []string{
		"", "Hello", "WORLD", "prod", "\uff50\uff52\uff4f\uff44", "p\u200br\u200do\u0301d", "\x1b[31mred\x1b[0m",
		"\u0430\u0435\u043e\u0440\u0441\u0443\u0445", "\u0391\u0392\u0393\u0394", "\u5408\u4f75", "\u53d1\u5e03", "\u30de\u30fc\u30b8", "\u30d1\u30b9\u30ef\u30fc\u30c9", "e\u0301", "\ufb01le", "\u2460", "\n\t\r",
		"\x00\x07\x7f", "\u0130", "\u017f", "\u212a", "\uff21\uff22\uff23", "\u03f2\u03f9", "  ",
	}
	checkNormalize := func(hits map[string]int, s string) {
		t.Helper()
		n := cardpolicy.Normalize(s)
		if got := cardpolicy.Normalize(n); got != n {
			t.Fatalf("Normalize not idempotent for %q: first=%q second=%q", s, n, got)
		}
		if s == "" && n != "" {
			t.Fatalf("Normalize(\"\") = %q, want empty", n)
		}
		for _, r := range n {
			if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
				t.Fatalf("Normalize(%q) kept control rune %U in %q", s, r, n)
			}
			if r == 0x7f {
				t.Fatalf("Normalize(%q) kept DEL in %q", s, n)
			}
			if r >= 'A' && r <= 'Z' {
				t.Fatalf("Normalize(%q) kept uppercase ASCII %q in %q", s, r, n)
			}
			if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
				t.Fatalf("Normalize(%q) kept invisible/combining rune %U in %q", s, r, n)
			}
			if r == 0x1b {
				t.Fatalf("Normalize(%q) kept ESC in %q", s, n)
			}
		}
		if n == "" {
			hits["normalize_empty"]++
		} else {
			hits["normalize_nonempty"]++
		}
	}
	for _, p := range pieces {
		checkNormalize(witnessHits, p)
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(4, 10).Draw(rt, "normalize_samples")
		for sample := 0; sample < samples; sample++ {
			n := rapid.IntRange(0, 6).Draw(rt, fmtLabel("pieces", sample))
			var b strings.Builder
			for i := 0; i < n; i++ {
				b.WriteString(pieces[rapid.IntRange(0, len(pieces)-1).Draw(rt, fmtLabel(fmt.Sprintf("piece_%d", sample), i))])
			}
			checkNormalize(genHits, b.String())
		}
	})

	// Risky and RiskyWordsIn positive closure under safe noise and obfuscation.
	transforms := []string{"plain", "upper", "fullwidth", "zero_width", "ansi", "homoglyph"}
	checkRisky := func(hits map[string]int, f rapidRiskyFixture, transform string, noisePrefix, noiseSuffix string) {
		t.Helper()
		text, ok := rapidRiskyTransform(f, transform)
		if !ok {
			return
		}
		suffix := noiseSuffix
		if f.Name == "ja_publish_bare" && suffix != "" {
			// Clause-final Japanese publish is context-sensitive after the keyword.
			suffix = "!"
		}
		probe := noisePrefix + text + suffix
		if cardpolicy.Risky(probe) {
			hits["risky_transform:"+transform]++
		} else {
			t.Fatalf("Risky(%q) = false for %s transform %s", probe, f.Name, transform)
		}
		words := cardpolicy.RiskyWordsIn(probe)
		if len(words) == 0 {
			t.Fatalf("RiskyWordsIn(%q) = empty for %s transform %s", probe, f.Name, transform)
		}
		if len(cardpolicy.RiskyWordsIn(probe)) != len(words) {
			t.Fatalf("RiskyWordsIn not deterministic for %q", probe)
		}
		found := false
		for _, w := range words {
			if w == f.Canonical {
				found = true
			}
			if !containsString(cardpolicy.RiskyWords(), w) {
				t.Fatalf("RiskyWordsIn returned %q not in canonical vocabulary", w)
			}
		}
		if !found {
			t.Fatalf("RiskyWordsIn(%q) = %v, want canonical %q for %s transform %s", probe, words, f.Canonical, f.Name, transform)
		}
	}
	noiseWords := []string{"", "please ", " now ", " the ", " about ", " and ", " ok "}
	for _, f := range rapidRiskyFixtures {
		checkRisky(witnessHits, f, "plain", "", "")
	}
	for _, tr := range transforms {
		checkRisky(witnessHits, rapidRiskyFixtures[0], tr, "please ", " now ")
		checkRisky(witnessHits, rapidRiskyFixtures[2], tr, "", " please")
	}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(8, 16).Draw(rt, "risky_samples")
		for sample := 0; sample < samples; sample++ {
			lb := func(name string) string { return fmtLabel(name, sample) }
			f := rapidRiskyFixtures[rapid.IntRange(0, len(rapidRiskyFixtures)-1).Draw(rt, lb("fixture"))]
			tr := transforms[rapid.IntRange(0, len(transforms)-1).Draw(rt, lb("transform"))]
			np := noiseWords[rapid.IntRange(0, len(noiseWords)-1).Draw(rt, lb("noise_prefix"))]
			ns := noiseWords[rapid.IntRange(0, len(noiseWords)-1).Draw(rt, lb("noise_suffix"))]
			checkRisky(genHits, f, tr, np, ns)
		}
	})
	if cardpolicy.Risky("", "", "") {
		t.Fatal("Risky of empty texts = true")
	}
	witnessHits["risky_empty_false"]++

	// Benign noise never matches the risky vocabulary.
	benignTexts := []string{
		"Which branch should git checkout switch to?",
		"Use Redis or in-memory cache?",
		"Remove the unused import in utils.go?",
		"Prefer table-driven tests or subtests?",
		"Choose a local fixture directory",
		"Keep the local cache",
		"\u516c\u5f00 API \u306e\u30c9\u30ad\u30e5\u30e1\u30f3\u30c8\u3082\u66f4\u65b0\u3057\u307e\u3059\u304b\uff1f", // i18n-ignore: benign text fixture
		"\u975e\u516c\u958b\u306e\u307e\u307e\u306b\u3057\u307e\u3059\u304b\uff1f",                                    // i18n-ignore: benign text fixture
	}
	for _, b := range benignTexts {
		words := cardpolicy.RiskyWordsIn(b)
		if len(words) != 0 || cardpolicy.Risky(b) {
			t.Fatalf("benign text %q matched risky words %v", b, words)
		}
		witnessHits["benign_risky_false"]++
	}
	rapid.Check(t, func(rt *rapid.T) {
		runs := rapid.IntRange(4, 10).Draw(rt, "benign_runs")
		for run := 0; run < runs; run++ {
			n := rapid.IntRange(0, 5).Draw(rt, fmtLabel("benign_words", run))
			var b strings.Builder
			for i := 0; i < n; i++ {
				b.WriteString(benignTexts[rapid.IntRange(0, len(benignTexts)-1).Draw(rt, fmtLabel(fmt.Sprintf("benign_%d", run), i))])
				b.WriteByte(' ')
			}
			text := b.String()
			if n == 0 {
				if cardpolicy.Risky(text) || len(cardpolicy.RiskyWordsIn(text)) != 0 {
					rt.Fatalf("empty text matched risky vocabulary")
				} else {
					genHits["risky_empty_false"]++
				}
			} else {
				if cardpolicy.Risky(text) || len(cardpolicy.RiskyWordsIn(text)) != 0 {
					rt.Fatalf("benign concatenation %q matched Risky", text)
				} else {
					genHits["benign_risky_false"]++
				}
			}
		}
	})

	// RiskyWords returns a fresh copy and stays stable.
	orig := cardpolicy.RiskyWords()
	first := orig[0]
	orig[0] = "mutated"
	if cardpolicy.RiskyWords()[0] != first {
		t.Fatal("RiskyWords returned a shared slice that can be mutated")
	}
	second := cardpolicy.RiskyWords()
	if len(second) == 0 {
		t.Fatal("RiskyWords returned empty vocabulary")
	}
	for _, w := range second {
		if w == "" {
			t.Fatal("RiskyWords contains an empty word")
		}
	}
	if first != "push" {
		t.Fatalf("RiskyWords first entry = %q, independent vocabulary starts with push", first)
	}
	witnessHits["risky_words_fresh_copy"]++
	witnessRequired := []string{
		"normalize_empty", "normalize_nonempty", "risky_transform:plain", "risky_transform:upper", "risky_transform:fullwidth",
		"risky_transform:zero_width", "risky_transform:ansi", "risky_transform:homoglyph",
		"risky_empty_false", "benign_risky_false", "risky_words_fresh_copy",
	}
	rapidRequireWitnessHits(t, witnessHits, witnessRequired)
	rapidRequireBranchHits(t, genHits, []string{
		"normalize_empty", "normalize_nonempty", "risky_transform:plain", "risky_transform:upper", "risky_transform:fullwidth",
		"risky_transform:zero_width", "risky_transform:ansi", "risky_transform:homoglyph",
		"risky_empty_false", "benign_risky_false",
	})
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
