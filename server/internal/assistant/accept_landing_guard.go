package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Acceptance landing guards (#issue pending): deterministic, model-free checks
// that a task accepted by a supervisor actually landed what its goal promised,
// and that weak (local-only / draft / proposal) deliveries carry a structured
// follow-up. Each guard is independently switchable in assistant Settings.

// goalLandingPattern matches a goal/completion request that asks for a merge,
// PR, release or deployment. It matches source data (the owner's goal text in
// any language), not UI copy, hence the i18n-ignore annotations.
var goalLandingPattern = lazyre.New(`(?i)(?:pull[[:space:]]*request|\bPR\b|merge(?:d|ing|able)?(?:[[:space:]]+(?:it[[:space:]]+|this[[:space:]]+|the[[:space:]]+)?(?:pr|pull[[:space:]]*request|upstream|main|master|branch))?|merged?[[:space:]]+(?:into|to)[[:space:]]+|submit[[:space:]]+(?:a[[:space:]]+)?(?:pr|pull[[:space:]]*request)|合入|可合入|合并(?:到|至|进|入)?(?:上游|主干|主分支|主线|main|master|upstream|分支)?|提交[[:space:]]*(?:个|一个)?[[:space:]]*PR|提[[:space:]]*PR|プルリクエスト|プルリク|\bdeploy(?:ed|ment|ing)?\b|roll[[:space:]]?out|release[[:space:]]+(?:it|this)?|\bship(?:ped|ping)?\b|go[[:space:]]live|上线|发布|部署|上线发布|リリース|デプロイ|公開)`) // i18n-ignore: goal text supplied by the owner

// goalLocalOnlyPattern matches an explicit clause that the goal itself is only
// local work (no push / PR). A negation inside the goal cancels the demand.
var goalLocalOnlyPattern = lazyre.New(`(?i)(?:local[[:space:]]+(?:commit|branch|only)|commit(?:ted)?[[:space:]]+locally|do[[:space:]]+not[[:space:]]+(?:push|open|create|submit)[^;；\n.,，。!?！？]*(?:pr|pull[[:space:]]*request|push)|no[[:space:]]+(?:push|pr|pull[[:space:]]*request)[^;；\n.,，。!?！？]*|only[[:space:]]+local|只(?:要|需|做|本地)?[[:space:]]*(?:本地)?[[:space:]]*commit|仅[[:space:]]*(?:本地|local)[^;；\n]*|不[[:space:]]*(?:push|推送|建|开|提)[^;；\n]*(?:PR|pr|pull|请求|合并|上游)?|ローカル[[:space:]]*コミット[[:space:]]*のみ|push[[:space:]]*しない)`) // i18n-ignore: goal text supplied by the owner

// localDeliveryPattern matches evidence that the delivery stopped at a local
// commit/branch. Strong signal: it directly names local-only work.
var localDeliveryPattern = lazyre.New(`(?i)(?:local[[:space:]]+(?:commit|branch|commits|branches)|committed?[[:space:]]+locally|local[[:space:]]+git|git[[:space:]]+commit(?:ted)?|commit(?:ted)?[[:space:]]+(?:on|to)[[:space:]]+(?:a[[:space:]]+)?local[[:space:]]+branch|未[[:space:]]*推送|没有[[:space:]]*推送|仅[[:space:]]*本地(?:提交|commit|分支)?|本地(?:提交|commit|分支|已提交)|只[[:space:]]*本地(?:commit|提交)|ローカル(?:コミット|ブランチ|にコミット))`) // i18n-ignore: agent delivery evidence

// draftProposalPattern matches a deliverable that is a draft, proposal or report.
var draftProposalPattern = lazyre.New(`(?i)(?:\bproposal\b|\breport\b|\bdraft\b|design[[:space:]]+doc(?:ument)?|方案|建议书?|提案|报告|草稿|設計書|提案書|レポート|下書き)`) // i18n-ignore: agent delivery evidence

// researchGoalPattern exempts pure research/report goals from G2's weak-delivery
// follow-up requirement: the report is the deliverable.
var researchGoalPattern = lazyre.New(`(?i)(?:research|investigation|survey|analysis|explore|look[[:space:]]+into|调研|调查|研究|分析|勘察|探索|調査|研究|分析)`) // i18n-ignore: goal text supplied by the owner

// codeWorkPattern marks a code/repository task so proposal/report wording alone
// does not force a follow-up on a pure research task.
var codeWorkPattern = lazyre.New(`(?i)(?:\bcode\b|\bfix(?:ed|ing)?\b|\bbug\b|\bfeature\b|\bimplement(?:ed|ation)?\b|\brefactor\b|\btest(?:s|ing)?\b|\bPR\b|pull[[:space:]]*request|repository|repo|branch|commit|代码|修复|修復|缺陷|功能|实现|重构|测试|仓库|分支|提交|コード|修正|実装|リファクタ)`) // i18n-ignore: task evidence

// goalLandingDemand reports whether the goal/mode requires external landing and
// returns the matched phrase for the error message.
func goalLandingDemand(goal string, mode assistantwire.CompletionMode) (bool, string) {
	if mode == assistantwire.CompletionModeLanded || mode == assistantwire.CompletionModeVerified {
		return true, string(mode)
	}
	m := goalLandingPattern.FindString(goal)
	if m == "" {
		return false, ""
	}
	// A local-only clause inside the goal itself cancels the demand when the
	// matched landing phrase and the negation sit in the same statement.
	for _, statement := range splitEvidenceStatements(goal) {
		if strings.Contains(strings.ToLower(statement), strings.ToLower(strings.TrimSpace(m))) &&
			goalLocalOnlyPattern.MatchString(statement) {
			return false, ""
		}
	}
	return true, strings.TrimSpace(m)
}

// splitEvidenceStatements splits prose on sentence/clause boundaries, mirroring
// acceptanceEvidenceHasGap so negation applies to its own clause only.
func splitEvidenceStatements(text string) []string {
	var out []string
	for _, s := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(";；\n.,，。!?！？", r) // i18n-ignore: statement separators
	}) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// reviewHasLandingEvidence reports whether the review already cites an external
