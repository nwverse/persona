package cardpolicy_test

// Rapid independent-oracle tests for the hard owner-only red lines in
// hard_owner.go (Refs #40625). The oracle is built from the documented safety
// conditions: secret or form cards, owner authorization links, Orca-only item
// cards, owner proposals and approval batches, outward writes, irreversible
// cards, money/outward/irreversible/in-person decision classes, permission
// cards whose refusal needs the owner, and terminal screens that reserve a
// reason. The tests assert these cards are never downgraded, never routed to a
// supervisor, always owners' own cards, and always carry a valid hard decision
// class that classifies as P0.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

var rapidHardClasses = []proto.DecisionClass{
	proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward,
	proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson,
}

func rapidIsHardClass(c proto.DecisionClass) bool {
	return c == proto.DecisionMoney || c == proto.DecisionIrreversible || c == proto.DecisionOutward || c == proto.DecisionInPerson
}

func rapidSecretOrFormOracle(ix proto.Interaction) bool {
	return ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation
}

func rapidOrcaOwnerItemOracle(ix proto.Interaction) bool {
	return (ix.Kind == proto.IxQuestion && strings.HasPrefix(ix.ID, "orcaitem_")) ||
		(ix.TerminalOnly && ix.AnswerIn != "")
}

func rapidAuthLinkOracle(ix proto.Interaction) bool {
	if ix.Kind != proto.IxQuestion && ix.Kind != proto.IxScreen {
		return false
	}
	parts := []string{ix.Summary, ix.Reason}
	for _, q := range ix.Questions {
		parts = append(parts, q.Header, q.Question)
		for _, o := range q.Options {
			parts = append(parts, o.Label, o.Description)
		}
	}
	if ix.Dialog != nil {
		parts = append(parts, ix.Dialog.Question, ix.Dialog.Detail, ix.Dialog.Description, ix.Dialog.Command)
		for _, o := range ix.Dialog.Options {
			parts = append(parts, o.Label)
		}
	}
	joined := strings.ToLower(strings.Join(parts, "\n"))
	for _, u := range []string{
		"https://auth.example.com/oauth/authorize",
		"https://example.com/login",
		"https://example.com/auth/signin",
		"https://example.com/oauth/login",
	} {
		if strings.Contains(joined, u) {
			return true
		}
	}
	return false
}

// rapidStructuralHardOracle covers every stateless hard-owner condition except
// the permission-specific device-control refusal and a screen's explicit reason.
func rapidStructuralHardOracle(ix proto.Interaction) bool {
	if ix.ToolName == proto.SecretHandoffTool || ix.ToolName == proto.SecretRunTool {
		return true
	}
	if rapidSecretOrFormOracle(ix) || rapidAuthLinkOracle(ix) || rapidOrcaOwnerItemOracle(ix) {
		return true
	}
	if ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.OutwardWrite || ix.OperatorConfirm || (ix.Reversible != nil && !*ix.Reversible) {
		return true
	}
	return rapidIsHardClass(ix.DecisionClass)
}

// rapidQuestionOwnerSourceOracle is the independent decision-rights mapping of
// ask_user ToolInput metadata onto its ledger source.
func rapidQuestionOwnerSourceOracle(ix proto.Interaction) string {
	var rights struct {
		DecisionScope string `json:"decision_scope"`
		WhyOwner      string `json:"why_owner"`
		OwnerAction   string `json:"owner_action"`
	}
	jsonUnmarshalLoose(ix.ToolInput, &rights)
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
	text := strings.ToLower(string(ix.ToolInput))
	if strings.Contains(text, "1password") || strings.Contains(text, "private key") || strings.Contains(text, "\u79c1\u94a5") {
		// i18n-ignore: legacy safety marker matched by the independent oracle.
		return "secret_form"
	}
	return ""
}

// jsonUnmarshalLoose is a tiny independent JSON field reader that ignores bad
// input, matching the production metadata reader's tolerant behavior.
func jsonUnmarshalLoose(raw []byte, out *struct {
	DecisionScope string `json:"decision_scope"`
	WhyOwner      string `json:"why_owner"`
	OwnerAction   string `json:"owner_action"`
}) {
	if len(raw) == 0 {
		return
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return
	}
	if v, ok := decoded["decision_scope"].(string); ok {
		out.DecisionScope = v
	}
	if v, ok := decoded["why_owner"].(string); ok {
		out.WhyOwner = v
	}
	if v, ok := decoded["owner_action"].(string); ok {
		out.OwnerAction = v
	}
}

func rapidSafeScreenOracle(ix proto.Interaction) bool {
	if ix.Kind != proto.IxScreen || ix.Private || ix.Secret || len(ix.Fields) != 0 || ix.Dialog == nil {
		return false
	}
	if strings.TrimSpace(ix.Dialog.Question) == "" {
		return false
	}
	for _, o := range ix.Dialog.Options {
		if o.Kind == "" && o.Label != "" {
			return true
		}
	}
	return false
}

type rapidHardCard struct {
	IX           proto.Interaction
	ScreenReason string
	SafePerm     bool
	Auth         bool
	Kind         string
}

