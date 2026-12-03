package hub

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textlang"
	"github.com/nwverse/persona/server/internal/transcript"
)

// withTextLang marks, on items going to the apps, the language each reply is written in (proto.Item.TextLang,
// textlang.Of; #21695): an app offers Translate under a reply only when it is not in the app's language. Read off the
// text, so old lines get it too; a clipped reply is read without the note where the hub cut it. A quiet heartbeat's
// text is the hub's own words in the reader's language (localizedItem), so it is left unmarked.
func withTextLang(items []proto.Item) {
	for i := range items {
		it := &items[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || it.Text == "" || it.CodexHeartbeatQuiet {
			continue
		}
		it.TextLang = textlang.Of(transcript.Unclipped(*it))
	}
}
