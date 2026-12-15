package cardpolicy

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	standingRequest            = lazyre.New(`(?i)^(?:(?:should|may|can) i |please |是否|可以|请)?(merge|push|deploy-test|deploy-production|send|delete|spend|合并|推送|部署测试|部署生产|发送|删除|花钱)(?:\s+(?:(?:the|this) )?(?:pr|branch|changes|message|files|money))?(?:\s+(https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*))?\s*(?:now|现在)?[?.？。!！]?$`) // i18n-ignore: matched requests
	standingConfirmationLabel  = lazyre.New(`(?i)^(yes|no|continue|not now|cancel|approve|proceed|是|否|继续|暂不|取消|批准|はい|いいえ|続行|キャンセル)(?: \(recommended\))?$`)                                                                                                                                                                                                   // i18n-ignore: matched option labels
	standingConfirmationHeader = lazyre.New(`(?i)^(confirm|confirmation|approval|merge|push|确认|审批|合并|推送|確認|承認)$`)                                                                                                                                                                                                                                            // i18n-ignore: matched question headers
	standingKnownActions       = []string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend", "read", "verify", "edit"}
	standingSensitiveWords     = []struct {
		action  string
		pattern *lazyre.Regexp
	}{
		{"deploy-production", lazyre.New(`(?i)\bproduction\b|\bprod\b|\brelease\b|testflight|app store|生产|线上|上线|发版`)},                                                                                                // i18n-ignore: card action data
		{"send", lazyre.New(`(?i)\bsend\b|\breply\b|\bcomment\b|发送|发消息|发邮件|对外|回复|评论`)},                                                                                                                               // i18n-ignore: card action data
		{"delete", lazyre.New(`(?i)\bdelete\b|\bremove\b|\bdrop\b|force[-\s]+push(?:ing)?|rewrit(?:e|ing)[-\s]+(?:remote[-\s]+)?history|reset\s+--hard|--force(?:-with-lease)?|强推|强制推送|改写历史|重写历史|覆盖远端|删除|删掉|清空|削除`)}, // i18n-ignore: card action data
		{"spend", lazyre.New(`(?i)\bspend\b|\bpurchase\b|\bbuy\b|\bpay\b|购买|花钱|付费|续费|充值|購入|支払`)},                                                                                                                     // i18n-ignore: card action data
	}
	standingDeployWords    = lazyre.New(`(?i)\bdeploy(?:ment)?\b|部署|发布|デプロイ`)                                                                                                                                                                                                                                        // i18n-ignore: card action data
	standingTestDeployment = lazyre.New(`(?i)\bdeploy-test\b|\bdeploy(?:ment)?\s+[^.;,\n]{0,80}?\bto\s+(?:test(?:ing)?|staging|ppe|boe)\b|\bdeploy(?:ment)?(?:[- ]to)?\s+(?:to\s+)?(?:the\s+)?(?:test(?:ing)?(?:[- ]environment)?|staging|ppe|boe)\b|部署(?:到|至)?(?:测试|预发)|发布(?:到|至)(?:测试|预发)|テスト(?:環境)?(?:に|へ)?デプロイ`) // i18n-ignore: environment data
	standingNegativeAnswer = lazyre.New(`(?i)^(?:no\b|not\b|never\b|don't\b|do not\b|wait\b|hold\b|cancel\b|defer\b|skip\b|stop\b|先不|暂不|不要|不用|别|先别|不|否|取消|等待|いいえ|キャンセル)`)                                                                                                                                            // i18n-ignore: negative options
)

