package inboxlink

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// currentContext drops a Lark chat's older messages from the context when it is certain where the newest one begins, and
// is the whole context otherwise: a link sent twice is better than one lost. It keeps everything from that place on, so a
// message with line breaks, or one quoting others, stays whole. What its sender wrote just before it stays too.
func currentContext(it *record.InboxItem) string {
	if it.Lark == nil && !inboxview.LarkMentionSource(it.Source) || it.Group != nil || len(it.MergedFrom) != 0 {
		return it.Context // a group's or a merge's context holds several events
	}
	if it.Source == "larkcli" {
		_, current, ok := strings.Cut(it.Context, inboxread.LarkCurrentMessages)
		if !ok {
			return it.Context
		}
		current, _, _ = strings.Cut(current, inboxread.LarkBackground)
		return current
	}
	if it.Preview == "" {
		return it.Context
	}
	// The preview is the start of the newest message's text, right after its sender and time.
	context, plain := "\n"+it.Context, "\n"+it.Sender+": "
	at := strings.LastIndex(context, "）："+it.Preview) // i18n-ignore: connector timestamp delimiter
	if i := strings.LastIndex(context, plain+it.Preview); i > at {
		for { // these lines carry no time: the sender's own lines right above count
			above := strings.LastIndexByte(context[:i], '\n')
			if above < 0 || !strings.HasPrefix(context[above:], plain) {
				return context[i:]
			}
			i = above
		}
	}
	if at < 0 {
		return it.Context
	}
	return context[turnStart(context, strings.LastIndexByte(context[:at], '\n')):]
}

// sameTurn is how far apart one sender's messages in a row may be and still be read as one.
const sameTurn = 5 * time.Minute

// A context line that begins a message: the sender, marks for whom it mentions, and the time.
var messageHeader = lazyre.New(`^(.*?)(?:（(?:@|提及他人 )[^（）]*）)*（([^（）]*)）：`) // i18n-ignore: connector line format

// lineHeader reads the header of the line that starts at the break at. The time has no year, and may have no date.
func lineHeader(context string, at int) (sender string, sent time.Time, layout string, ok bool) {
	line, _, _ := strings.Cut(context[at+1:], "\n")
	m := messageHeader.FindStringSubmatch(line)
	if m == nil {
		return "", time.Time{}, "", false
	}
	for _, layout := range []string{"01-02 15:04", "15:04"} {
		if sent, err := time.Parse(layout, m[2]); err == nil {
			return m[1], sent, layout, true
		}
	}
	return m[1], time.Time{}, "", true
}

// turnStart is where the turn of the message that starts at the break at begins: with the messages its sender wrote right
// before it, each within sameTurn of the next. A time that cannot be read or compared, as past midnight without a date,
// counts as close. Another sender's message ends the turn. A line of a message can look like a header too: one that is
// older than the message above it is such a line, as messages are in order.
func turnStart(context string, at int) int {
	sender, next, layout, ok := lineHeader(context, at)
	if !ok {
		return at
	}
	var passed time.Time // the latest header passed over since the turn's last message, if any
	over := false
	for above := at; above > 0; {
		above = strings.LastIndexByte(context[:above], '\n')
		name, sent, form, ok := lineHeader(context, above)
		if !ok || form == "" && name != sender {
			continue // more of a message's text
		}
		gap := next.Sub(sent)
		sure := form != "" && form == layout && gap >= 0
		if name == sender && (!over || sure && passed.Before(sent)) && (!sure || gap <= sameTurn) {
			at, next, layout, over = above, sent, form, false
		} else if form != layout {
			return at
		} else if !over || sent.After(passed) {
			passed, over = sent, true
		}
	}
	return at
}
