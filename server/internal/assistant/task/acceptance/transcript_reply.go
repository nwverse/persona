package acceptance

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// TranscriptReply retains the latest human text from a strictly newer transcript entry.
func TranscriptReply(items []proto.Item, since time.Time) *DecisionAgentReply {
	inputs := transcript.UserInputPositions(items)
	for i := len(inputs) - 1; i >= 0; i-- {
		id, _, _ := strings.Cut(inputs[i].ID, "#")
		var text []string
		var at time.Time
		for _, it := range items {
			itemID, _, _ := strings.Cut(it.ID, "#")
			if id == "" || itemID != id || it.Role != "user" || it.ToolUseID != "" || !it.TS.After(since) {
				continue
			}
			if it.FullSize != 0 || it.Kind == proto.KindImage {
				return nil // part of the latest input is unavailable as text
			}
			if it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
				text = append(text, it.Text)
				at = it.TS.UTC()
			}
		}
		if len(text) > 0 {
			return &DecisionAgentReply{At: at, Text: strings.Join(text, "\n")}
		}
	}
	return nil
}
