// Package toolcaps is the manager's authoritative, internal declaration of which cross-cutting Assistant flows a
// built-in tool participates in. Names not declared here have the zero capabilities: they do not enter supervision
// rounds, private knowledge paths, manager-owned question persistence or other opt-in policies. It is never populated
// from a client, node or extension and it grants no permission by itself; the existing caller, origin, space, custody
// and approval checks still run.
//
//persona:layer library
package toolcaps

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
)

// QuestionClass is the closed lifecycle family of a manager question card. The zero class is an ordinary permission,
// secret, extension or runtime question, which keeps its existing card policy.
type QuestionClass struct{ class uint8 }

var (
	questionNone     = QuestionClass{}
	questionAsk      = QuestionClass{1}
	questionWork     = QuestionClass{2}
	questionTriage   = QuestionClass{3}
	questionReview   = QuestionClass{4}
	questionToolLoop = QuestionClass{5}
	questionPark     = QuestionClass{6}
)

// QuestionNone is an ordinary card with no manager question lifecycle.
func QuestionNone() QuestionClass { return questionNone }

// QuestionAsk is the owner-question lifecycle: expiry, ask-to-do, release and owner-source rules.
func QuestionAsk() QuestionClass { return questionAsk }

// QuestionWork is a manager card about an Agent's turn.
func QuestionWork() QuestionClass { return questionWork }

// QuestionTriage is persona_triage: work-answer policy plus manager-owned persistence.
func QuestionTriage() QuestionClass { return questionTriage }

// QuestionReview is a session-review card with its own current review state and recovery flow.
func QuestionReview() QuestionClass { return questionReview }

// QuestionToolLoop is a persistent tool-loop question.
func QuestionToolLoop() QuestionClass { return questionToolLoop }

// QuestionPark is a park-watch permission card. Kind=permission and the park binding checks still apply.
func QuestionPark() QuestionClass { return questionPark }

// Work reports whether answers use the Agent work-card delegation and receipt lifecycle.
func (c QuestionClass) Work() bool { return c == questionWork || c == questionTriage }

// Ask reports the owner-question lifecycle.
func (c QuestionClass) Ask() bool { return c == questionAsk }

// Review reports a session-review card.
func (c QuestionClass) Review() bool { return c == questionReview }

// Park reports a park-watch permission lifecycle.
func (c QuestionClass) Park() bool { return c == questionPark }

// ManagerOwned reports whether the class keeps the manager's own question lifecycle without a configured reviewer.
func (c QuestionClass) ManagerOwned() bool {
	return c == questionWork || c == questionTriage || c == questionReview || c == questionToolLoop
}

// RoundAccess says whether a tool may appear in a fresh supervision round.
type RoundAccess struct{ access uint8 }

var (
	roundDenied           = RoundAccess{}
	roundAllow            = RoundAccess{1}
	roundRetryWhenAllowed = RoundAccess{2}
)

// RoundDenied keeps a tool out of every fresh round.
func RoundDenied() RoundAccess { return roundDenied }

// RoundAllow lists a tool in a fresh round.
func RoundAllow() RoundAccess { return roundAllow }

// RoundRetryWhenAllowed preserves task_retry's separate opt-in.
func RoundRetryWhenAllowed() RoundAccess { return roundRetryWhenAllowed }

// Allows reports whether the tool enters a round.
func (a RoundAccess) Allows(allowRetry bool) bool {
	return a == roundAllow || a == roundRetryWhenAllowed && allowRetry
}

// Knowledge is the closed knowledge-context role of a tool. It is not the proto.Tool.Access read/write projection and
// does not replace the extension registry or any authorization check.
type Knowledge struct{ role uint8 }

var (
	knowledgeNone          = Knowledge{}
	knowledgeSearch        = Knowledge{1}
	knowledgePrivateSearch = Knowledge{2}
	knowledgePrivateRead   = Knowledge{3}
	knowledgeWrite         = Knowledge{4}
	knowledgeHistoryRead   = Knowledge{5}
	knowledgeHistoryWrite  = Knowledge{6}
	knowledgeHistoryReview = Knowledge{7}
	knowledgeRemember      = Knowledge{8}
)

// KnowledgeNone means no knowledge-context role.
func KnowledgeNone() Knowledge { return knowledgeNone }

// KnowledgeSearch is the ordinary KB search context role.
func KnowledgeSearch() Knowledge { return knowledgeSearch }

// KnowledgePrivateSearch is a private knowledge search excluded from guest/worker paths.
func KnowledgePrivateSearch() Knowledge { return knowledgePrivateSearch }

// KnowledgePrivateRead is a private knowledge read excluded from guest/worker paths.
func KnowledgePrivateRead() Knowledge { return knowledgePrivateRead }

// KnowledgeWrite applies KB write leasing and space write policy.
func KnowledgeWrite() Knowledge { return knowledgeWrite }

// KnowledgeHistoryRead reads import history without changing it.
func KnowledgeHistoryRead() Knowledge { return knowledgeHistoryRead }

