package nodekit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// HookSnippet bounds and flattens text before it enters a hook event or permission card.
func HookSnippet(s string, most int) string {
	s = wire.AssistantCardText(s)
	// One pass instead of strings.Fields, Join and []rune over the whole reply: runs of white space become one space,
	// leading and trailing space go, and the walk stops once there is more than most runes to show.
	var out strings.Builder
	out.Grow(min(len(s), most*utf8.UTFMax))
	runes, space := 0, false
	for i, r := range s {
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if space {
			if runes == most {
				return truncatedSnippet(out.String())
			}
			out.WriteByte(' ')
			runes++
			space = false
		}
		if runes == most {
			return truncatedSnippet(out.String())
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		out.WriteString(s[i : i+n])
		runes++
	}
	return out.String()
}

// truncatedSnippet ends a cut snippet with "…". Like the string([]rune) it replaces, a cut snippet has each
// invalid UTF-8 byte as U+FFFD; an uncut one keeps the bytes it had.
func truncatedSnippet(s string) string {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	return s + "…"
}

// StopSignature identifies the same final reply across repeated Stop hooks.
func StopSignature(reply string) string {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(reply))
	return hex.EncodeToString(sum[:8])
}

// HookPromptSource says who a UserPromptSubmit's prompt is from, for the manager (a meeting's batch is not the user's own
// message: docs/assistant/meeting-minutes.md "Feeding the attending session"): the kind of message source it carries
// (meeting, conversation, task…), "notification" for a background task reporting back, "side_conversation" for an
// unrelated agent_send wrapped by RenderSideConversation, else "user".
func HookPromptSource(prompt string) string {
	if inner, ok := transcript.WholePaste(prompt); ok {
		// A long prompt reaches the hook as Claude Code's paste: a script's or a relay's send is all paste, so its
		// source block is read inside it (#26605). Never past words typed around a paste: those stay the owner's.
		prompt = inner
	}
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: prompt}); src != nil && src.Kind != "" {
		return src.Kind
	}
	if strings.Contains(prompt, "<task-notification>") {
		return "notification"
	}
	if prompts.IsSideConversation(prompt) {
		return proto.SourceSideConversation
	}
	return "user"
}

// ReportedHookEvent describes what a global report-only hook (globalhooks.go) may tell the hub; the tools are the cards.
func ReportedHookEvent(event, tool string) bool {
	switch event {
	case "SessionStart", "UserPromptSubmit", "Stop", "Notification":
		return true
	case "PreToolUse", "PostToolUse":
		return tool == "AskUserQuestion" || tool == "ExitPlanMode"
	}
	return false
}
