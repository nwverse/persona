package toolcaps

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRoundAccessFailsClosedWithoutDeclaration(t *testing.T) {
	const name = "declaration_probe_round"
	tool := proto.Tool{Name: name}
	if got := FilterRoundTools([]proto.Tool{tool}, func(t proto.Tool) string { return t.Name }, true); len(got) != 0 {
		t.Fatal("an undeclared tool entered the supervision round")
	}
	RegisterForTest(t, name, CapsForTest(RoundAllow(), KnowledgeNone(), QuestionNone()))
	if got := FilterRoundTools([]proto.Tool{tool}, func(t proto.Tool) string { return t.Name }); len(got) != 1 {
		t.Fatal("a declared round tool was filtered out")
	}
	UnregisterForTest(name)
	if got := FilterRoundTools([]proto.Tool{tool}, func(t proto.Tool) string { return t.Name }, true); len(got) != 0 {
		t.Fatal("removing the declaration left a hidden name fallback")
	}
}

func TestRetryRoundAccessRequiresBothDeclarationAndPermission(t *testing.T) {
	if RoundRetryWhenAllowed().Allows(false) {
		t.Fatal("retry tool allowed without retry permission")
	}
	if !RoundRetryWhenAllowed().Allows(true) {
		t.Fatal("retry tool filtered with permission")
	}
	if RoundDenied().Allows(true) {
		t.Fatal("denied declaration allowed with retry permission")
	}
	const name = "declaration_probe_retry"
	RegisterForTest(t, name, CapsForTest(RoundRetryWhenAllowed(), KnowledgeNone(), QuestionNone()))
	tool := proto.Tool{Name: name}
	if got := FilterRoundTools([]proto.Tool{tool}, func(t proto.Tool) string { return t.Name }); len(got) != 0 {
		t.Fatal("synthetic retry tool listed without permission")
	}
	if got := FilterRoundTools([]proto.Tool{tool}, func(t proto.Tool) string { return t.Name }, true); len(got) != 1 {
		t.Fatal("synthetic retry tool omitted with permission")
	}
}

func TestPrivateKnowledgeDefaultsDenyAndDeclarationSelectsRole(t *testing.T) {
	const search, read = "declaration_probe_private_search", "declaration_probe_private_read"
	if PrivateKnowledge(search) || PrivateKnowledge(read) {
		t.Fatal("unknown tools are private knowledge without a declaration")
	}
	RegisterForTest(t, search, CapsForTest(RoundDenied(), KnowledgePrivateSearch(), QuestionNone()))
	RegisterForTest(t, read, CapsForTest(RoundDenied(), KnowledgePrivateRead(), QuestionNone()))
	if !PrivateKnowledge(search) || !PrivateKnowledge(read) {
		t.Fatal("declared private knowledge roles were not recognized")
	}
	UnregisterForTest(search)
	if PrivateKnowledge(search) {
		t.Fatal("deleting a private-search declaration left a name fallback")
	}
	if PrivateKnowledge("declaration_probe_ordinary_read") {
		t.Fatal("an ordinary undeclared read tool was mistaken for private knowledge")
	}
}

func TestKnowledgeWriteAndHistoryRoles(t *testing.T) {
	cases := []struct {
		knowledge Knowledge
		writes    bool
	}{
		{KnowledgeNone(), false},
		{KnowledgeSearch(), false},
		{KnowledgePrivateSearch(), false},
		{KnowledgePrivateRead(), false},
		{KnowledgeWrite(), true},
		{KnowledgeHistoryRead(), false},
		{KnowledgeHistoryWrite(), true},
		{KnowledgeHistoryReview(), true},
		{KnowledgeRemember(), true},
	}
	for _, tc := range cases {
		if got := tc.knowledge.Writes(); got != tc.writes {
			t.Errorf("Knowledge.Writes() = %v, want %v", got, tc.writes)
		}
	}
	if ForTool("kb_history_status").Knowledge() != KnowledgeHistoryRead() {
		t.Fatal("history status must stay read-only")
	}
	for _, name := range []string{"kb_history_plan", "kb_history_resume"} {
		if ForTool(name).Knowledge() != KnowledgeHistoryReview() {
			t.Errorf("%s must establish a review turn", name)
		}
	}
}

func TestQuestionClassesAreClosedAndDistinct(t *testing.T) {
	for _, name := range []string{"ask_user", "persona_triage", "persona_session_review", "persona_tool_loop", "park_watch"} {
		if ForQuestion(name) == QuestionNone() {
			t.Errorf("%s lost its question declaration", name)
		}
	}
	for _, name := range []string{"Bash", "secret_handoff", "secret_run", "extension_probe_card", "AskUserQuestion", "request_user_input"} {
		if class := ForQuestion(name); class != QuestionNone() {
			t.Errorf("ordinary permission/secret/runtime card %s entered a question class", name)
		}
	}
	if !QuestionAsk().Ask() || QuestionAsk().Work() || QuestionAsk().ManagerOwned() {
		t.Fatal("ask class has the wrong lifecycle flags")
	}
	if !QuestionTriage().Work() || !QuestionTriage().ManagerOwned() {
		t.Fatal("triage must keep both work-answer and manager-owned persistence facts")
	}
	if !QuestionReview().Review() || !QuestionReview().ManagerOwned() || !QuestionToolLoop().ManagerOwned() {
		t.Fatal("review/tool-loop persistence classification changed")
	}
	if !QuestionPark().Park() || QuestionPark().Ask() {
		t.Fatal("park class must not become an ask")
	}
}