// landing artifact (PR/review URL or pr/deploy criterion artifact). Merge/live
// state is still enforced by the delivery gate; this is existence only.
func reviewHasLandingEvidence(t Todo, link string, links []visualLink, checks []ReviewCheck) bool {
	if strings.TrimSpace(t.PRURL) != "" {
		return true
	}
	for _, u := range []string{link} {
		if u != "" && (ciPRURL.MatchString(u) || otherReviewLink(u)) {
			return true
		}
	}
	for _, l := range links {
		u := strings.TrimSpace(l.URL)
		if u != "" && (ciPRURL.MatchString(u) || otherReviewLink(u)) {
			return true
		}
	}
	for _, c := range checks {
		for _, art := range c.Artifacts {
			switch art.Kind {
			case assistantwire.CriterionArtifactKindPr, assistantwire.CriterionArtifactKindDeploy:
				if strings.TrimSpace(art.URL) != "" || art.Build != "" {
					return true
				}
			}
		}
	}
	return false
}

// localOnlyDeliverySignal returns the matched local-only phrase when the review
// note/reason or the attributed closeout report shows work that never left the
// local machine.
func localOnlyDeliverySignal(note, reason, report string) string {
	for _, text := range []string{note, reason, report} {
		if m := localDeliveryPattern.FindString(text); m != "" {
			return strings.TrimSpace(m)
		}
	}
	return ""
}

// closeoutWeakArtifact reads the structured work report's Artifact fields and
// reports a local-only or draft/doc artifact with no merged/deployed claim.
func closeoutWeakArtifact(report string) (weak bool, phrase string) {
	if report == "" {
		return false, ""
	}
	c, artifacts, ok := closeout.Parse(report)
	if !ok {
		return false, ""
	}
	if c.Merged == closeoutYes || c.Deployed == closeoutYes {
		return false, ""
	}
	for _, art := range artifacts {
		switch art.Kind {
		case proto.WorkArtifactCommit, proto.WorkArtifactDoc, WorkArtifactKindBranch:
			return true, clip(string(art.Kind)+" "+art.Ref, 80)
		}
	}
	return false, ""
}