// KnowledgeHistoryWrite changes import history.
func KnowledgeHistoryWrite() Knowledge { return knowledgeHistoryWrite }

// KnowledgeHistoryReview starts or resumes a history review import.
func KnowledgeHistoryReview() Knowledge { return knowledgeHistoryReview }

// KnowledgeRemember writes personal memory.
func KnowledgeRemember() Knowledge { return knowledgeRemember }

// Private reports whether the tool reads the owner's private knowledge.
func (k Knowledge) Private() bool { return k == knowledgePrivateSearch || k == knowledgePrivateRead }

// Writes reports whether the call must acquire the knowledge-base write lease and apply a private space's write policy.
func (k Knowledge) Writes() bool {
	return k == knowledgeWrite || k == knowledgeHistoryWrite || k == knowledgeHistoryReview || k == knowledgeRemember
}

// OwnerTimed selects the existing owner-only expiry domain. Secret cards also retain their independent Secret and
// secret-field checks; this declaration never makes a client-supplied card trusted.
type OwnerTimed struct{ timing uint8 }

var (
	ownerTimedNone          = OwnerTimed{}
	ownerTimedSecretRun     = OwnerTimed{1}
	ownerTimedSecretHandoff = OwnerTimed{2}
)

// OwnerTimedNone is the ordinary card expiry policy.
func OwnerTimedNone() OwnerTimed { return ownerTimedNone }

// OwnerTimedSecretRun selects the secret-run post-view TTL.
func OwnerTimedSecretRun() OwnerTimed { return ownerTimedSecretRun }

// OwnerTimedSecretHandoff selects the secret-handoff post-view TTL.
func OwnerTimedSecretHandoff() OwnerTimed { return ownerTimedSecretHandoff }

// RuleSuggestion is the narrow standing-rule suggestion family a card may enter.
type RuleSuggestion struct{ family uint8 }

var (
	ruleSuggestionNone            = RuleSuggestion{}
	ruleSuggestionOutboundMessage = RuleSuggestion{1}
)

// RuleSuggestionNone excludes a card from rule suggestions.
func RuleSuggestionNone() RuleSuggestion { return ruleSuggestionNone }

// RuleSuggestionOutboundMessage allows the existing outbound-message suggestion flow.
func RuleSuggestionOutboundMessage() RuleSuggestion { return ruleSuggestionOutboundMessage }

// Caps is the optional internal policy metadata attached to a built-in tool name. Its fields are private so only this
// authoritative table constructs it; the zero value enables nothing.
type Caps struct {
	roundAccess          RoundAccess
	backgroundProgress   supervisepure.BackgroundProgress
	silentFinishReceipt  bool
	progressUsesSession  bool
	question             QuestionClass
	knowledge            Knowledge
	nonOwnerSelfEnforced bool
	folder               bool
	ownerTimed           OwnerTimed
	ruleSuggestion       RuleSuggestion
	releaseOnUserSpeech  bool
	guardOperation       string
}

// RoundAccess returns the round declaration.
func (c Caps) RoundAccess() RoundAccess { return c.roundAccess }

// BackgroundProgress returns the progress declaration.
func (c Caps) BackgroundProgress() supervisepure.BackgroundProgress { return c.backgroundProgress }

// SilentFinishReceipt reports whether a silent interaction answer may finish a supervision receipt.
func (c Caps) SilentFinishReceipt() bool { return c.silentFinishReceipt }

// ProgressUsesSession reports whether progress can derive its todo from the target session.
func (c Caps) ProgressUsesSession() bool { return c.progressUsesSession }

// Question returns the question lifecycle class.
func (c Caps) Question() QuestionClass { return c.question }

// Knowledge returns the knowledge-context role.
func (c Caps) Knowledge() Knowledge { return c.knowledge }

// NonOwnerSelfEnforced reports whether the tool itself enforces non-owner limits and may run with an unverified source.
func (c Caps) NonOwnerSelfEnforced() bool { return c.nonOwnerSelfEnforced }

// Folder reports the existing remote knowledge-folder logical-history route.
func (c Caps) Folder() bool { return c.folder }

// OwnerTimed returns the owner-only expiry family.
func (c Caps) OwnerTimed() OwnerTimed { return c.ownerTimed }

// RuleSuggestion returns the standing-rule suggestion family.
func (c Caps) RuleSuggestion() RuleSuggestion { return c.ruleSuggestion }

// ReleaseOnUserSpeech reports whether a new user message releases the waiting card.
func (c Caps) ReleaseOnUserSpeech() bool { return c.releaseOnUserSpeech }

// GuardOperation maps a dispatch entry to the stable guard operation whose denial also applies. It is an operation
// alias, not a new permission or configurable tool name.
func (c Caps) GuardOperation() string { return c.guardOperation }