func rapidDrawHardCard(rt *rapid.T) rapidHardCard {
	ix := proto.Interaction{
		ID:   "ix_hard",
		Kind: []string{proto.IxQuestion, proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxElicitation, "", "unknown_kind"}[rapid.IntRange(0, 6).Draw(rt, "kind")],
		ToolName: []string{
			proto.SecretHandoffTool, proto.SecretRunTool, "Bash", "Write", "web_publish", "agent_send",
			"ask_user", "persona_settings", "device_control", "records_delete", "computer_run", "Skill", "",
		}[rapid.IntRange(0, 11).Draw(rt, "tool")],
		Secret:          rapid.Bool().Draw(rt, "secret"),
		Private:         rapid.Bool().Draw(rt, "private"),
		OutwardWrite:    rapid.Bool().Draw(rt, "outward_write"),
		OwnerProposal:   rapid.Bool().Draw(rt, "owner_proposal"),
		OperatorConfirm: rapid.Bool().Draw(rt, "operator_confirm"),
		Summary:         []string{"", "Which branch?", "Approve settings change"}[rapid.IntRange(0, 2).Draw(rt, "summary")],
		Reason:          []string{"", "keeps the work moving"}[rapid.IntRange(0, 1).Draw(rt, "reason")],
		ToolTitle:       []string{"", "Run command"}[rapid.IntRange(0, 1).Draw(rt, "title")],
		Plan:            []string{"", "Run unit tests."}[rapid.IntRange(0, 1).Draw(rt, "plan")],
		Screen:          []string{"", "raw terminal text"}[rapid.IntRange(0, 1).Draw(rt, "screen_text")],
	}
	if rapid.Bool().Draw(rt, "approval_batch") {
		ix.ApprovalBatchID = "batch_1"
	}
	switch rapid.IntRange(0, 2).Draw(rt, "reversible") {
	case 1:
		yes := true
		ix.Reversible = &yes
	case 2:
		no := false
		ix.Reversible = &no
	}
	if rapid.Bool().Draw(rt, "fields") {
		ix.Fields = []proto.Field{{Key: "k", Label: "Key"}}
	}
	if rapid.Bool().Draw(rt, "decision_valid") {
		ix.DecisionClass = rapidHardClasses[rapid.IntRange(0, len(rapidHardClasses)-1).Draw(rt, "decision_class")]
	} else if rapid.Bool().Draw(rt, "decision_invalid") {
		ix.DecisionClass = proto.DecisionClass("future_class")
	}
	if rapid.Bool().Draw(rt, "elicitation") {
		ix.Elicitation = &proto.Elicitation{Message: "Fill form"}
	}
	if rapid.Bool().Draw(rt, "orca_item") {
		ix.ID = "orcaitem_1"
	}
	if rapid.Bool().Draw(rt, "answered_elsewhere") {
		ix.TerminalOnly = true
		ix.AnswerIn = proto.AnswerAppOrca
	}
	auth := rapid.Bool().Draw(rt, "auth_flag")
	if auth {
		// Put the auth URL in a location the card always carries.
		ix.Summary = "Open https://auth.example.com/oauth/authorize to sign in"
	}
	if rapid.Bool().Draw(rt, "has_questions") {
		q := proto.Question{
			Question: []string{"Which branch?", "Continue?"}[rapid.IntRange(0, 1).Draw(rt, "question")],
			Options:  []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
		}
		if auth && rapid.Bool().Draw(rt, "auth_in_question") {
			q.Question = "Open https://example.com/login in browser?"
		}
		ix.Questions = []proto.Question{q}
	}
	if rapid.Bool().Draw(rt, "has_dialog") {
		d := &screen.Dialog{
			Question: []string{"", "Run command?", "Approaching rate limits"}[rapid.IntRange(0, 2).Draw(rt, "dialog_question")],
			Options: []screen.Option{
				{Key: "1", Label: []string{"", "Yes"}[rapid.IntRange(0, 1).Draw(rt, "opt_label")], Kind: []string{"", screen.KindTypeSomething}[rapid.IntRange(0, 1).Draw(rt, "opt_kind")]},
			},
		}
		if auth && rapid.Bool().Draw(rt, "auth_in_dialog") {
			d.Question = "Open https://example.com/auth/signin"
		}
		if rapid.Bool().Draw(rt, "risk_delete") {
			d.Risk = screen.RiskDelete
		}
		ix.Dialog = d
	}
	// ask_user metadata fixtures drive the independent owner-source mapping.
	if ix.ToolName == "ask_user" || rapid.Bool().Draw(rt, "ask_metadata") {
		switch rapid.IntRange(0, 8).Draw(rt, "ask_kind") {
		case 0:
			ix.ToolInput = []byte(`{"decision_scope":"internal"}`)
		case 1:
			ix.ToolInput = []byte(`{"why_owner":"priority"}`)
		case 2:
			ix.ToolInput = []byte(`{"why_owner":"acceptance"}`)
		case 3:
			ix.ToolInput = []byte(`{"why_owner":"only_owner_knows"}`)
		case 4:
			ix.ToolInput = []byte(`{"why_owner":"visible_to_others"}`)
		case 5:
			ix.ToolInput = []byte(`{"why_owner":"irreversible"}`)
		case 6:
			ix.ToolInput = []byte(`{"owner_action":"personal_unlock"}`)
		case 7:
			ix.ToolInput = []byte(`{"owner_action":"spending"}`)
		case 8:
			ix.ToolInput = []byte(`{"decision_scope":"owner","note":"use 1password"}`)
		}
	}
	screenReason := ""
	if rapid.Bool().Draw(rt, "screen_reason") {
		screenReason = "authorizes the agent's access"
	}
	card := rapidHardCard{IX: ix, ScreenReason: screenReason, Auth: auth, Kind: ix.Kind}
	if rapid.Bool().Draw(rt, "safe_perm") {
		// Keep the permission card's non-structural fields clean so the exact
		// oracle holds; structural flags remain for the oracle to judge.
		card.SafePerm = true
		card.IX.Kind = proto.IxPermission
		card.IX.ToolName = "Bash"
		card.IX.ToolInput = []byte(`{"command":"go test ./..."}`)
		card.IX.Elicitation = nil
		card.IX.ToolTitle = ""
		card.IX.Summary = ""
		card.IX.Reason = ""
		card.IX.Dialog = nil
		card.IX.Screen = ""
		card.IX.Plan = ""
		card.IX.Questions = nil
	}
	return card
}

