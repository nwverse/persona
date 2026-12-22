package channelpace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// LastTurnPort reads one conversation's recent items and decides whether the
// mirror must skip the turn because the watched bus already observed it.
type LastTurnPort interface {
	Items(ctx context.Context, machine, session string) ([]proto.Item, error)
	WatchedMirror(ctx context.Context, items []proto.Item, machine, session string) bool
}

// LastTurnOf returns the opening prompt of the last answered turn, its assembled answer
// and its mirror identity. ok is false when there is no answer or the watched
// mirror already covered the turn.
func LastTurnOf(ctx context.Context, p LastTurnPort, machine, session string) (asked, answer, turn string, ok bool) {
	return LastTurnMatching(ctx, p, machine, session, nil)
}

// LastTurnMatching checks eligibility on the full page and assembles only the selected answer's turn.
func LastTurnMatching(ctx context.Context, p LastTurnPort, machine, session string, accept func([]proto.Item) bool) (asked, answer, turn string, ok bool) {
	items, err := p.Items(ctx, machine, session)
	if err != nil || accept != nil && !accept(items) {
		return "", "", "", false
	}
	if p.WatchedMirror(ctx, items, machine, session) {
		return "", "", "", false
	}
	items, answeredInput, asked := mirrorTurnItems(items)
	parts := channel.Answer(items)
	if len(parts) == 0 {
		return "", "", "", false
	}
	var inputID string
	automated := false
	for _, it := range answeredInput {
		if inputID == "" {
			inputID = it.ClientMsgID
		}
		automated = automated || it.Injected != nil || it.Source != nil
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.Text
	}
	answer = strings.TrimSpace(strings.Join(texts, "\n\n"))
	last := parts[len(parts)-1]
	if inputID != "" && !automated {
		// The native export can replace projected item IDs and timestamps. Bind
		// the identity to the input and the answer revision so every reader,
		// including the Feishu digest and briefing claim, can distinguish growth.
		sum := sha256.Sum256([]byte(inputID + "\x00" + answer))
		return asked, answer, "input:" + hex.EncodeToString(sum[:16]), answer != ""
	}
	turn = last.ID
	if turn == "" && !last.TS.IsZero() {
		turn = last.TS.UTC().Format(time.RFC3339Nano)
	}
	return asked, answer, turn, answer != ""
}

// mirrorTurnItems finds the latest reply segment before assembling any text.
// A trailing notice can be metadata about that reply, while a wake starts
// separate work. An unanswered input can still trigger channel.Answer's
// last-part fallback, but it cannot supply the opening of that answer.
func mirrorTurnItems(items []proto.Item) (turn, answeredInput []proto.Item, asked string) {
	end := len(items)
	unansweredInput := false
	for i := end - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Role == "assistant" && (it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" ||
			it.Kind == proto.KindThinking && it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text)):
			return mirrorAnsweredTurn(items[:end], i)
		case it.Wake:
			return nil, nil, ""
		case mirrorUserInput(it):
			unansweredInput = true
		case mirrorTurnDuration(it):
			if i+1 == end {
				end = i
			} else if !unansweredInput {
				return nil, nil, "" // work after a closed turn has no answer yet
			}
		case it.Kind == proto.KindNotice && i+1 == end:
			end = i
		}
	}
	return nil, nil, ""
}

func mirrorAnsweredTurn(items []proto.Item, reply int) (turn, answeredInput []proto.Item, asked string) {
	for i := reply; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Wake:
			return items[i:], nil, ""
		case mirrorTurnDuration(it):
			return items[i+1:], nil, ""
		case mirrorUserInput(it):
			start := mirrorInputStart(items, i)
			return items[start:], items[start : i+1], mirrorOpeningPrompt(items[:i+1], start)
		}
	}
	return items, nil, "" // the page starts inside the answered turn
}

// mirrorOpeningPrompt walks back from the answered input only across groups
// whose text is marked Queued (absorbed mid-turn). An image-only group can
// open a turn even though PageTurns does not count it as a text prompt.
func mirrorOpeningPrompt(items []proto.Item, start int) string {
	for end := len(items); end > 0; {
		prompt, queued := "", true
		for _, it := range items[start:end] {
			if it.Kind == proto.KindText {
				if prompt == "" {
					prompt = strings.TrimSpace(it.Text)
				}
				queued = queued && it.Queued
			}
		}
		if prompt == "" || !queued {
			return prompt
		}
		for end = start; end > 0; end-- {
			it := items[end-1]
			if it.Wake || mirrorTurnDuration(it) {
				return ""
			}
			if mirrorUserInput(it) {
				start = mirrorInputStart(items, end-1)
				break
			}
		}
	}
	return ""
}

func mirrorUserInput(it proto.Item) bool {
	return it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

func mirrorTurnDuration(it proto.Item) bool {
	return it.TurnDuration != nil || it.Kind == "turn_duration"
}

// mirrorInputStart keeps adjacent blocks of one input together. A client
// message ID can span records, and a native record can carry untagged images.
func mirrorInputStart(items []proto.Item, last int) int {
	start := last
	clientID := items[last].ClientMsgID
	for start > 0 {
		prev := items[start-1]
		if !mirrorUserInput(prev) || prev.Wake || mirrorTurnDuration(prev) {
			break
		}
		if clientID != "" && prev.ClientMsgID != "" {
			if clientID != prev.ClientMsgID {
				break
			}
		} else if !sameMirrorInputRecord(prev, items[start]) {
			break
		}
		if clientID == "" {
			clientID = prev.ClientMsgID
		}
		start--
	}
	return start
}

func sameMirrorInputRecord(a, b proto.Item) bool {
	if a.Seq != b.Seq {
		return false
	}
	aSuffix := strings.LastIndexByte(a.ID, '#')
	bSuffix := strings.LastIndexByte(b.ID, '#')
	if aSuffix >= 0 && bSuffix >= 0 {
		return aSuffix > 0 && a.ID[:aSuffix] == b.ID[:bSuffix]
	}
	return a.Seq > 0
}