// WorkArtifactKindBranch is accepted by closeout parsing even though it is not a
// typed proto.WorkArtifactKind constant.
const WorkArtifactKindBranch = proto.WorkArtifactKind("branch")

const closeoutYes = "yes"

// unlandedProposalSignal detects draft/proposal/report wording in the delivery
// text, gated by code-work context so pure research deliverables are exempt.
func unlandedProposalSignal(goal, note, reason, report string, codeContext bool) (bool, string) {
	text := strings.Join([]string{note, reason, report}, "\n")
	m := draftProposalPattern.FindString(text)
	if m == "" {
		return false, ""
	}
	// A research/report goal is allowed to finish on the report itself.
	if researchGoalPattern.MatchString(goal) && !codeWorkPattern.MatchString(goal) {
		return false, ""
	}
	if !codeContext && !codeWorkPattern.MatchString(goal+"\n"+text) {
		return false, ""
	}
	return true, strings.TrimSpace(m)
}

func (s *Service) acceptGoalLandingCheckOn(ctx context.Context) bool {
	v := s.settings(ctx).AcceptGoalLandingCheck
	return v != nil && *v
}

func (s *Service) acceptUnlandedFollowupOn(ctx context.Context) bool {
	v := s.settings(ctx).AcceptUnlandedFollowupRequired
	return v != nil && *v
}

func (s *Service) handoffStructureRequiredOn(ctx context.Context) bool {
	v := s.settings(ctx).HandoffRequiresStructure
	return v != nil && *v
}

// crossConversationHandoffPattern detects a closeout delegation sentence: the
// remaining work (PR/Issue/CI/merge/release/收尾) is handed to the main or
// another conversation. It matches source prose in any language, hence the
// i18n-ignore. Ordinary mentions of another chat without a handoff verb or
// closeout action do not match.
var crossConversationHandoffPattern = lazyre.New(`(?i)(?:(?:由|交给|交由|转给|转由|委托|让|请)[^。！？!?\n]{0,24}(?:主对话|主会话|主线对话|另一个?对话|别的?对话|其他?对话|其它?对话|另一个?会话|别的?会话|main[[:space:]]*(?:conversation|chat))[^。！？!?\n]{0,48}(?:收口|收尾|续做|跟进|处理|负责|完成|接住|接手|推进|pr|pull[[:space:]]*request|issue|ci|合并|合入|上线|发布|部署)|(?:pr|pull[[:space:]]*request|issue|ci|合并|合入|上线|发布|部署|收口|收尾)[^。！？!?\n]{0,24}(?:由|交给|交由|归|转给)[^。！？!?\n]{0,24}(?:主对话|主会话|另一个?对话|别的?对话|其他?对话|main[[:space:]]*(?:conversation|chat))|hand(?:ed|ing)?[[:space:]]+(?:it|this|the|off|over)[^.！？!?\n]{0,60}(?:main[[:space:]]*(?:conversation|chat)|another[[:space:]]+(?:conversation|chat)|other[[:space:]]+(?:conversation|chat))[^.！？!?\n]{0,60}(?:finish|close|merge|pr|ci|release|deploy|follow[[:space:]]?up)|(?:pr|pull[[:space:]]*request|issue|ci|merge|release|deploy|close[[:space:]]?out)[^.！？!?\n]{0,40}(?:handled|handed|hand[[:space:]]+off|left[[:space:]]+to|owned[[:space:]]+by|taken[[:space:]]+over[[:space:]]+by)[^.！？!?\n]{0,40}(?:main[[:space:]]*(?:conversation|chat)|another[[:space:]]+(?:conversation|chat))|(?:handled|done|closed|finished)[^.！？!?\n]{0,30}by[[:space:]]+(?:the[[:space:]]+)?(?:main[[:space:]]*(?:conversation|chat)|another[[:space:]]+(?:conversation|chat))|(?:メイン会話|別の会話|他の会話)[^。！？!?\n]{0,40}(?:引き継|対応|処理|完了|マージ|PR|CI|リリース|デプロイ|締め))`) // i18n-ignore: handoff prose supplied by agents

