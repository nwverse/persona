package promisecheck

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

var daily = lazyre.New(`(?i)每天|每日|天天|毎日|日々|\b(?:daily|every day|each day)\b`)                                                                                             // i18n-ignore: cadence in source prose
var weekly = lazyre.New(`(?i)每周|每星期|毎週|\b(?:weekly|every week|each week)\b`)                                                                                              // i18n-ignore: cadence in source prose
var recurring = lazyre.New(`(?i)定期|周期性|每小时|每月|毎月|毎時|\b(?:regularly|monthly|hourly|periodically|every (?:hour|month))\b`)                                                  // i18n-ignore: cadence in source prose
var followAction = lazyre.New(`(?i)核查|核对|跟进|检查|复查|查看|巡检|监控|汇报|提醒|追踪|确认|回查|盯|確認|点検|報告|フォロー|チェック|監視|\b(?:check|review|monitor|track|report|verify|remind|follow[ -]?up)\b`) // i18n-ignore: action in source prose
var self = lazyre.New(`(?i)我(?:们)?(?:会|将|来|接下来|每天|每日|每周|定期|负责|都|再|每月|每小时)|\b(?:i|we)(?:['’]ll| will)\b|私(?:たち)?[がは]|こちらで`)                                                // i18n-ignore: speaker in source prose
var attributed = lazyre.New(`(?i)^(?:你|您|用户|主管|あなた|ユーザー|上司|(?:the )?(?:user|supervisor|agent)\b|you\b)|\b(?:said|suggested|would|might)\b|ました|しない|なら|場合|とは限`)             // i18n-ignore: exclusions

func cadence(s string) string {
	switch {
	case daily.MatchString(s):
		return "daily check"
	case weekly.MatchString(s):
		return "weekly check"
	case recurring.MatchString(s):
		return "recurring check"
	}
	return ""
}

func recurringPromise(s string) bool {
	return cadence(s) != "" && self.MatchString(s) && followAction.MatchString(s) && !attributed.MatchString(s) && !reportedPlan.MatchString(s) && !userChecklist.MatchString(s) && !listExcluded.MatchString(s)
}

func toolCall(it proto.Item) (string, json.RawMessage) {
	name, input := it.ToolName, it.ToolInput
	if inner, args, ok := compat.FoldInnerCall(name, input); ok {
		name, input = inner, args
	}
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	return name, input
}

func matchesSchedule(name string, input json.RawMessage, want string) bool {
	var a struct {
		At, Every, Cron, Time string
		Weekdays              []int
		Enabled               *bool
	}
	if json.Unmarshal(input, &a) != nil || a.Enabled != nil && !*a.Enabled {
		return false
	}
	interval := 24 * time.Hour
	if want == "weekly check" {
		interval *= 7
	}
	switch {
	case a.Cron != "":
		if a.At != "" || a.Every != "" || a.Time != "" || len(a.Weekdays) > 0 {
			return false
		}
		rule, err := cronrule.Parse(a.Cron, 1)
		if err != nil {
			return false
		}
		if want == "recurring check" {
			return true
		}
		// Compare successive wall-clock runs across a full week and a month boundary.
		runs := rule.NextRuns(time.Date(2024, 1, 25, 0, 0, 0, 0, time.UTC), time.UTC, 10)
		if len(runs) != 10 {
			return false
		}
		for i := 1; i < len(runs); i++ {
			if runs[i].Sub(runs[i-1]) != interval {
				return false
			}
		}
		return true
	case name == "schedule_routine":
		if a.Time == "" {
			return false
		}
		return want == "recurring check" || want == "daily check" && (len(a.Weekdays) == 0 || len(a.Weekdays) == 7) || want == "weekly check" && len(a.Weekdays) == 1
	case a.Every != "":
		value := strings.TrimSpace(a.Every)
		if value == "1d" {
			value = "24h"
		} else if value == "7d" {
			value = "168h"
		}
		d, err := time.ParseDuration(value)
		return err == nil && d > 0 && (want == "recurring check" || d == interval)
	}
	return false
}

func scheduled(items []proto.Item, want string) bool {
	calls := map[string]bool{}
	for _, it := range items {
		if it.ToolUseID == "" {
			continue
		}
		if it.Kind == proto.KindToolUse {
			name, input := toolCall(it)
			calls[it.ToolUseID] = (name == "schedule_followup" || name == "schedule_routine") && matchesSchedule(name, input, want)
		} else if it.Kind == proto.KindToolResult && !it.IsError && calls[it.ToolUseID] {
			return true
		}
	}
	return false
}
