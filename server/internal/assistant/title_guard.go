package assistant

import "github.com/nwverse/persona/server/internal/assistant/naming"

func stripTitleThinking(s string) string { return naming.StripTitleThinking(s) }

func firstTitleLine(s string) string { return naming.FirstTitleLine(s) }

func titleReplyIsThinkingLeak(stripped string) bool {
	return naming.TitleReplyIsThinkingLeak(stripped)
}