var builtin = map[string]Caps{
	"ask_user":               {question: questionAsk, releaseOnUserSpeech: true},
	"todo_delete":            {releaseOnUserSpeech: true},
	"persona_triage":         {question: questionTriage},
	"persona_session_review": {question: questionReview},
	"persona_tool_loop":      {question: questionToolLoop},
	"park_watch":             {question: questionPark},
	"message_send":           {ruleSuggestion: ruleSuggestionOutboundMessage},
	"secret_run":             {ownerTimed: ownerTimedSecretRun},
	"secret_handoff":         {ownerTimed: ownerTimedSecretHandoff},
	"agent_send":             {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult(), progressUsesSession: true},
	"agent_read":             {roundAccess: roundAllow},
	"agent_interrupt":        {roundAccess: roundAllow},
	"agent_archive":          {roundAccess: roundAllow},
	"agents_list":            {roundAccess: roundAllow},
	"interaction_answer":     {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult(), silentFinishReceipt: true},
	"ask_escalate":           {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"notify_user":            {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"supervision_finish":     {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundFinishReceipt()},
	"task_review":            {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"task_scope":             {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"task_decided":           {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"task_plan":              {roundAccess: roundAllow, backgroundProgress: supervisepure.BackgroundAnyResult()},
	"task_retry":             {roundAccess: roundRetryWhenAllowed},
	"task_get":               {roundAccess: roundAllow},
	"task_list":              {roundAccess: roundAllow},
	"todo_get":               {roundAccess: roundAllow},
	"todo_list":              {roundAccess: roundAllow},
	"conversation_read":      {roundAccess: roundAllow},
	"schedule_followup":      {roundAccess: roundAllow},
	"list_followups":         {roundAccess: roundAllow},
	"cancel_followup":        {roundAccess: roundAllow},
	"machines_list":          {roundAccess: roundAllow},
	"channel_reply":          {roundAccess: roundAllow},
	"expand_event":           {roundAccess: roundAllow},
	"lark_search":            {roundAccess: roundAllow},
	"larkcli_search":         {roundAccess: roundAllow},
	"kb_search":              {roundAccess: roundAllow, knowledge: knowledgeSearch},
	"kb_get":                 {roundAccess: roundAllow, nonOwnerSelfEnforced: true},
	"kb_update":              {roundAccess: roundAllow, knowledge: knowledgeWrite, nonOwnerSelfEnforced: true},
	"kb_relations":           {knowledge: knowledgeWrite},
	"memory_remember":        {knowledge: knowledgeRemember},
	"direction_get":          {nonOwnerSelfEnforced: true},
	"kb_agent_search":        {knowledge: knowledgePrivateSearch},
	"kb_agent_read":          {knowledge: knowledgePrivateRead},
	"kb_folder_search":       {knowledge: knowledgePrivateSearch, folder: true},
	"kb_folder_read":         {knowledge: knowledgePrivateRead, folder: true},
	"kb_history_status":      {knowledge: knowledgeHistoryRead},
	"kb_history_stop":        {knowledge: knowledgeHistoryWrite},
	"kb_history_plan":        {knowledge: knowledgeHistoryReview},
	"kb_history_resume":      {knowledge: knowledgeHistoryReview},
	"dispatch_start":         {guardOperation: "agent_start"},
}

// ForTool returns the authoritative internal caps for name. Unknown names fail closed.
func ForTool(name string) Caps { return builtin[name] }

// ForQuestion is the card-policy entry point. Only the stable tool identity selects a class; card Kind, ownership and
// other facts remain the caller's responsibility.
func ForQuestion(toolName string) QuestionClass { return ForTool(toolName).question }

// DurableQuestion reports whether a question kind and stable tool identity belong to the manager-owned work, review
// or tool-loop lifecycle. The caller passes the card kind; no interaction or wire type crosses this leaf boundary.
func DurableQuestion(kind, toolName string) bool {
	return kind == "question" && ForQuestion(toolName).ManagerOwned()
}

// FilterRoundTools keeps only the tools a fresh supervision round may list. Order and definitions are unchanged; the
// caller supplies the stable tool name from its own wire type.
func FilterRoundTools[T any](list []T, name func(T) string, allowRetry ...bool) []T {
	retry := len(allowRetry) > 0 && allowRetry[0]
	return slices.DeleteFunc(slices.Clone(list), func(t T) bool {
		return !ForTool(name(t)).roundAccess.Allows(retry)
	})
}

// PrivateKnowledge reports whether name reads the owner's private knowledge.
func PrivateKnowledge(name string) bool { return ForTool(name).knowledge.Private() }

// NeedsKBWrite reports whether a call acquires the knowledge-base write lease and applies the space write policy.
// historyControl is the trusted module's own tool roster: its status tool is read-only, while plan/resume/stop change
// the import. Ordinary KB writes and personal memory writing apply whether or not that module is present.
func NeedsKBWrite(name string, historyControl bool) bool {
	knowledge := ForTool(name).knowledge
	return knowledge == knowledgeWrite || knowledge == knowledgeRemember ||
		historyControl && knowledge.Writes() && knowledge != knowledgeHistoryRead
}

// RoundToolNames lists the declared round tools in stable order. It is for catalog coverage assertions; filtering a
// tool definition uses its capabilities directly.
func RoundToolNames() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(builtin)), func(name string) bool {
		return ForTool(name).roundAccess != roundAllow
	})
}
