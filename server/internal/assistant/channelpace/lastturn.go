package channelpace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// LastTurnPort reads one conversation's recent items and decides whether the
// mirror must skip the turn because the watched bus already observed it.
type LastTurnPort interface {
	Items(ctx context.Context, machine, session string) ([]proto.Item, error)
	WatchedMirror(ctx context.Context, items []proto.Item, machine, session string) bool
}

// LastTurnOf returns the conversation's last asked text, its assembled answer
// and its mirror identity. ok is false when there is no answer or the watched
// mirror already covered the turn.
func LastTurnOf(ctx context.Context, p LastTurnPort, machine, session string) (asked, answer, turn string, ok bool) {
	return LastTurnMatching(ctx, p, machine, session, nil)
}

// LastTurnMatching checks eligibility on the same transcript used to assemble the answer.
func LastTurnMatching(ctx context.Context, p LastTurnPort, machine, session string, accept func([]proto.Item) bool) (asked, answer, turn string, ok bool) {
	items, err := p.Items(ctx, machine, session)
	if err != nil || accept != nil && !accept(items) {
		return "", "", "", false
	}
	if p.WatchedMirror(ctx, items, machine, session) {
		return "", "", "", false
	}
	for _, it := range items {
		if it.Role == "user" && it.Kind == proto.KindText && asked == "" {
			asked = strings.TrimSpace(it.Text)
		}
	}
	// A trailing notice otherwise resets Answer's segment, leaving only its last
	// block. Notices between answer segments still separate those segments.
	for len(items) > 0 {
		kind := items[len(items)-1].Kind
		if kind != proto.KindNotice && kind != "turn_duration" {
			break
		}
		items = items[:len(items)-1]
	}
	parts := channel.Answer(items)
	if len(parts) == 0 {
		return asked, "", "", false
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.Text
	}
	answer = strings.TrimSpace(strings.Join(texts, "\n\n"))
	last := parts[len(parts)-1]
	if input := answeredInputID(items, last); input != "" {
		// The native export can replace projected item IDs and timestamps. Bind
		// the identity to the input and the answer revision so every reader,
		// including the Feishu digest and briefing claim, can distinguish growth.
		sum := sha256.Sum256([]byte(input + "\x00" + answer))
		return asked, answer, "input:" + hex.EncodeToString(sum[:16]), answer != ""
	}
	turn = last.ID
	if turn == "" && !last.TS.IsZero() {
		turn = last.TS.UTC().Format(time.RFC3339Nano)
	}
	return asked, answer, turn, answer != ""
}

// answeredInputID takes the latest input up to the retained answer, including
// a steer accepted mid-turn. A one-turn page can include the previous owner
// input before an autonomous wake, or a newer input that is still unanswered.
func answeredInputID(items []proto.Item, last proto.Item) string {
	at := slices.LastIndexFunc(items, func(it proto.Item) bool {
		return it.ID == last.ID && it.Seq == last.Seq && it.Role == last.Role &&
			it.Kind == last.Kind && it.Text == last.Text && it.TS.Equal(last.TS)
	})
	for i := at; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Wake || it.TurnDuration != nil || it.Kind == "turn_duration":
			return ""
		case it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage):
			if it.Injected != nil || it.Source != nil {
				return ""
			}
			return it.ClientMsgID
		}
	}
	return ""
}
