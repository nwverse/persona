package donealert

import (
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// TaskHead names a task and its direction on an agent-completion card, preserving the status mark at the front.
func TaskHead(head, taskTitle, direction string, failed, blocked bool) string {
	mark := ""
	switch {
	case failed:
		if rest, found := strings.CutPrefix(head, "⚠️"); found {
			mark, head = "⚠️ ", strings.TrimSpace(rest)
		}
	case blocked:
		if rest, found := strings.CutPrefix(head, "⏳"); found {
			mark, head = "⏳ ", strings.TrimSpace(rest)
		}
	}
	label := direction + textfmt.Clip(textfmt.OneLine(taskTitle), 70)
	if head != taskTitle {
		label += " · " + head
	}
	return mark + label
}
