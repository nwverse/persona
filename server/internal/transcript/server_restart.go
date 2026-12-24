package transcript

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	serverRestartFullPrefix   = "all your subagents and background tasks have been stopped due to server restart"
	serverRestartBGOnlyPrefix = "all your background tasks have been stopped due to server restart"
	bgTaskStartPrefix         = "Tool is running as a background task with task id:"
	bgEmptyTaskList           = "No background tasks are currently running."
	serverRestartKillSkew     = 5 * time.Second
)

var (
	restartUUIDExactRe        = lazyre.New(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	restartConvIDFieldRe      = lazyre.New(`(?i)"conversationId"\s*:\s*"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"`)
	restartTaskStatusRe       = lazyre.New(`^Task:\s*(\S+)\r?\nStatus:\s*([A-Za-z_]+)(?:\r?\n|$)`)
	restartEmptySubagentRe    = lazyre.New(`^You have 0 active subagent\(s\):(?:\s*\[\])?$`)
	restartDoneErrorPrefixRe  = lazyre.New(`(?i)^(?:error:|failed to\b)`)
	restartSentMessageRe      = lazyre.New(`(?i)^Message sent to (?:"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"|([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}))\.?$`)
	restartSentChildrenRe     = lazyre.New(`(?is)^Message sent to [1-9][0-9]*(?: of [1-9][0-9]*)? subagents?:\s*([^.\r\n]+)(?:\.(?:\s+Failed to deliver to [\s\S]*)?)?$`)
	restartEmbeddedUUIDRe     = lazyre.New(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	restartGenericHeaderRe    = lazyre.New(`^(?:(?:Created|Completed) At: [^\r\n]*(?:\r?\n|$))+`)
)

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func matchServerRestartPrefix(raw string) (matched bool, full bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if rest, ok := strings.CutPrefix(lower, "[notice]"); ok {
		lower = strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutPrefix(lower, serverRestartFullPrefix); ok && (rest == "" || !isWordByte(rest[0])) {
		return true, true
	}
	if rest, ok := strings.CutPrefix(lower, serverRestartBGOnlyPrefix); ok && (rest == "" || !isWordByte(rest[0])) {
		return true, false
	}
	return false, false
}

// IsServerRestartNotice reports whether it is a runtime server-restart notice
// (role="system", kind="notice", no wake/injection/tool metadata, and either no
// Task note or a plain kind="task" note with empty TaskID/Status/ToolUseID/ExitCode
// whose text/title/detail all match the server-restart prefix at a word boundary).
// Other system notices (sub-agent errors, 30m idle warnings, user force cancellation,
// real task/sub-agent receipts) return false.
func IsServerRestartNotice(it proto.Item) bool {
	if it.Role != "system" || it.Kind != proto.KindNotice || it.Wake || it.Injected != nil || it.ToolUseID != "" || it.ToolName != "" {
		return false
	}
	ok, _ := matchServerRestartPrefix(it.Text)
	if !ok {
		return false
	}
	if it.Task == nil {
		return true
	}
	if it.Task.Kind != "task" || it.Task.TaskID != "" || it.Task.Status != "" || it.Task.ToolUseID != "" || it.Task.ExitCode != nil {
		return false
	}
	if it.Task.Title != "" {
		if ok, _ := matchServerRestartPrefix(it.Task.Title); !ok {
			return false
		}
	}
	if it.Task.Detail != "" {
		if ok, _ := matchServerRestartPrefix(it.Task.Detail); !ok {
			return false
		}
	}
	return true
}

func isFullServerRestartNotice(it proto.Item) bool {
	_, full := matchServerRestartPrefix(it.Text)
	return full
}

func isTerminalTaskStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "stopped", "killed", "canceled", "cancelled", "done", "error", "finished":
		return true
	}
	return false
}

func stripGenericHeaders(text string) string {
	return strings.TrimSpace(restartGenericHeaderRe.ReplaceAllString(strings.TrimSpace(text), ""))
}

func cutBackgroundTaskStart(out string) (string, bool) {
	rest, ok := strings.CutPrefix(out, bgTaskStartPrefix)
	if !ok {
		return "", false
	}
	line, _, _ := strings.Cut(strings.TrimSpace(rest), "\n")
	return strings.TrimSpace(line), true
}

type restartManageCall struct {
	name      string
	action    string
	taskID    string
	convIDs   []string
	recipient string
}

func decodeToolInputMap(raw any) map[string]any {
	if raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	var b []byte
	switch v := raw.(type) {
	case json.RawMessage:
		b = v
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		var err error
		b, err = json.Marshal(v)
		if err != nil {
			return nil
		}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func inputString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func inputStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, el := range v {
			if s, ok := el.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		var out []string
		if json.Unmarshal([]byte(v), &out) == nil {
			return out
		}
	}
	return nil
}

func hasTurnEndBetween(items []proto.Item, start, end int) bool {
	for i := start + 1; i < end; i++ {
		if items[i].Kind == "turn_duration" || items[i].Kind == proto.KindNotice && items[i].Text == InterruptedNotice {
			return true
		}
	}
	return false
}

// NeutralServerRestartNotice reports whether items[idx] is a server-restart notice
// that arrived when no background task or sub-agent launched earlier in items was still
// running. It fails closed (returns false) whenever the page starts mid-session
// (items[0].Seq > 1), a launch ID cannot be parsed, or any background task or sub-agent
// has not reached a terminal report/kill before idx.
func NeutralServerRestartNotice(items []proto.Item, idx int) bool {
	if idx < 0 || idx >= len(items) || !IsServerRestartNotice(items[idx]) {
		return false
	}
	// A paged window starting past seq 1 cannot prove no earlier turn left a running
	// background task or sub-agent. Fail closed.
	if items[0].Seq > 1 {
		return false
	}
	runningTasks := map[string]bool{}
	runningAgents := map[string]bool{}
	pendingSubagentCalls := map[string]bool{}
	manageCalls := map[string]restartManageCall{}
	unknownTask := false
	unknownAgent := false

	for i := range idx {
		it := items[i]
		switch {
		case it.Kind == proto.KindToolUse:
			name := strings.TrimPrefix(strings.TrimSpace(it.ToolName), "default_api:")
			switch name {
			case "invoke_subagent", "Agent":
				if it.ToolUseID != "" {
					pendingSubagentCalls[it.ToolUseID] = true
				}
			case "manage_task":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					manageCalls[it.ToolUseID] = restartManageCall{
						name:   name,
						action: strings.ToLower(inputString(m, "Action")),
						taskID: inputString(m, "TaskId"),
					}
				}
			case "manage_subagents":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					manageCalls[it.ToolUseID] = restartManageCall{
						name:    name,
						action:  strings.ToLower(inputString(m, "Action")),
						convIDs: inputStringSlice(m, "ConversationIds"),
					}
				}
			case "send_message":
				if it.ToolUseID != "" {
					m := decodeToolInputMap(it.ToolInput)
					rec := strings.ToLower(inputString(m, "Recipient"))
					if restartUUIDExactRe.MatchString(rec) {
						manageCalls[it.ToolUseID] = restartManageCall{name: name, recipient: rec}
					}
				}
			}

		case it.Kind == proto.KindToolResult:
			out := stripGenericHeaders(it.Text)
			if taskID, ok := cutBackgroundTaskStart(out); ok {
				if taskID != "" {
					runningTasks[taskID] = true
				} else {
					unknownTask = true
				}
			}

			wasSubagent := it.ToolUseID != "" && pendingSubagentCalls[it.ToolUseID]
			if wasSubagent {
				delete(pendingSubagentCalls, it.ToolUseID)
			}
			isErr := it.IsError || restartDoneErrorPrefixRe.MatchString(out)
			isAsyncSubagent := strings.Contains(out, "Created the following subagent:") ||
				(wasSubagent && !isErr && (strings.Contains(out, `"conversationId"`) ||
					strings.Contains(out, "The subagent will send you a message") ||
					strings.Contains(out, "The tool's output was truncated") ||
					it.FullSize > 0))
			if isAsyncSubagent {
				if m := restartConvIDFieldRe.FindStringSubmatch(out); m != nil {
					runningAgents[strings.ToLower(m[1])] = true
				} else {
					unknownAgent = true
				}
			}

			if !isErr {
				if m := restartSentMessageRe.FindStringSubmatch(out); m != nil {
					if id := strings.ToLower(m[1] + m[2]); id != "" {
						runningAgents[id] = true
					}
				} else if m := restartSentChildrenRe.FindStringSubmatch(out); m != nil {
					for _, id := range restartEmbeddedUUIDRe.FindAllString(m[1], -1) {
						runningAgents[strings.ToLower(id)] = true
					}
				}
			}

			if out == bgEmptyTaskList {
				clear(runningTasks)
				unknownTask = false
			}
			if restartEmptySubagentRe.MatchString(out) {
				clear(runningAgents)
				unknownAgent = false
			}
			if m := restartTaskStatusRe.FindStringSubmatch(out); m != nil && isTerminalTaskStatus(m[2]) {
				delete(runningTasks, strings.TrimSpace(m[1]))
			}
			if it.ToolUseID != "" {
				if mc, ok := manageCalls[it.ToolUseID]; ok {
					delete(manageCalls, it.ToolUseID)
					if !isErr {
						switch {
						case mc.name == "manage_task" && mc.action == "kill" && mc.taskID != "":
							delete(runningTasks, mc.taskID)
						case mc.name == "manage_subagents" && mc.action == "kill_all":
							clear(runningAgents)
							unknownAgent = false
						case mc.name == "manage_subagents" && mc.action == "kill":
							for _, id := range mc.convIDs {
								delete(runningAgents, strings.ToLower(strings.TrimSpace(id)))
							}
						case mc.name == "send_message" && mc.recipient != "":
							runningAgents[mc.recipient] = true
						}
					}
				}
			}

		case it.Task != nil:
			if IsServerRestartNotice(it) {
				// Only clear work stopped by an earlier restart when a subsequent turn
				// actually ran and closed after that restart; consecutive restart notices
				// after the same closed turn must not mask each other.
				if hasTurnEndBetween(items, i, idx) {
					clear(runningTasks)
					unknownTask = false
					if isFullServerRestartNotice(it) {
						clear(runningAgents)
						unknownAgent = false
					}
				}
			} else if it.Task.Kind == "task" && it.Task.TaskID != "" && isTerminalTaskStatus(it.Task.Status) {
				delete(runningTasks, it.Task.TaskID)
			} else if it.Task.Kind == "agent" && it.Task.TaskID != "" && isTerminalTaskStatus(it.Task.Status) {
				delete(runningAgents, strings.ToLower(it.Task.TaskID))
			}
		}
	}

	return len(runningTasks) == 0 && len(runningAgents) == 0 && len(pendingSubagentCalls) == 0 && !unknownTask && !unknownAgent
}

