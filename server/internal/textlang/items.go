package textlang

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MarkItems marks each assistant reply in items with the language it is written in (proto.Item.TextLang,
// Of; #21695): an app offers Translate under a reply only when it is not in the app's language. The node
// marks it on every path that hands items to the hub (pages, single items, windows, live pushes, a runtime's batches);
// the hub only forwards it, as its program does not link textlang (depguard). Read off the text, so old lines get it
// too; a clipped reply is read without the clip note. A quiet heartbeat's text is rewritten by the hub in the reader's
// language, so it is left unmarked. It reports whether it marked any.
func MarkItems(items []proto.Item) bool {
	marked := false
	for i := range items {
		it := &items[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || it.Text == "" || it.CodexHeartbeatQuiet || it.TextLang != "" {
			continue
		}
		if lang := Of(transcript.Unclipped(*it)); lang != "" {
			it.TextLang = lang
			marked = true
		}
	}
	return marked
}