// StandingTaskPaths collects all target paths required for revocation checking on one task.
// Missing required paths are represented as "" so MatchRevokedScopes fails closed on machines with revocations.
func StandingTaskPaths(isContainer, isScratchOrSpace bool, cwd, runDir, targetDir string, repoPaths, extra []string) []string {
	var paths []string
	switch {
	case isContainer:
		if cwd != "" {
			paths = append(paths, cwd)
		}
		if runDir != "" {
			paths = append(paths, runDir)
		}
		if len(repoPaths) == 0 {
			paths = append(paths, "")
		} else {
			paths = append(paths, repoPaths...)
		}
	case isScratchOrSpace:
		if runDir != "" {
			paths = append(paths, runDir)
		} else if cwd != "" {
			paths = append(paths, cwd)
		} else {
			paths = append(paths, "")
		}
		if targetDir != "" {
			paths = append(paths, targetDir)
		}
	default:
		paths = append(paths, cwd)
		if runDir != "" && runDir != cwd {
			paths = append(paths, runDir)
		}
		paths = append(paths, repoPaths...)
	}
	for _, p := range extra {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// StandingCardText returns the JSON representation of the user-facing fields of ix for standing-action assessment.
func StandingCardText(ix proto.Interaction) string {
	data := struct {
		Questions []proto.Question `json:"questions,omitempty"`
		Plan      string           `json:"plan,omitempty"`
		Summary   string           `json:"summary,omitempty"`
		Reason    string           `json:"reason,omitempty"`
	}{ix.Questions, ix.Plan, ix.Summary, ix.Reason}
	raw, _ := json.Marshal(data)
	return string(raw)
}

// StandingKnownAction reports whether action is a recognized standing-authorization action kind.
func StandingKnownAction(action string) bool {
	return slices.Contains(standingKnownActions, action)
}

// StandingNegativeAnswer reports whether answer holds off, declines, or cancels the action.
func StandingNegativeAnswer(answer string) bool {
	return standingNegativeAnswer.MatchString(strings.TrimSpace(answer))
}

// StandingSensitiveActions detects conservative sensitive action categories mentioned in text.
func StandingSensitiveActions(text string) []string {
	var actions []string
	for _, rule := range standingSensitiveWords {
		if rule.pattern.MatchString(text) {
			actions = append(actions, rule.action)
		}
	}
	if standingDeployWords.MatchString(standingTestDeployment.ReplaceAllString(text, "")) && !slices.Contains(actions, "deploy-production") {
		actions = append(actions, "deploy-production")
	}
	return actions
}

// StandingActionsAllowed reports whether grantActions (with grantReversible) cover assessedActions plus sensitive words in ix.
func StandingActionsAllowed(grantActions []string, grantReversible bool, assessedActions []string, ix proto.Interaction) bool {
	if !StandingCardCandidate(ix) || len(assessedActions) == 0 {
		return false
	}
	actions := append(slices.Clone(assessedActions), StandingSensitiveActions(StandingCardText(ix))...)
	covered := false
	for _, action := range actions {
		if !slices.Contains(standingKnownActions, action) {
			return false
		}
		if slices.Contains([]string{"read", "verify", "edit"}, action) {
			continue
		}
		covered = true
		if !slices.Contains(grantActions, action) {
			return false
		}
		if slices.Contains([]string{"deploy-production", "send", "delete", "spend"}, action) && !grantReversible {
			return false
		}
	}
	return covered
}

// StandingRequestSubmatch returns the standingRequest regex match groups for question.
func StandingRequestSubmatch(question string) []string {
	return standingRequest.FindStringSubmatch(question)
}

// StandingCardCandidate reports whether ix is a plain question or plan eligible for standing-authorization evaluation.
func StandingCardCandidate(ix proto.Interaction) bool {
	if ix.Kind != proto.IxQuestion && ix.Kind != proto.IxPlan {
		return false
	}
	if ix.Kind == proto.IxQuestion && (len(ix.Questions) == 0 || ix.ToolName == "ask_user" || proto.HasDuplicateQuestionText(ix.Questions)) {
		return false
	}
	if ix.Kind == proto.IxPlan && strings.TrimSpace(ix.Plan) == "" {
		return false
	}
	if ix.Secret || len(ix.Fields) > 0 || ix.Elicitation != nil {
		return false
	}
	if len(ix.ToolInput) > 0 {
		var input struct {
			Questions []struct {
				Question        string                 `json:"question"`
				Header          string                 `json:"header"`
				MultiSelect     *bool                  `json:"multiSelect"`
				MultiSelectWire *bool                  `json:"multi_select"`
				Options         []proto.QuestionOption `json:"options"`
			} `json:"questions"`
			Plan string `json:"plan"`
		}
		decoder := json.NewDecoder(bytes.NewReader(ix.ToolInput))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			return false
		}
		if ix.Kind == proto.IxPlan && input.Plan != ix.Plan {
			return false
		}
		if ix.Kind == proto.IxQuestion {
			questions := make([]proto.Question, 0, len(input.Questions))
			for _, q := range input.Questions {
				multiple := false
				if q.MultiSelect != nil {
					multiple = *q.MultiSelect
				}
				if q.MultiSelectWire != nil {
					if q.MultiSelect != nil && *q.MultiSelect != *q.MultiSelectWire {
						return false
					}
					multiple = *q.MultiSelectWire
				}
				questions = append(questions, proto.Question{Question: q.Question, Header: q.Header, MultiSelect: multiple, Options: q.Options})
			}
			a, _ := json.Marshal(questions)
			b, _ := json.Marshal(ix.Questions)
			if !bytes.Equal(a, b) {
				return false
			}
		}
	}
	return true
}

// StandingInteractionAction matches deterministic plain confirmation cards without a model call.
func StandingInteractionAction(ix proto.Interaction) (action, target, question string, ok bool) {
	if !StandingCardCandidate(ix) {
		return
	}
	switch ix.Kind {
	case proto.IxQuestion:
		if len(ix.Questions) != 1 || ix.Questions[0].MultiSelect || ix.ToolName == "ask_user" {
			return
		}
		q := ix.Questions[0]
		if q.Header != "" && !standingConfirmationHeader.MatchString(q.Header) {
			return
		}
		for _, option := range q.Options {
			if option.Description != "" || option.Action != "" || !standingConfirmationLabel.MatchString(strings.TrimSpace(option.Label)) {
				return
			}
		}
		question = q.Question
	case proto.IxPlan:
		question = ix.Plan
	default:
		return
	}
	if ix.Summary != "" && strings.TrimSpace(ix.Summary) != strings.TrimSpace(question) || ix.Reason != "" {
		return
	}
	match := standingRequest.FindStringSubmatch(strings.TrimSpace(question))
	if len(match) == 0 {
		return
	}
	action = strings.ToLower(match[1])
	target = match[2]
	switch action {
	case "合并": // i18n-ignore: matched action
		action = "merge"
	case "推送": // i18n-ignore: matched action
		action = "push"
	case "部署测试": // i18n-ignore: matched action
		action = "deploy-test"
	case "部署生产": // i18n-ignore: matched action
		action = "deploy-production"
	case "发送": // i18n-ignore: matched action
		action = "send"
	case "删除": // i18n-ignore: matched action
		action = "delete"
	case "花钱": // i18n-ignore: matched action
		action = "spend"
	}
	return action, target, question, true
}
