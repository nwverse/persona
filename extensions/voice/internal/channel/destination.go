package channel

import (
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
	"slices"
	"strings"
)

// How far back OpenedElsewhere reads for the message that opened the turn, and how much of each request RequestTexts keeps.
const (
	openerWindow   = 200
	requestTextLen = 300
)

// elsewhere: it is somebody's message that r's destination did not send. What Persona writes itself (a supervision
// digest, a wake, a notice, another conversation's relay) has no destination of its own. An untagged message counts
// only when the transcript tags r's own messages, which older nodes do not.
func (r *Run) elsewhere(it proto.Item, tagged bool) bool {
	if it.Role != "user" || it.ToolUseID != "" || it.From != "" || it.Kind != proto.KindText && it.Kind != proto.KindImage {
		return false
	}
	if it.ClientMsgID == "" {
		if !tagged || it.Kind == proto.KindImage { // a picture is part of the message beside it
			return false
		}
		if slices.ContainsFunc(append([]string{r.Probe}, r.RelatedProbes...), func(p string) bool { return p != "" && strings.Contains(it.Text, p) }) {
			return false
		}
	} else if slices.Contains(r.MsgIDs, it.ClientMsgID) || slices.Contains(r.RelatedIDs, it.ClientMsgID) {
		return false
	}
	return !IsContinuationTurnStart(it) && it.Injected == nil && prompts.ItemSource(it) == nil && prompts.ParseInjected(it.Text) == nil
}

// tagsOwn: items carry the client_msg_id of one of r's messages.
func (r *Run) tagsOwn(items []proto.Item) bool {
	return slices.ContainsFunc(items, func(it proto.Item) bool {
		return it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID)
	})
}

// mixedSpan reports whether the turn that items[start:end] answers also took in a message from elsewhere: one absorbed
// inside the span, or one before it when the span's own message was absorbed into a turn already going. open: that turn
// began before items do, so what opened it is not known yet.
func (r *Run) mixedSpan(items []proto.Item, start, end int, tagged bool) (mixed, open bool) {
	for _, it := range items[start:end] {
		if it.Queued && r.elsewhere(it, tagged) {
			return true, false
		}
	}
	if start >= end || !items[start].Queued {
		return false, false
	}
	return r.mixedBefore(items[:start], tagged)
}

// mixedBefore walks back from a message absorbed right after before, to what opened its turn. A finished turn on the way
// is another one, except where an explicit continuation carries on a turn that ended without words. Unlike takenMidTurn
// it does not stop at words alone: a passing line can stand right before the absorbed message.
func (r *Run) mixedBefore(before []proto.Item, tagged bool) (mixed, open bool) {
	continued := false
	for end := len(before); ; {
		at := end - 1
		for at >= 0 && !(before[at].Role == "user" && before[at].ToolUseID == "" && (before[at].Kind == proto.KindText || before[at].Kind == proto.KindImage)) {
			at--
		}
		if between := before[max(at, 0):end]; continued && endsInWords(between) || !continued && hasTurnDuration(between) {
			return false, false
		}
		if at < 0 {
			return false, true
		}
		if before[at].Queued {
			if r.elsewhere(before[at], tagged) {
				return true, false
			}
			end, continued = at, false
			continue
		}
		first, last := turnInputGroupContaining(before, at)
		group := before[first:last]
		if !slices.ContainsFunc(group, IsContinuationTurnStart) {
			return slices.ContainsFunc(group, func(it proto.Item) bool { return r.elsewhere(it, tagged) }), false
		}
		end, continued = first, true
	}
}

// requestTexts are r's own messages as their sender wrote them, shortened, to name them when asking for their answer.
func (r *Run) requestTexts(items []proto.Item) []string {
	var out []string
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || !slices.Contains(r.MsgIDs, it.ClientMsgID) && (i > 0 || it.ClientMsgID != "") {
			continue
		}
		text := []rune(strings.TrimSpace(transcript.DisplayUserPrompt(it)))
		if len(text) > requestTextLen {
			text = append(text[:requestTextLen], '…')
		}
		if len(text) > 0 {
			out = append(out, string(text))
		}
	}
	return out
}