// crossConversationHandoffText reports the matched delegation phrase.
func crossConversationHandoffText(text string) string {
	m := crossConversationHandoffPattern.FindString(text)
	return strings.TrimSpace(m)
}

// turnHasStructuredHandoff reports whether the attributed turn performed a
// verified structural handoff action: a successful agent_transfer, a
// todo_update with transfer_supervision, or an agent_send with a handoff
// object. Folded tool calls are inspected at their inner call.
func turnHasStructuredHandoff(items []proto.Item) bool {
	succeeded := map[string]bool{}
	for _, it := range items {
		name, input := it.ToolName, it.ToolInput
		if inner, args, ok := compat.FoldInnerCall(name, input); ok {
			name, input = inner, args
		}
		if i := strings.LastIndex(name, "__"); i >= 0 {
			name = name[i+2:]
		}
		switch name {
		case "agent_transfer":
			if it.Kind == proto.KindToolUse && it.ToolUseID != "" {
				succeeded[it.ToolUseID] = true
			}
		case "todo_update":
			var a struct {
				TransferSupervision bool `json:"transfer_supervision"`
			}
			if json.Unmarshal(input, &a) == nil && a.TransferSupervision && it.ToolUseID != "" {
				succeeded[it.ToolUseID] = true
			}
		case "agent_send":
			var a struct {
				Handoff json.RawMessage `json:"handoff"`
			}
			if json.Unmarshal(input, &a) == nil && len(a.Handoff) > 0 && string(a.Handoff) != "null" && it.ToolUseID != "" {
				succeeded[it.ToolUseID] = true
			}
		}
		if it.Kind == proto.KindToolResult && !it.IsError && succeeded[it.ToolUseID] {
			return true
		}
	}
	return false
}

// acceptedGoalLandingError is G1. It refuses a bare accepted when the goal or
// completion mode demands landing and no external landing evidence or linked
// follow-up is present.
func (s *Service) acceptedGoalLandingError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck) error {
	if !s.acceptGoalLandingCheckOn(ctx) {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	demand, phrase := goalLandingDemand(brief.Goal, brief.CompletionModeNow)
	if !demand {
		return nil
	}
	if reviewHasLandingEvidence(t, a.Link, a.Links, checks) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		// The write-boundary guard validates that the follow-up exists, is open
		// and linked; a named deferral is the "create a landing child" remedy.
		return nil
	}
	return fmt.Errorf("accepted refused: goal landing not evidenced — the brief goal requires landing (%q) but the delivery has no pull request, merge or deploy evidence (only a local branch/commit or report). A local commit does not meet this goal. Either create a landing child to-do under this task and pass its id as follow_up_todo_id with deferred_scope, use verdict=rework to push the branch and open/finish the PR, or use verdict=needs_user to ask the owner whether the landing goal is dropped or changed. Nothing was written", clip(phrase, 120))
}

// attributedFinalReport reads the current attributed agent's final answer and
// returns its work report text when a closeout form is present. It mirrors the
// attribution rules in acceptedGapError so the landing guards judge the same
// authoritative turn.
func (s *Service) attributedFinalReport(ctx context.Context, t Todo) string {
	report, _ := s.attributedTurnReportAndItems(ctx, t)
	return report
}

// attributedTurnReportAndItems returns the attributed final closeout report and
// the turn items (used to verify structural handoff tool calls).
func (s *Service) attributedTurnReportAndItems(ctx context.Context, t Todo) (string, []proto.Item) {
	for _, agent := range t.Agents {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, _, attributed := s.attributedTaskTurn(readCtx, t, agent)
		var answer string
		if attributed {
			_, preview := turnread.Exchange(items)
			answer = s.taskAnswer(readCtx, agent.MachineID, agent.SessionID, items, preview)
		}
		cancel()
		if !attributed {
			continue
		}
		if report := deliveryCloseout(acceptanceReportLabels.Replace(answer)); report != "" {
			return report, items
		}
		return "", items
	}
	return "", nil
}

