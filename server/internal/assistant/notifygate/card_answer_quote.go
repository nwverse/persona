package notifygate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// cardAnswerLimit is how many of a conversation's latest question cards one owner_quote is looked up in.
const cardAnswerLimit = 200

// cardAnswerStore is the store's history of cards (db.DB): how each ended, the answer kept on it and who gave it.
type cardAnswerStore interface {
	InteractionsPage(ctx context.Context, q db.InteractionQuery) (db.InteractionPage, error)
}

// verifyCardAnswerQuote checks quote (whitespace already normalized) against what the owner selected or typed on this
// conversation's own ask_user cards within the window typed messages have. It reads the server's record of the
// resolved card, never the notice or tool result that told the conversation of it: a model or a third party could
// write those. used says a matching answer already authorized a notification.
func (c *Component) verifyCardAnswerQuote(ctx context.Context, machine, session, quote string, now time.Time) (token string, used bool) {
	st, ok := c.host.Store().(cardAnswerStore)
	if !ok {
		return "", false
	}
	page, err := st.InteractionsPage(ctx, db.InteractionQuery{Machine: machine, Session: session, Kind: string(proto.IxQuestion), Limit: cardAnswerLimit})
	if err != nil {
		c.host.Logf("assistant: verify notify owner_quote on cards (%s/%s): %v", machine, textfmt.Short(session), err)
		return "", false
	}
	for _, rec := range page.Records {
		if !ownerAnsweredAskUser(rec) || now.Sub(*rec.ResolvedAt) > urgentcall.QuoteWindow || !cardAnswerHolds(rec, quote) {
			continue
		}
		tok := cardAnswerToken(rec.Interaction)
		if !c.takeQuote(ctx, tok, now) {
			used = true
			continue
		}
		return tok, false
	}
	return "", used
}

func ownerAnsweredAskUser(rec db.InteractionRecord) bool {
	return rec.OwnerAnsweredAskUser()
}

// cardAnswerHolds reports whether one answer kept on rec holds quote. Only the answers' values are the owner's; the
// questions that key them, and the options the owner did not pick, are the asker's words.
func cardAnswerHolds(rec db.InteractionRecord, quote string) bool {
	for _, q := range rec.Interaction.Questions {
		if strings.Contains(strings.Join(strings.Fields(rec.Resolution.Answers[q.Question]), " "), quote) {
			return true
		}
	}
	return false
}

// cardAnswerToken identifies one answered card in the used-up quotes: every quote of the same answer is the same
// request, as every quote of one typed message is.
func cardAnswerToken(ix proto.Interaction) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "ask_user\x00%s\x00%d", ix.ID, ix.CreatedAt.UTC().UnixNano()))
	return hex.EncodeToString(sum[:16])
}