func TestSyntheticQuestionDeclarationDrivesCardPolicy(t *testing.T) {
	const name = "declaration_probe_question"
	if class := ForQuestion(name); class != QuestionNone() {
		t.Fatal("unknown question has a class")
	}
	RegisterForTest(t, name, CapsForTest(RoundDenied(), KnowledgeNone(), QuestionAsk()))
	if !ForQuestion(name).Ask() {
		t.Fatal("synthetic ask declaration ignored")
	}
	UnregisterForTest(name)
	if ForQuestion(name).Ask() {
		t.Fatal("removing the ask declaration restored a hidden name fallback")
	}
}

func TestGuardOperationIsAnAliasNotANewPermission(t *testing.T) {
	if got := ForTool("dispatch_start").GuardOperation(); got != "agent_start" {
		t.Fatalf("dispatch guard operation = %q, want agent_start", got)
	}
	if ForTool("dispatch_read").GuardOperation() != "" {
		t.Fatal("dispatch_read unexpectedly executes the start guard")
	}
	if ForTool("declaration_probe_dispatch").GuardOperation() != "" {
		t.Fatal("unknown tool gained a guard operation")
	}
}

func TestCustodyAndSecretCapabilitiesRemainSeparate(t *testing.T) {
	if ForTool("agent_archive").Question() != QuestionNone() || ForTool("agent_interrupt").Question() != QuestionNone() {
		t.Fatal("custody release tools must not become question classes")
	}
	if ForTool("Bash").OwnerTimed() != OwnerTimedNone() {
		t.Fatal("Bash must not enter the generic owner-timed declaration")
	}
}

func TestBuiltinCrossCutterDeclarationsRemainComplete(t *testing.T) {
	for _, name := range []string{"kb_update", "kb_relations", "memory_remember", "kb_history_stop", "kb_history_plan", "kb_history_resume"} {
		if !ForTool(name).Knowledge().Writes() {
			t.Errorf("%s lost its knowledge write/review declaration", name)
		}
	}
	for _, name := range []string{"kb_get", "kb_update", "direction_get"} {
		if !ForTool(name).NonOwnerSelfEnforced() {
			t.Errorf("%s lost its non-owner self-enforcement declaration", name)
		}
	}
	if ForTool("memory_remember").NonOwnerSelfEnforced() {
		t.Fatal("memory_remember was newly exempted from unverified non-owner source refusal")
	}
	if !ForTool("agent_send").ProgressUsesSession() || ForTool("agent_send").BackgroundProgress() != supervisepure.BackgroundAnyResult() {
		t.Fatal("agent_send lost session-linked background progress")
	}
	if !ForTool("interaction_answer").SilentFinishReceipt() {
		t.Fatal("interaction_answer lost its silent finish receipt declaration")
	}
	if ForTool("supervision_finish").BackgroundProgress() != supervisepure.BackgroundFinishReceipt() {
		t.Fatal("supervision_finish lost its receipt-validated progress declaration")
	}
	if ForTool("secret_run").OwnerTimed() != OwnerTimedSecretRun() || ForTool("secret_handoff").OwnerTimed() != OwnerTimedSecretHandoff() {
		t.Fatal("secret cards lost their existing owner-timed expiry family")
	}
	if ForTool("message_send").RuleSuggestion() != RuleSuggestionOutboundMessage() {
		t.Fatal("message_send lost its outbound-message rule suggestion family")
	}
	if !ForTool("todo_delete").ReleaseOnUserSpeech() || !ForTool("ask_user").ReleaseOnUserSpeech() {
		t.Fatal("user-speech card release declarations changed")
	}
}

func TestSyntheticManagerOwnedQuestionPersistence(t *testing.T) {
	const name = "declaration_probe_durable_question"
	ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: name}
	if DurableQuestion(string(ix.Kind), ix.ToolName) {
		t.Fatal("unknown synthetic question was persisted as manager-owned")
	}
	RegisterForTest(t, name, CapsForTest(RoundDenied(), KnowledgeNone(), QuestionReview()))
	if !DurableQuestion(string(ix.Kind), ix.ToolName) {
		t.Fatal("declared review question was not manager-owned")
	}
	ix.Kind = proto.IxPermission
	if DurableQuestion(string(ix.Kind), ix.ToolName) {
		t.Fatal("a permission kind entered question persistence")
	}
	ix.Kind = proto.IxQuestion
	UnregisterForTest(name)
	if DurableQuestion(string(ix.Kind), ix.ToolName) {
		t.Fatal("removing review declaration left a hidden persistence fallback")
	}
}

func TestNeedsKBWriteFailsClosedWithoutDeclaration(t *testing.T) {
	const name = "declaration_probe_kb_write"
	if NeedsKBWrite(name, false) || NeedsKBWrite(name, true) {
		t.Fatal("unknown tool entered the KB write gate")
	}
	RegisterForTest(t, name, CapsForTest(RoundDenied(), KnowledgeWrite(), QuestionNone()))
	if !NeedsKBWrite(name, false) {
		t.Fatal("declared KB write did not enter the write gate")
	}
	UnregisterForTest(name)
	if NeedsKBWrite(name, false) {
		t.Fatal("removing the write declaration left a hidden name fallback")
	}
	if NeedsKBWrite("kb_history_status", true) {
		t.Fatal("history status must stay outside the write gate")
	}
	for _, name := range []string{"kb_history_plan", "kb_history_resume", "kb_history_stop"} {
		if !NeedsKBWrite(name, true) {
			t.Errorf("%s must enter the history write gate when the module owns it", name)
		}
		if NeedsKBWrite(name, false) {
			t.Errorf("%s must not be treated as a history tool when the module is absent", name)
		}
	}
	if !NeedsKBWrite("memory_remember", false) {
		t.Fatal("memory_remember must acquire the KB write lease independently of historyControl")
	}
}