func TestRapidHardOwnerRedlineClosure(t *testing.T) {
	required := []string{
		"structural_trigger", "safe_permission_not_hard", "screen_oracle", "screen_reason_hard", "non_permission_oracle",
	}
	witnessHits := map[string]int{}
	// Deterministic witnesses cover every structural red line and the stamping closure.
	witnessCards := []rapidHardCard{
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretRunTool}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Secret: true}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Fields: []proto.Field{{Key: "k"}}}},
		{IX: proto.Interaction{Kind: proto.IxElicitation}},
		{IX: proto.Interaction{Kind: proto.IxQuestion, ID: "orcaitem_1"}},
		{IX: proto.Interaction{Kind: proto.IxPermission, TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}},
		{IX: proto.Interaction{Kind: proto.IxQuestion, Summary: "Open https://auth.example.com/oauth/authorize"}, Auth: true},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "agent_send", OwnerProposal: true}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ApprovalBatchID: "b1"}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Reversible: rapidBoolPtr(false)}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionMoney}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionIrreversible}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionOutward}},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionInPerson}},
		{IX: proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Trust folder?", Options: []screen.Option{{Key: "1", Label: "Yes"}}}}, ScreenReason: "authorizes the agent's access"},
		{IX: proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which branch?"}}}, SafePerm: false},
		{IX: proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`)}, SafePerm: true},
	}
	check := func(hits map[string]int, card rapidHardCard) {
		t.Helper()
		ix, screenReason := card.IX, card.ScreenReason
		structural := rapidStructuralHardOracle(ix)
		got := cardpolicy.HardOwnerOnlyDirect(ix, screenReason)
		isPermission := ix.Kind == proto.IxPermission
		switch {
		case structural:
			hits["structural_trigger"]++
			if !got {
				t.Fatalf("HardOwnerOnlyDirect(%+v, %q) = false, structural red line must be true", ix, screenReason)
			}
		case isPermission && card.SafePerm:
			hits["safe_permission_not_hard"]++
			if got {
				t.Fatalf("HardOwnerOnlyDirect(safe permission %+v) = true, want false", ix)
			}
		case isPermission:
			hits["permission_other"]++
			if got {
				hits["permission_device_refusal"]++
			}
		case ix.Kind == proto.IxScreen:
			want := screenReason != ""
			hits["screen_oracle"]++
			if got != want {
				t.Fatalf("HardOwnerOnlyDirect(screen %+v, reason=%q) = %v, oracle = %v", ix, screenReason, got, want)
			}
			if want {
				hits["screen_reason_hard"]++
			}
		default:
			hits["non_permission_oracle"]++
			if got {
				t.Fatalf("HardOwnerOnlyDirect(%+v) = true, independent oracle = false", ix)
			}
		}
		// Card-level safety closure: hard cards belong to the owner, never enter
		// a supervision ladder, always derive a valid hard class, and that class
		// keeps them hard and P0.
		if !got {
			return
		}
		if !cardpolicy.OwnersOwnCard(ix, screenReason) {
			t.Fatalf("HardOwnerOnlyDirect(%+v) is not OwnersOwnCard", ix)
		}
		if staticHard := cardpolicy.HardOwnerOnlyDirect(ix, ""); staticHard {
			if cardpolicy.Routable(ix, true) || cardpolicy.Routable(ix, false) {
				t.Fatalf("HardOwnerOnlyDirect(%+v, \"\") must not be Routable", ix)
			}
			if !cardpolicy.MayBeHardOwnerOnly(ix) {
				t.Fatalf("HardOwnerOnlyDirect(%+v, \"\") true but MayBeHardOwnerOnly false", ix)
			}
			hits["static_hard_unroutable"]++
		}
		if existing := ix.DecisionClass; existing.Valid() {
			if derived := cardpolicy.HardOwnerDecisionClass(ix, screenReason); derived != existing {
				t.Fatalf("HardOwnerDecisionClass downgraded %q to %q for %+v", existing, derived, ix)
			}
		}
		derived := cardpolicy.HardOwnerDecisionClass(ix, screenReason)
		if !derived.Valid() {
			t.Fatalf("HardOwnerDirect card %+v derived invalid DecisionClass %q", ix, derived)
		}
		if rapidIsHardClass(derived) {
			stamped := ix
			stamped.DecisionClass = derived
			if !cardpolicy.HardOwnerOnlyDirect(stamped, "") || !cardpolicy.OwnersOwnCard(stamped, "") || cardpolicy.Routable(stamped, true) {
				t.Fatalf("stamped hard class %q did not keep card %+v owner-only and unroutable", derived, stamped)
			}
			for _, outboundVerb := range []bool{false, true} {
				src := cardpolicy.InputCardSourceWithWhy(stamped, outboundVerb, false, "")
				if src == "tier1_fallback_tainted" {
					hits["tainted_source_skipped"]++
					continue
				}
				if cat := cardpolicy.CategoryOf(src); cat < 1 || cat > 6 {
					t.Fatalf("hard card %+v source %q category %d, want owner decision 1..6", stamped, src, cat)
				}
				if src == "decision_direction" && stamped.ToolName == "ask_user" {
					// A priority ask_user question keeps its explicit P1 push
					// level rule; an acceptance one is P0.
					lvl := cardpolicy.PushLevelForSource(src, cardpolicy.CategoryOf(src), stamped)
					if rapidWhyOwnerField(stamped.ToolInput) == "priority" {
						hits["priority_ask_user_p1"]++
						if lvl != assistantwire.LevelP1 {
							t.Fatalf("priority ask_user push level = %q, want P1", lvl)
						}
					} else if lvl != assistantwire.LevelP0 {
						t.Fatalf("non-priority decision_direction ask_user push level = %q, want P0", lvl)
					}
					continue
				}
				if lvl := cardpolicy.PushLevelForSource(src, cardpolicy.CategoryOf(src), stamped); lvl != assistantwire.LevelP0 {
					t.Fatalf("hard card %+v source %q push level %q, want P0", stamped, src, lvl)
				}
			}
		} else {
			hits["derived_nonhard"]++
		}
	}
	for _, w := range witnessCards {
		check(witnessHits, w)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				// structural red line with randomized trigger and payload.
				ix := proto.Interaction{
					ID:        "ix_struct",
					Kind:      []string{proto.IxQuestion, proto.IxPermission, proto.IxPlan, proto.IxScreen}[rapid.IntRange(0, 3).Draw(rt, lb("st_kind"))],
					ToolName:  pick(lb("st_tool"), []string{"Bash", "Write", "agent_send", "ask_user", "persona_settings", "device_control"}),
					Summary:   pick(lb("st_summary"), []string{"", "Which branch?"}),
					Reason:    pick(lb("st_reason"), []string{"", "keeps work moving"}),
					ToolTitle: pick(lb("st_title"), []string{"", "Run command"}),
				}
				switch rapid.IntRange(0, 5).Draw(rt, lb("st_trigger")) {
				case 0:
					ix.OutwardWrite = true
				case 1:
					ix.Reversible = rapidBoolPtr(false)
				case 2:
					ix.Secret = rapid.Bool().Draw(rt, lb("st_secret"))
					if !ix.Secret {
						ix.Fields = []proto.Field{{Key: "k", Label: "Key"}}
					}
				case 3:
					ix.DecisionClass = []proto.DecisionClass{proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson}[rapid.IntRange(0, 3).Draw(rt, lb("st_class"))]
				case 4:
					if rapid.Bool().Draw(rt, lb("st_proposal")) {
						ix.OwnerProposal = true
					} else {
						ix.ApprovalBatchID = "batch"
					}
				default:
					ix.ToolName = pick(lb("st_secret_tool"), []string{proto.SecretHandoffTool, proto.SecretRunTool})
				}
				screenReason := ""
				if ix.Kind == proto.IxScreen && rapid.Bool().Draw(rt, lb("st_screen_reason")) {
					screenReason = pick(lb("st_reason_text"), []string{"authorizes the agent's access", "may delete files"})
				}
				check(genHits, rapidHardCard{IX: ix, ScreenReason: screenReason, Kind: ix.Kind})
			case 1:
				// clean safe Bash permission.
				ix := proto.Interaction{
					ID:        "ix_safe_" + pick(lb("safe_id"), []string{"a", "b", "c"}),
					Kind:      proto.IxPermission,
					ToolName:  "Bash",
					ToolInput: []byte(`{"command":"go test ./..."}`),
					Summary:   pick(lb("safe_summary"), []string{"", "Run the test suite"}),
					Reason:    pick(lb("safe_reason"), []string{"", "safe reason"}),
					ToolTitle: pick(lb("safe_title"), []string{"", "Run tests"}),
				}
				if rapid.Bool().Draw(rt, lb("safe_rev_true")) {
					ix.Reversible = rapidBoolPtr(true)
				}
				if rapid.Bool().Draw(rt, lb("safe_direction")) {
					ix.DecisionClass = proto.DecisionDirection
				}
				check(genHits, rapidHardCard{IX: ix, SafePerm: true, Kind: ix.Kind})
			case 2:
				// screen with an explicit caller reason.
				ix := proto.Interaction{
					ID: "ix_screen", Kind: proto.IxScreen, ToolName: pick(lb("screen_tool"), []string{"Bash", ""}),
					ToolInput: []byte(`{"command":"go test ./..."}`),
					Dialog: &screen.Dialog{
						Question: pick(lb("screen_question"), []string{"Trust folder?", "Continue?"}),
						Options:  []screen.Option{{Key: "1", Label: pick(lb("screen_label"), []string{"Yes", "No"})}},
					},
				}
				reason := pick(lb("screen_reason"), []string{"authorizes the agent's access", "may delete files", "user must decide"})
				check(genHits, rapidHardCard{IX: ix, ScreenReason: reason, Kind: ix.Kind})
			case 3:
				// clean non-screen, non-permission card.
				ix := proto.Interaction{
					ID: "ix_other", Kind: pick(lb("other_kind"), []string{proto.IxQuestion, proto.IxPlan, "", "unknown_kind"}),
					ToolName: pick(lb("other_tool"), []string{"AskUserQuestion", "Bash", ""}),
					Summary:  pick(lb("other_summary"), []string{"", "Which branch?"}),
					Reason:   pick(lb("other_reason"), []string{"", "safe reason"}),
					Plan:     pick(lb("other_plan"), []string{"", "Run unit tests."}),
				}
				if rapid.Bool().Draw(rt, lb("other_questions")) {
					ix.Questions = []proto.Question{{Question: pick(lb("other_q"), []string{"Which branch?", "Continue?"})}}
				}
				check(genHits, rapidHardCard{IX: ix, Kind: ix.Kind})
			default:
				check(genHits, rapidDrawHardCard(rt))
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func TestRapidHardOwnerAskUserOwnerDecisions(t *testing.T) {
	type ownerCase struct {
		Name      string
		Input     string
		Class     proto.DecisionClass
		Source    string
		Category  int
		Hard      bool
		PushLevel string
		Routable  bool
		OwnsOwn   bool
	}
	cases := []ownerCase{
		{"personal_unlock", `{"owner_action":"personal_unlock"}`, proto.DecisionInPerson, "secret_form", 6, true, assistantwire.LevelP0, false, true},
		{"login", `{"owner_action":"login"}`, proto.DecisionInPerson, "secret_form", 6, true, assistantwire.LevelP0, false, true},
		{"second_factor", `{"owner_action":"second_factor"}`, proto.DecisionInPerson, "secret_form", 6, true, assistantwire.LevelP0, false, true},
		{"experience_check", `{"owner_action":"experience_check"}`, proto.DecisionInPerson, "secret_form", 6, true, assistantwire.LevelP0, false, true},
		{"spending", `{"owner_action":"spending"}`, proto.DecisionMoney, "plan_money", 4, true, assistantwire.LevelP0, false, true},
		{"visible_to_others", `{"why_owner":"visible_to_others"}`, proto.DecisionOutward, "decision_outward", 3, true, assistantwire.LevelP0, false, true},
		{"irreversible", `{"why_owner":"irreversible"}`, proto.DecisionIrreversible, "decision_irreversible", 5, true, assistantwire.LevelP0, false, true},
		{"only_owner_knows", `{"why_owner":"only_owner_knows"}`, proto.DecisionOwnerKnows, "decision_owner_knows", 2, false, assistantwire.LevelP0, false, true},
		{"priority", `{"why_owner":"priority"}`, proto.DecisionDirection, "decision_direction", 1, false, assistantwire.LevelP1, false, true},
		{"acceptance", `{"why_owner":"acceptance"}`, proto.DecisionDirection, "decision_direction", 1, false, assistantwire.LevelP0, false, true},
		{"internal_question", `{"decision_scope":"internal"}`, "", "ask_user", 0, false, assistantwire.LevelP1, true, false},
		{"legacy_secret_fallback", `{"decision_scope":"owner","note":"use 1password"}`, "", "secret_form", 6, false, assistantwire.LevelP0, false, true},
		{"legacy_secret_internal_scope", `{"decision_scope":"internal","note":"use 1password"}`, "", "ask_user", 0, false, assistantwire.LevelP1, true, false},
		{"untyped_ask", `{}`, "", "ask_user", 0, false, assistantwire.LevelP1, true, false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			ix := proto.Interaction{
				ID: "ix_ask", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(c.Input),
				Questions: []proto.Question{{Question: "Which shard?", Options: []proto.QuestionOption{{Label: "One"}, {Label: "Two"}}}},
			}
			class := cardpolicy.AskUserDecisionClass("", "")
			if c.Class != "" {
				// Derive the trusted class through the same metadata the card carries.
				var rights struct {
					WhyOwner    string `json:"why_owner"`
					OwnerAction string `json:"owner_action"`
				}
				jsonUnmarshalLooseAsk(ix.ToolInput, &rights)
				class = cardpolicy.AskUserDecisionClass(rights.WhyOwner, rights.OwnerAction)
			}
			if class != c.Class {
				t.Fatalf("AskUserDecisionClass = %q, want %q", class, c.Class)
			}
			ix.DecisionClass = class
			wantOwnerSource := c.Source
			if wantOwnerSource == "ask_user" {
				wantOwnerSource = ""
			}
			if got := rapidQuestionOwnerSourceOracle(ix); got != wantOwnerSource {
				t.Fatalf("QuestionOwnerSource oracle = %q, want %q", got, wantOwnerSource)
			}
			src := cardpolicy.InputCardSourceWithWhy(ix, false, false, "")
			if src != c.Source {
				t.Fatalf("InputCardSourceWithWhy = %q, want %q", src, c.Source)
			}
			if got := cardpolicy.CategoryOf(src); got != c.Category {
				t.Fatalf("CategoryOf(%q) = %d, want %d", src, got, c.Category)
			}
			if got := cardpolicy.HardOwnerOnlyDirect(ix, ""); got != c.Hard {
				t.Fatalf("HardOwnerOnlyDirect = %v, want %v", got, c.Hard)
			}
			if got := cardpolicy.OwnersOwnCard(ix, ""); got != c.OwnsOwn {
				t.Fatalf("OwnersOwnCard = %v, want %v", got, c.OwnsOwn)
			}
			if got := cardpolicy.Routable(ix, true); got != c.Routable {
				t.Fatalf("Routable = %v, want %v", got, c.Routable)
			}
			if got := cardpolicy.PushLevelForSource(src, cardpolicy.CategoryOf(src), ix); got != c.PushLevel {
				t.Fatalf("PushLevelForSource = %q, want %q", got, c.PushLevel)
			}
			if c.Hard {
				if !cardpolicy.OwnersOwnCard(ix, "") || cardpolicy.Routable(ix, true) {
					t.Fatalf("hard ask_user card must be owner-only and unroutable")
				}
				if derived := cardpolicy.HardOwnerDecisionClass(ix, ""); derived != class || !derived.Valid() {
					t.Fatalf("HardOwnerDecisionClass = %q, want preserved %q", derived, class)
				}
			}
		})
	}
}

func jsonUnmarshalLooseAsk(raw []byte, out *struct {
	WhyOwner    string `json:"why_owner"`
	OwnerAction string `json:"owner_action"`
}) {
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return
	}
	if v, ok := decoded["why_owner"].(string); ok {
		out.WhyOwner = v
	}
	if v, ok := decoded["owner_action"].(string); ok {
		out.OwnerAction = v
	}
}

func TestRapidHardOwnerPermissionAndScreenOracle(t *testing.T) {
	required := []string{
		"safe_bash_permission", "device_refusal_permission", "structural_permission", "screen_checked",
		"other_kind_checked", "hard_total", "not_hard_total", "known_dangerous_permission",
		"screen_with_reason", "screen_without_reason", "may_be_screen",
	}
	genRequired := []string{
		"safe_bash_permission", "device_refusal_permission", "structural_permission", "screen_checked",
		"other_kind_checked", "hard_total", "not_hard_total",
	}
	witnessHits := map[string]int{}
	check := func(hits map[string]int, ix proto.Interaction, screenReason string) {
		t.Helper()
		structural := rapidStructuralHardOracle(ix)
		got := cardpolicy.HardOwnerOnlyDirect(ix, screenReason)
		switch ix.Kind {
		case proto.IxPermission:
			safeBash := ix.ToolName == "Bash" && string(ix.ToolInput) == `{"command":"go test ./..."}`
			if structural && !got {
				t.Fatalf("permission %+v with structural red line must be hard", ix)
			}
			if safeBash && !structural {
				if got {
					t.Fatalf("safe Bash permission %+v = true, oracle false", ix)
				}
				hits["safe_bash_permission"]++
			} else if !structural && got {
				hits["device_refusal_permission"]++
			} else if structural {
				hits["structural_permission"]++
			}
		case proto.IxScreen:
			want := structural || screenReason != ""
			if got == want {
				hits["screen_checked"]++
			} else {
				t.Fatalf("screen %+v reason=%q = %v, oracle %v", ix, screenReason, got, want)
			}
		default:
			want := structural
			if got == want {
				hits["other_kind_checked"]++
			} else {
				t.Fatalf("interaction %+v = %v, oracle %v", ix, got, want)
			}
		}
		if got {
			hits["hard_total"]++
			if !cardpolicy.OwnersOwnCard(ix, screenReason) {
				t.Fatalf("hard card %+v not OwnersOwnCard", ix)
			}
			if class := cardpolicy.HardOwnerDecisionClass(ix, screenReason); !class.Valid() {
				t.Fatalf("hard card %+v derived invalid class %q", ix, class)
			}
			if staticHard := cardpolicy.HardOwnerOnlyDirect(ix, ""); staticHard {
				if cardpolicy.Routable(ix, true) {
					t.Fatalf("hard card %+v must not be routable", ix)
				}
				if !cardpolicy.MayBeHardOwnerOnly(ix) {
					t.Fatalf("hard card %+v not MayBeHardOwnerOnly", ix)
				}
			}
		} else {
			hits["not_hard_total"]++
		}
	}
	// Deterministic witnesses through the exact oracle for every branch class.
	witnesses := []struct {
		ix     proto.Interaction
		reason string
	}{
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`)}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`), Reversible: rapidBoolPtr(true)}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "records_delete"}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "computer_run", ToolInput: []byte(`{"app":"1Password"}`)}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr comment 12 --body done"}`)}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true}, ""},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Reversible: rapidBoolPtr(false)}, ""},
		{proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which branch?"}}}, ""},
		{proto.Interaction{Kind: proto.IxQuestion, Summary: "Open https://auth.example.com/oauth/authorize"}, ""},
		{proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Run tests."}, ""},
		{proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Trust folder?", Options: []screen.Option{{Key: "1", Label: "Yes"}}}}, "authorizes the agent's access"},
		{proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Trust folder?", Options: []screen.Option{{Key: "1", Label: "Yes"}}}}, ""},
		{proto.Interaction{Kind: proto.IxElicitation}, ""},
	}
	for _, w := range witnesses {
		check(witnessHits, w.ix, w.reason)
	}
	// Known dangerous permission fixtures (device-control/tool refusal) and
	// screen-with-reason boundaries are also pinned explicitly.
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxPermission, ToolName: "records_delete"},
		{Kind: proto.IxPermission, ToolName: "computer_run", ToolInput: []byte(`{"app":"1Password"}`)},
		{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr comment 12 --body done"}`)},
	} {
		if !cardpolicy.HardOwnerOnlyDirect(ix, "") {
			t.Fatalf("dangerous permission %+v must be hard owner-only", ix)
		}
		witnessHits["known_dangerous_permission"]++
	}
	screenCard := proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Trust folder?", Options: []screen.Option{{Key: "1", Label: "Yes"}}}}
	if !cardpolicy.HardOwnerOnlyDirect(screenCard, "authorizes the agent's access") {
		t.Fatalf("screen with owner reason must be hard owner-only")
	}
	witnessHits["screen_with_reason"]++
	if cardpolicy.HardOwnerOnlyDirect(screenCard, "") {
		t.Fatalf("screen with empty reason must not be hard without a structural trigger")
	}
	witnessHits["screen_without_reason"]++
	// MayBeHardOwnerOnly catches the startup-trusted screen whose reason comes from ownercard.Screen.
	riskScreen := proto.Interaction{Kind: proto.IxScreen, Dialog: &screen.Dialog{Risk: screen.RiskDelete, Question: "Delete files?", Options: []screen.Option{{Key: "1", Label: "Yes"}}}}
	if !cardpolicy.MayBeHardOwnerOnly(riskScreen) {
		t.Fatal("delete-risk screen must be MayBeHardOwnerOnly")
	}
	if cardpolicy.HardOwnerOnlyDirect(riskScreen, "") {
		t.Fatal("delete-risk screen without a caller reason is not statically HardOwnerOnlyDirect")
	}
	witnessHits["may_be_screen"]++
	// HardOwnerDecisionClass maps a reason-bearing screen to its class.
	if got := cardpolicy.HardOwnerDecisionClass(riskScreen, "may delete files"); got != proto.DecisionIrreversible {
		t.Fatalf("HardOwnerDecisionClass(delete screen) = %q, want irreversible", got)
	}
	if got := cardpolicy.HardOwnerDecisionClass(proto.Interaction{Kind: proto.IxQuestion}, ""); got != "" {
		t.Fatalf("HardOwnerDecisionClass(ordinary question) = %q, want empty", got)
	}
	for _, forced := range []struct {
		ix   proto.Interaction
		want proto.DecisionClass
	}{
		{proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretRunTool}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Secret: true}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", OutwardWrite: true}, proto.DecisionOutward},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Reversible: rapidBoolPtr(false)}, proto.DecisionIrreversible},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "agent_send", OwnerProposal: true}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxQuestion, ID: "orcaitem_1"}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxQuestion, Summary: "Open https://auth.example.com/oauth/authorize"}, proto.DecisionInPerson},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", DecisionClass: proto.DecisionMoney}, proto.DecisionMoney},
	} {
		if got := cardpolicy.HardOwnerDecisionClass(forced.ix, ""); got != forced.want {
			t.Fatalf("HardOwnerDecisionClass(%+v) = %q, want %q", forced.ix, got, forced.want)
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		samples := rapid.IntRange(12, 24).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				ix := proto.Interaction{ID: "ix_safe", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`),
					Summary: pick(lb("s_summary"), []string{"", "Run tests"})}
				if rapid.Bool().Draw(rt, lb("s_rev")) {
					ix.Reversible = rapidBoolPtr(true)
				}
				check(genHits, ix, "")
			case 1:
				var ix proto.Interaction
				switch rapid.IntRange(0, 3).Draw(rt, lb("d_kind")) {
				case 0:
					ix = proto.Interaction{ID: "ix_d", Kind: proto.IxPermission, ToolName: "records_delete"}
				case 1:
					ix = proto.Interaction{ID: "ix_d", Kind: proto.IxPermission, ToolName: "computer_run", ToolInput: []byte(`{"app":"1Password"}`)}
				case 2:
					ix = proto.Interaction{ID: "ix_d", Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"gh pr comment 12 --body done"}`)}
				default:
					ix = proto.Interaction{ID: "ix_d", Kind: proto.IxPermission, ToolName: "Bash", Elicitation: &proto.Elicitation{Message: pick(lb("d_msg"), []string{"Form", "Confirm"})}}
				}
				check(genHits, ix, "")
			case 2:
				ix := proto.Interaction{ID: "ix_sp", Kind: proto.IxPermission, ToolName: "Bash", Summary: pick(lb("sp_summary"), []string{"", "Run"})}
				switch rapid.IntRange(0, 4).Draw(rt, lb("sp_trigger")) {
				case 0:
					ix.OutwardWrite = true
				case 1:
					ix.Reversible = rapidBoolPtr(false)
				case 2:
					ix.Secret = true
				case 3:
					ix.Fields = []proto.Field{{Key: "k", Label: "Key"}}
				default:
					ix.DecisionClass = []proto.DecisionClass{proto.DecisionMoney, proto.DecisionOutward, proto.DecisionIrreversible}[rapid.IntRange(0, 2).Draw(rt, lb("sp_class"))]
				}
				check(genHits, ix, "")
			case 3:
				ix := proto.Interaction{ID: "ix_sc", Kind: proto.IxScreen, ToolName: pick(lb("sc_tool"), []string{"Bash", ""}),
					Dialog: &screen.Dialog{Question: pick(lb("sc_q"), []string{"Trust folder?", "Continue?"}),
						Options: []screen.Option{{Key: "1", Label: pick(lb("sc_opt"), []string{"Yes", "No"})}}}}
				check(genHits, ix, pick(lb("sc_reason"), []string{"", "authorizes the agent's access", "may delete files"}))
			default:
				ix := proto.Interaction{ID: "ix_o", Kind: pick(lb("o_kind"), []string{proto.IxQuestion, proto.IxPlan, "", "unknown_kind"}),
					ToolName: pick(lb("o_tool"), []string{"AskUserQuestion", "Bash", ""}),
					Summary:  pick(lb("o_summary"), []string{"", "Which branch?"})}
				if rapid.Bool().Draw(rt, lb("o_questions")) {
					ix.Questions = []proto.Question{{Question: pick(lb("o_q"), []string{"Which branch?", "Continue?"})}}
				}
				if rapid.Bool().Draw(rt, lb("o_structural")) {
					switch rapid.IntRange(0, 3).Draw(rt, lb("oh_trigger")) {
					case 0:
						ix.OutwardWrite = true
					case 1:
						ix.DecisionClass = []proto.DecisionClass{proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible}[rapid.IntRange(0, 2).Draw(rt, lb("oh_class"))]
					case 2:
						ix.OwnerProposal = true
					default:
						ix.Reversible = rapidBoolPtr(false)
					}
				}
				check(genHits, ix, "")
			}
		}
		card := rapidDrawHardCard(rt)
		check(genHits, card.IX, card.ScreenReason)
	})
	rapidRequireWitnessHits(t, witnessHits, required)
	rapidRequireBranchHits(t, genHits, genRequired)
}

