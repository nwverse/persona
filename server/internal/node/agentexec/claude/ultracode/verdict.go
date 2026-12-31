package ultracode

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// UnsupportedCode is the code of a refusal of a switch the session or the machine cannot make.
const UnsupportedCode = "ultracode_unsupported"

// Notes of a switch that waits or cannot be made. A fixed text: nothing typed at the computer is ever quoted (the
// note goes to every device), and one that does not change with each key keeps the list's key still.
const (
	draftNote      = "电脑上的输入框里有没发出去的内容，清空后 ultracode 再切换"
	dialogNote     = "电脑上的终端里开着一个对话框，关掉后 ultracode 再切换"
	screenWaitNote = "暂时读不到终端的画面，稍后再切换 ultracode"
	screenlessNote = "这个会话所在的终端不能从手机读屏或按键，没法切换 ultracode"
)

// unsupported refuses a switch the session or the machine cannot make, with nothing typed.
func unsupported(message string) error {
	data, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
	}{sessionexec.DeliveredNone})
	return &rpc.Error{Code: UnsupportedCode, Message: message, Data: data}
}

// OtherAgent refuses the switch for an agent that is no Claude Code in a terminal.
func OtherAgent() error { return unsupported("只有 Claude Code Agent 支持 ultracode") }

// waitNote says why a queued switch waits on the input box (Terminal.CheckBox's refusal), without its contents.
func waitNote(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case screen.InputDraft:
			return draftNote
		case screen.DialogOpen:
			return dialogNote
		}
	}
	return screenWaitNote
}

var versionForm = lazyre.New(`^v?\d+\.\d+\.\d+(?:[-+].*)?$`)

func versionNote(version string) string {
	version = strings.TrimSpace(version)
	if !versionForm.MatchString(version) {
		return ""
	} // unknown: try the command
	if termhost.VersionAtLeast(strings.TrimPrefix(strings.SplitN(version, "+", 2)[0], "v"), [3]int{2, 1, 284}) {
		return ""
	}
	return "请升级到 Claude Code 2.1.284 或更新版本，旧版不支持独立的 ultracode 开关"
}

func command(on bool) string {
	if on {
		return "/effort ultracode on"
	}
	return "/effort ultracode off"
}

// outcome only reads the verdict after the command, never an old line above it. A nil value is unknown, including
// refusals, not an assumed off.
func outcome(shown string, on bool) (value *bool, note string, modelRejected bool) {
	flat := strings.Join(strings.Fields(screen.Plain(shown)), " ")
	i := strings.LastIndex(flat, command(on))
	if i < 0 {
		return nil, "", false
	}
	flat = flat[i+len(command(on)):]
	switch {
	case strings.Contains(flat, "Ultracode needs dynamic workflows enabled"):
		return nil, "需要先在 Claude Code 设置中开启 dynamic workflows（工作流）", false
	case strings.Contains(flat, "Ultracode isn't available on "):
		model := strings.SplitN(strings.SplitN(flat, "Ultracode isn't available on ", 2)[1], ". ", 2)[0]
		return nil, "模型 " + strings.TrimSpace(model) + " 不支持 ultracode，请切换模型后重试", true
	case strings.Contains(flat, "CLAUDE_CODE_EFFORT_LEVEL=") && strings.Contains(flat, "overrides"):
		if err := claude.EffortOutcome(flat, "ultracode"); err != nil {
			return nil, err.Error(), false
		}
	case strings.Contains(flat, "Invalid argument"), strings.Contains(flat, "Usage: /effort"), strings.Contains(flat, "Usage: /ultracode"):
		return nil, "Claude Code 未接受 ultracode 开关，请确认版本为 2.1.284 或更新版本", false
	}
	if strings.Contains(flat, "Ultracode on (this session only):") {
		return new(true), "", false
	}
	if strings.Contains(flat, "Ultracode off.") {
		return new(false), "", false
	}
	return nil, "", false
}
