package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const conversationReplyBy = "conversation_reply"

// conversationReplyQuestion deliberately recognizes direct offers only. It is a
// best-effort assistant reminder, never user-facing pending work or authorization.
func conversationReplyQuestion(reply string) string {
	var fence string
	for _, raw := range strings.Split(reply, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			marker := line[:3]
			if fence == "" {
				fence = marker
			} else if marker == fence {
				fence = ""
			}
			continue
		}
		if fence != "" || strings.HasPrefix(line, "#") ||
			(strings.HasPrefix(line, "**") && strings.HasSuffix(line, "**")) ||
			(strings.HasPrefix(line, "__") && strings.HasSuffix(line, "__")) || strings.HasPrefix(line, ">") || strings.HasPrefix(raw, "    ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		// Inline examples and quoted statements are evidence, not the assistant asking.
		line = conversationReplyUnquoted(line)
		lower := strings.ToLower(line)
		rhetorical := false
		for _, word := range []string{"难道", "岂", "反问", "不是吗", "isn't", "wouldn't", "why would", "surely"} { // i18n-ignore: matching source prose
			rhetorical = rhetorical || strings.Contains(lower, word)
		}
		if rhetorical {
			continue
		}
		for _, word := range []string{"要不要", "是否需要我", "你是否同意", "请你确认", "would you like me to ", "do you want me to ", "shall i ", "should i ", "please confirm whether ", "can you confirm whether ", "してもよいですか", "ましょうか"} { // i18n-ignore: matching source prose
			if strings.Contains(lower, word) {
				return clip(strings.TrimSpace(raw), 600)
			}
		}
	}
	return ""
}

// decisionCardInTurn checks successful tool results, not tool names mentioned in
// prose. A rejected question tool still leaves optional guidance useful.
func decisionCardInTurn(items []proto.Item) bool {
	calls := map[string]bool{}
	for _, it := range items {
		if it.ToolName != "" && it.ToolUseID != "" {
			name := it.ToolName
			if name == "ask_user" || strings.HasSuffix(name, "__ask_user") {
				calls[it.ToolUseID] = true
			}
			if name == "task_review" || strings.HasSuffix(name, "__task_review") {
				var a struct {
					Verdict string `json:"verdict"`
				}
				if json.Unmarshal(it.ToolInput, &a) == nil && a.Verdict == reviewNeedsUser {
					calls[it.ToolUseID] = true
				}
			}
		}
		if it.Kind == "tool_result" && !it.IsError && calls[it.ToolUseID] {
			return true
		}
	}
	return false
}

// conversationReplySettled remembers optional guidance only. It never creates
// work, interactions, notifications, or a turn-completion requirement.
func (s *Service) conversationReplySettled(ctx context.Context, machine, sid string) {
	c, ok := s.session(ctx, machine, sid)
	if !ok || !c.Assistant || c.Archived || c.Starting || c.TurnError != "" ||
		c.Status != proto.StatusDone && c.Status != proto.StatusIdle {
		return
	}
	_, reply, items, err := s.lastTurnRead(ctx, machine, sid)
	if err != nil {
		return
	}
	now, ok := s.session(ctx, machine, sid)
	if !ok || now.Starting || now.Status != proto.StatusDone && now.Status != proto.StatusIdle || !sameTurn(now, c.UpdatedAt) {
		return
	}
	key := [2]string{machine, sid}
	if conversationReplyQuestion(reply) == "" || decisionCardInTurn(items) {
		s.conversationReplies.Delete(key)
		return
	}
	s.conversationReplies.Store(key, time.Now())
}

// conversationReplyUnquoted drops examples while retaining an offer outside the
// quotation, including a suggested one-word reply quoted within that offer.
func conversationReplyUnquoted(line string) string {
	var out strings.Builder
	var close rune
	for _, ch := range line {
		if close != 0 {
			if ch == close {
				close = 0
			}
			continue
		}
		switch ch {
		case '`', '"':
			close = ch
		case '“':
			close = '”'
		case '「':
			close = '」'
		case '『':
			close = '』'
		default:
			out.WriteRune(ch)
		}
	}
	return out.String()
}

// Guidance is transient: losing it on restart is harmless, unlike restoring an
// inferred user obligation. A later settled reply replaces or clears it.
func (s *Service) conversationReplyReminder(machine, sid, language string) string {
	key := [2]string{machine, sid}
	at, ok := s.conversationReplies.Load(key)
	if !ok {
		return ""
	}
	if time.Since(at.(time.Time)) > workCardTTL {
		s.conversationReplies.Delete(key)
		return ""
	}
	return prompts.RenderConversationReplyReminder(language)
}