// RowKilledByServerRestart reports whether row's runtime metadata shows active work or
// a background task killed at/after the closed turn when items carries a trailing
// server-restart notice. A task killed strictly before the closed turn (e.g. explicitly
// stopped by the agent mid-turn) does not trigger this guard.
func RowKilledByServerRestart(row proto.Session, items []proto.Item) bool {
	var restartAt, turnEndAt time.Time
	sawRestart := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration", it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			turnEndAt = it.TS
			goto checkRow
		case IsServerRestartNotice(it):
			sawRestart = true
			if it.TS.After(restartAt) {
				restartAt = it.TS
			}
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult,
			it.Kind == proto.KindThinking, it.Kind == proto.KindImage,
			it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			goto checkRow
		}
	}
checkRow:
	if !sawRestart {
		return false
	}
	if row.BlockingBackgroundCount() > 0 {
		return true
	}
	for _, sub := range row.Subagents {
		if sub.Running {
			return true
		}
	}
	for _, b := range row.BackgroundEnded() {
		if b.Status != proto.BackgroundTaskStatusKilled {
			continue
		}
		if b.EndedAt == nil || b.EndedAt.IsZero() {
			return true
		}
		if !turnEndAt.IsZero() && !b.EndedAt.Before(turnEndAt) {
			return true
		}
		if !restartAt.IsZero() {
			diff := b.EndedAt.Sub(restartAt)
			if diff < 0 {
				diff = -diff
			}
			if diff <= serverRestartKillSkew {
				return true
			}
		}
	}
	return false
}

// NeutralServerRestartNoticeForSession combines transcript-level and session-row checks.
func NeutralServerRestartNoticeForSession(row proto.Session, items []proto.Item, idx int) bool {
	return NeutralServerRestartNotice(items, idx) && !RowKilledByServerRestart(row, items)
}
