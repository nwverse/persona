package claude

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// effortStatusRe matches Claude's effort indicator above the input box, even if the result text scrolled off.
var effortAckRe = lazyre.New(`effort level to (low|medium|high|xhigh|max)\b`)
var effortStatusRe = lazyre.New(`(?m)^[\t ]*[○◐●◉◈][\t ]+(low|medium|high|xhigh|max)[\t ]+·[\t ]+/effort[\t ]*\r?$`)

// EffortOutcome reads what Claude Code printed once the picker closed. An effort set in the environment
// (CLAUDE_CODE_EFFORT_LEVEL: the env block of Claude's settings.json, or a launcher) wins over the session's: say so
// instead of claiming it changed. Auto lands on whichever level is the model's default, so any level counts.
func EffortOutcome(screenText, effort string) error {
	flat := strings.Join(strings.Fields(screenText), " ")
	if i := strings.LastIndex(flat, "CLAUDE_CODE_EFFORT_LEVEL="); i >= 0 {
		fields := strings.Fields(flat[i+len("CLAUDE_CODE_EFFORT_LEVEL="):])
		if len(fields) == 0 {
			return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
		}
		v := strings.TrimRight(fields[0], ".,;:")
		if v != effort && strings.Contains(flat[i:], "overrides") {
			if !slices.Contains(proto.EffortLevels, v) {
				return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
			}
			return fmt.Errorf("这台电脑设了 CLAUDE_CODE_EFFORT_LEVEL=%s（Claude 的 settings.json 的 env 或启动器里），它优先于会话里改的值，要改得先去掉它", v)
		}
	}
	// A new CLI acknowledgement may appear below the previous footer (or
	// a newer footer below an older acknowledgement). Trust the last one.
	acks := effortAckRe.FindAllStringSubmatchIndex(screenText, -1)
	statuses := effortStatusRe.FindAllStringSubmatchIndex(screenText, -1)
	var last []int
	if len(acks) != 0 {
		last = acks[len(acks)-1]
	}
	if len(statuses) != 0 && (last == nil || statuses[len(statuses)-1][0] > last[0]) {
		last = statuses[len(statuses)-1]
	}
	if last != nil {
		if effort == "auto" || screenText[last[2]:last[3]] == effort {
			return nil
		}
		return i18n.ErrEnglish("assistant-models.err_effort_unsupported")
	}
	return fmt.Errorf("思考强度可能没改成 %s，请在终端里确认", effort)
}