// acceptedStructuredHandoffError is G3. When the review prose or the attributed
// final report delegates the remaining closeout to the main/another
// conversation, bare accepted is refused unless the handoff is structural: a
// linked follow-up, a successful agent_transfer / todo_update transfer, or an
// agent_send handoff in the same turn.
func (s *Service) acceptedStructuredHandoffError(ctx context.Context, t Todo, a taskReviewArgs) error {
	if !s.handoffStructureRequiredOn(ctx) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		return nil
	}
	report, items := s.attributedTurnReportAndItems(ctx, t)
	text := a.Note + "\n" + a.Reason + "\n" + report
	phrase := crossConversationHandoffText(text)
	if phrase == "" {
		return nil
	}
	if turnHasStructuredHandoff(items) {
		return nil
	}
	return fmt.Errorf("accepted refused: cross-conversation handoff is only a chat statement (%q). Closeout responsibility must be handed over structurally: create a linked landing child to-do (todo_create with part_of=%s or todo_split) and pass it as follow_up_todo_id with deferred_scope, call agent_transfer or todo_update with transfer_supervision=true to move supervision to the receiving conversation, or use agent_send with a handoff object. A sentence such as \"the main conversation handles PR/CI\" does not create a to-do and the work can be dropped. Nothing was written", clip(phrase, 160), t.ID)
}

// acceptedUnlandedFollowupError is G2. It refuses acceptance of a weak local /
// draft / proposal delivery unless a linked follow-up covers the remaining work.
func (s *Service) acceptedUnlandedFollowupError(ctx context.Context, t Todo, a taskReviewArgs, checks []ReviewCheck, report string) error {
	if !s.acceptUnlandedFollowupOn(ctx) {
		return nil
	}
	if reviewHasLandingEvidence(t, a.Link, a.Links, checks) {
		return nil
	}
	if a.FollowUpTodoID != "" && a.DeferredScope != "" {
		return nil
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	codeContext := s.taskHasCodeContext(ctx, t, brief)
	noteReason := a.Note + "\n" + a.Reason
	if sig := localOnlyDeliverySignal(a.Note, a.Reason, report); sig != "" {
		return unlandedFollowupRefusal(t.ID, "local-only delivery ("+sig+")")
	}
	if weak, art := closeoutWeakArtifact(report); weak {
		return unlandedFollowupRefusal(t.ID, "weak closeout artifact ("+art+")")
	}
	if ok, phrase := unlandedProposalSignal(brief.Goal, noteReason, a.Reason, report, codeContext); ok {
		return unlandedFollowupRefusal(t.ID, "draft/proposal/report deliverable ("+phrase+")")
	}
	return nil
}

func unlandedFollowupRefusal(taskID, why string) error {
	return fmt.Errorf("accepted refused: unlanded delivery needs a follow-up — %s on task %s has no PR, merge or deploy evidence and no linked follow_up_todo_id. Create a landing child to-do (todo_create with part_of=%s or todo_split), then retry task_review with follow_up_todo_id and deferred_scope, use verdict=rework to finish pushing and opening the PR, or use verdict=needs_user to ask the owner. Nothing was written", why, taskID, taskID)
}

// taskHasCodeContext decides whether a task is code work for G2's proposal
// branch: repository/PR bindings, a code-like brief goal, or code-ish criteria.
func (s *Service) taskHasCodeContext(ctx context.Context, t Todo, brief TaskBrief) bool {
	if codeWorkPattern.MatchString(brief.Goal) {
		return true
	}
	if t.Supervision != nil {
		for _, c := range t.Supervision.Criteria {
			if codeWorkPattern.MatchString(c.Criterion) {
				return true
			}
		}
	}
	if strings.TrimSpace(t.PRURL) != "" || len(t.PRs) > 0 {
		return true
	}
	if repoPRs, _, _, _, err := s.todoLinkedDeliveryRefs(ctx, t.ID, t.PRURL); err == nil && len(repoPRs) > 0 {
		return true
	}
	return false
}
