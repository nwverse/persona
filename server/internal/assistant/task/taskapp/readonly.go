package taskapp

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// IsReadonlyTask recognizes persisted read-only work and both launch permission spellings.
func IsReadonlyTask(readonly bool, permission, capability string) bool {
	return readonly || strings.TrimSpace(permission) == "plan" || strings.TrimSpace(capability) == "readonly"
}

// ReadonlyPermission preserves an explicitly requested plan sandbox in Instructions only mode.
func ReadonlyPermission(promptOnly bool, callerMode *string) string {
	if promptOnly && (callerMode == nil || *callerMode != "plan") {
		return "default"
	}
	return "plan"
}

// CheckReadonlyReuse requires a named writable mode and a continuation reason before asking the owner to widen scope.
func CheckReadonlyReuse(id, continuesWhy string, askedMode *string, capability string) (bool, error) {
	why := strings.TrimSpace(continuesWhy)
	explicit := why != "" && why != "continuation" && (askedMode != nil && strings.TrimSpace(*askedMode) != "" || strings.TrimSpace(capability) != "")
	if !explicit {
		return false, i18n.Err("assistant-tasks.readonly_reuse", i18n.Args{"todo": id})
	}
	return true, nil
}

var (
	// i18n-ignore: owner decision phrases matched in their recorded language.
	readonlyWritableWords = regexp.MustCompile(`(?i)(writable|write[- ]access|write[- ]enabled|allow edits|edits? allowed|implementation (agent|mode|work)|start (implementing|coding|fixing)|fix (it|this|directly)|go ahead and (fix|implement|write)|直接(做|改|修|修复|实施|写|开发|上线)|换(成|为)?可写|可写(agent|模式|权限|继续|执行|实施)|同意[^。！？\n]{0,16}(写|改|修|实施|上线)|書き込み(可能|許可|モード)|実装して|修正して|進めて)`)
	// i18n-ignore: explicit refusals in owner decision text.
	readonlyKeepWords = regexp.MustCompile(`(?i)(do not (write|edit|change|implement)|don't (write|edit|change|implement)|keep (it |this )?read[- ]only|read[- ]only only|stay read[- ]only|not yet|先别(写|改|修|实施|上线)|不要(写|改|修|实施|上线)|不用(写|改|修|实施|上线)|只(做|进行)?(调查|排查|分析|只读)|保持只读|暂不(写|改|修|实施|上线)|書き込まないで|読み取り専用のまま|実装しないで)`)
	// i18n-ignore: a question about widening this task's scope may turn a bare yes into approval.
	readonlyScopeQuestionWords = regexp.MustCompile(`(?i)(read[- ]only|writable|write[- ]access|permission|implementation|fix|implement|edit|readonly|只读|可写|写入|修改|修复|实施|上线|読み取り専用|書き込み|実装|修正)`)
	// i18n-ignore: bare affirmative answers paired with a writable-scope question.
	readonlyAffirmativeWords = regexp.MustCompile(`(?i)^\s*(yes|yeah|yep|ok|okay|approve[sd]?|approved|go ahead|do it|proceed|可以|好的?|同意|批准|直接做|通过|はい|いいです|進めてください|お願いします)[。.!！\s]*$`)
)

// OwnerReadonlyApproval returns the decision time of an effective owner approval after the read-only dispatch.
// Agent notes, outcomes, unrelated choices and earlier decisions do not qualify. The question supplies context for
// a bare affirmative; the choice and reason must not reverse it.
func OwnerReadonlyApproval(rows []db.TodoDecisionRow, readonlyAt time.Time) (time.Time, bool) {
	if readonlyAt.IsZero() {
		return time.Time{}, false
	}
	for _, row := range rows {
		if row.SupersededBy != "" || !row.CreatedAt.UTC().After(readonlyAt) {
			continue
		}
		switch row.Source {
		case db.DecisionManual, db.DecisionCard, db.DecisionThread:
		default:
			continue
		}
		answer := strings.TrimSpace(row.Choice + "\n" + row.Reason)
		if answer == "" || readonlyKeepWords.MatchString(answer) {
			continue
		}
		choice := strings.TrimSpace(row.Choice)
		if readonlyWritableWords.MatchString(choice) || readonlyWritableWords.MatchString(row.Reason) && !readonlyKeepWords.MatchString(row.Choice) {
			return row.CreatedAt, true
		}
		if readonlyAffirmativeWords.MatchString(row.Choice) && readonlyScopeQuestionWords.MatchString(row.Question) {
			return row.CreatedAt, true
		}
	}
	return time.Time{}, false
}

// PermissionRank orders modes by the authority retained across a provider or launcher switch.
func PermissionRank(mode string, readonly bool) int {
	switch m := strings.TrimSpace(mode); m {
	case "plan":
		return 0
	case "":
		if readonly {
			return 0
		}
	case "auto", "acceptEdits":
		return 2
	case "dontAsk", "bypassPermissions":
		return 3
	}
	return 1
}

// CheckPlanBrief validates a task's brief and fills the defaults used in model-led planning.
func CheckPlanBrief(title string, goal, continuesWhy *string, continues bool, doneWhen []string, readonly, modelLed bool) (string, error) {
	if continues {
		if *continuesWhy == "" {
			if modelLed {
				*continuesWhy = "continuation"
				return "", nil
			}
			return "", errors.New("continues needs continues_why: one line on why the earlier task stopped and this one takes over")
		}
		return "", nil
	}
	if modelLed {
		if readonly {
			if *goal == "" {
				*goal = textfmt.Clip(textfmt.OneLine(title), 200)
			}
			return "", nil
		}
		if len(doneWhen) == 0 {
			return fmt.Sprintf("Task %q was planned without done_when criteria (open acceptance); verify results against the prompt before accepting.", title), nil
		}
		return "", nil
	}
	var missing []string
	if readonly {
		if *goal == "" {
			missing = append(missing, "goal (what the owner gets from it, in one sentence)")
		}
	} else if len(doneWhen) == 0 {
		missing = append(missing, "done_when (at least one result that can be checked)")
	}
	if len(missing) == 0 {
		return "", nil
	}
	kind := "a writable task"
	if readonly {
		kind = "a read-only task"
	}
	return "", fmt.Errorf("%s needs %s; nothing was planned. Add them and call task_plan again (a task that takes over from another "+
		"gives continues and continues_why instead and keeps that task's brief)", kind, strings.Join(missing, " and "))
}