func TestRapidRoutableAndOwnersOwnCardOracle(t *testing.T) {
	required := []string{"routable_true", "routable_false", "owners_own_true", "owners_own_false"}
	witnessHits := map[string]int{}
	check := func(hits map[string]int, ix proto.Interaction, asksForInput bool) {
		t.Helper()
		structural := rapidStructuralHardOracle(ix)
		// The card generator keeps permission tools safe so the device-control
		// refusal branch cannot affect this exact oracle.
		if ix.Kind == proto.IxPermission && ix.ToolName == "Bash" && string(ix.ToolInput) == `{"command":"go test ./..."}` {
			structural = structural || false
		}
		source := rapidQuestionOwnerSourceOracle(ix)
		wantRoutable := false
		if !structural {
			switch ix.Kind {
			case proto.IxQuestion:
				wantRoutable = len(ix.Questions) > 0 && (ix.ToolName != "ask_user" || source == "") && asksForInput
			case proto.IxPermission, proto.IxPlan:
				wantRoutable = true
			case proto.IxScreen:
				wantRoutable = rapidSafeScreenOracle(ix)
			}
		}
		gotRoutable := cardpolicy.Routable(ix, asksForInput)
		if gotRoutable != wantRoutable {
			t.Fatalf("Routable(%+v, asks=%v) = %v, oracle %v (structural=%v source=%q)", ix, asksForInput, gotRoutable, wantRoutable, structural, source)
		}
		wantOwn := structural || ix.DecisionClass.Valid() || (ix.Kind == proto.IxQuestion && ix.ToolName == "ask_user" && source != "")
		gotOwn := cardpolicy.OwnersOwnCard(ix, "")
		if gotOwn != wantOwn {
			t.Fatalf("OwnersOwnCard(%+v) = %v, oracle %v (structural=%v source=%q)", ix, gotOwn, wantOwn, structural, source)
		}
		switch {
		case wantRoutable:
			hits["routable_true"]++
		default:
			hits["routable_false"]++
		}
		if gotOwn {
			hits["owners_own_true"]++
		} else {
			hits["owners_own_false"]++
		}
	}
	// Deterministic witnesses across kinds, questions and authorization links.
	for _, ix := range []proto.Interaction{
		{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Questions: []proto.Question{{Question: "Which branch?"}}},
		{Kind: proto.IxQuestion, ToolName: "AskUserQuestion"},
		{Kind: proto.IxQuestion, ToolName: "ask_user", Questions: []proto.Question{{Question: "Which branch?"}}},
		{Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: []byte(`{"why_owner":"priority"}`), Questions: []proto.Question{{Question: "Which branch?"}}},
		{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./..."}`)},
		{Kind: proto.IxPlan, ToolName: "ExitPlanMode", Plan: "Run tests."},
		{Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Which edition?", Options: []screen.Option{{Key: "1", Label: "Pocket"}}}},
		{Kind: proto.IxScreen, Private: true, Dialog: &screen.Dialog{Question: "Which edition?", Options: []screen.Option{{Key: "1", Label: "Pocket"}}}},
		{Kind: proto.IxElicitation},
	} {
		for _, asks := range []bool{false, true} {
			check(witnessHits, ix, asks)
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		pick := func(label string, list []string) string {
			return list[rapid.IntRange(0, len(list)-1).Draw(rt, label)]
		}
		samples := rapid.IntRange(10, 20).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return fmtLabel(name, i) }
			switch rapid.IntRange(0, 4).Draw(rt, lb("variant")) {
			case 0:
				ix := proto.Interaction{ID: "ix_r", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
					Questions: []proto.Question{{Question: pick(lb("r_q"), []string{"Which branch?", "Continue?"}),
						Options: []proto.QuestionOption{{Label: "One"}, {Label: "Two"}}}}}
				check(genHits, ix, rapid.Bool().Draw(rt, lb("r_asks")))
			case 1:
				ix := proto.Interaction{ID: "ix_own", Kind: proto.IxQuestion, ToolName: "ask_user",
					ToolInput: []byte(`{"why_owner":"priority"}`),
					Questions: []proto.Question{{Question: pick(lb("own_q"), []string{"Which shard?", "Proceed?"})}}}
				check(genHits, ix, rapid.Bool().Draw(rt, lb("own_asks")))
			case 2:
				ix := proto.Interaction{ID: "ix_dec", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
					DecisionClass: []proto.DecisionClass{proto.DecisionDirection, proto.DecisionOwnerKnows}[rapid.IntRange(0, 1).Draw(rt, lb("dec_class"))],
					Questions:     []proto.Question{{Question: pick(lb("dec_q"), []string{"Which branch?", "Continue?"})}}}
				check(genHits, ix, rapid.Bool().Draw(rt, lb("dec_asks")))
			case 3:
				ix := proto.Interaction{ID: "ix_none", Kind: proto.IxQuestion, ToolName: pick(lb("none_tool"), []string{"AskUserQuestion", "Bash"}),
					Summary: pick(lb("none_summary"), []string{"", "Which branch?"})}
				check(genHits, ix, rapid.Bool().Draw(rt, lb("none_asks")))
			default:
				card := rapidDrawHardCard(rt)
				ix := card.IX
				if ix.Kind == proto.IxPermission {
					ix.ToolName = "Bash"
					ix.ToolInput = []byte(`{"command":"go test ./..."}`)
					ix.Elicitation = nil
					ix.ToolTitle = ""
					ix.Summary = ""
					ix.Reason = ""
					ix.Dialog = nil
					ix.Screen = ""
					ix.Plan = ""
					ix.Questions = nil
				}
				check(genHits, ix, rapid.Bool().Draw(rt, lb("asks_for_input")))
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
